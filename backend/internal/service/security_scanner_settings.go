package service

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
)

const clearSecretSentinel = "__CLEAR__"

// SecurityScannersSummary 面向有流水线查看权限成员的脱敏扫描器启用状态摘要（不含任何密钥与内网服务地址）
type SecurityScannersSummary struct {
	MurphySecEnabled     bool   `json:"murphysec_enabled"`
	MurphySecConfigured  bool   `json:"murphysec_configured"`
	SonarQubeEnabled     bool   `json:"sonarqube_enabled"`
	SonarQubeConfigured  bool   `json:"sonarqube_configured"`
	CodeQLEnabled        bool   `json:"codeql_enabled"`
	DefaultMavenImage    string `json:"default_maven_image"`
	MaxConcurrentCodeQL  int    `json:"max_concurrent_codeql"`
	MonkeyCodeEnabled    bool   `json:"monkeycode_enabled"`
	MonkeyCodeConfigured bool   `json:"monkeycode_configured"`
}

// SecurityScannerTestResult 安全扫描器连通性探测结果
type SecurityScannerTestResult struct {
	Target     string `json:"target"`
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code,omitempty"`
	Message    string `json:"message"`
}

// SetSecurityScannersApply 注入全局安全扫描配置保存后的热更新回调（如动态调整 CodeQL 并发信号量）
func (s *SettingService) SetSecurityScannersApply(fn func(model.SecurityScannersSettings)) {
	s.securityScannersApply = fn
}

// LoadSecurityScannersSettings 读取并解密全局安全扫描配置（执行器与后端内部使用，自动填充默认值）
func (s *SettingService) LoadSecurityScannersSettings(ctx context.Context) (*model.SecurityScannersSettings, error) {
	cfg := &model.SecurityScannersSettings{
		MonkeyCode: model.MonkeyCodeScannerConfig{
			AllowInsecureTLS: true,
		},
	}
	if s != nil && s.settings != nil {
		setting, err := s.settings.FindByKey(ctx, model.SettingKeySecurityScanners)
		if err != nil {
			return nil, err
		}
		if setting != nil {
			if err := setting.Decode(cfg); err != nil {
				return nil, errx.InternalDetail("解析安全扫描集成配置失败: ", err)
			}
			var derr error
			if cfg.MurphySec.APIToken, derr = crypto.DecryptIfEncrypted(cfg.MurphySec.APIToken); derr != nil {
				return nil, errx.InternalDetail("解密墨菲安全 Token 失败: ", derr)
			}
			if cfg.SonarQube.Token, derr = crypto.DecryptIfEncrypted(cfg.SonarQube.Token); derr != nil {
				return nil, errx.InternalDetail("解密 SonarQube Token 失败: ", derr)
			}
			if cfg.MonkeyCode.APIToken, derr = crypto.DecryptIfEncrypted(cfg.MonkeyCode.APIToken); derr != nil {
				return nil, errx.InternalDetail("解密 MonkeyCode Token 失败: ", derr)
			}
			if cfg.MonkeyCode.Password, derr = crypto.DecryptIfEncrypted(cfg.MonkeyCode.Password); derr != nil {
				return nil, errx.InternalDetail("解密 MonkeyCode 密码失败: ", derr)
			}
			if cfg.MonkeyCode.OBSAccessKey, derr = crypto.DecryptIfEncrypted(cfg.MonkeyCode.OBSAccessKey); derr != nil {
				return nil, errx.InternalDetail("解密华为云 OBS AccessKey 失败: ", derr)
			}
			if cfg.MonkeyCode.OBSSecretKey, derr = crypto.DecryptIfEncrypted(cfg.MonkeyCode.OBSSecretKey); derr != nil {
				return nil, errx.InternalDetail("解密华为云 OBS SecretKey 失败: ", derr)
			}
		}
	}
	cfg.ApplyDefaults()
	cfg.MurphySec.TokenSet = cfg.MurphySec.APIToken != ""
	cfg.SonarQube.TokenSet = cfg.SonarQube.Token != ""
	cfg.MonkeyCode.TokenSet = cfg.MonkeyCode.APIToken != ""
	cfg.MonkeyCode.PasswordSet = cfg.MonkeyCode.Password != ""
	cfg.MonkeyCode.OBSAccessKeySet = cfg.MonkeyCode.OBSAccessKey != ""
	cfg.MonkeyCode.OBSSecretKeySet = cfg.MonkeyCode.OBSSecretKey != ""
	return cfg, nil
}

func maskSecurityScannersSettings(cfg *model.SecurityScannersSettings) *model.SecurityScannersSettings {
	out := *cfg
	out.MurphySec.TokenSet = out.MurphySec.APIToken != ""
	out.MurphySec.APIToken = ""
	out.SonarQube.TokenSet = out.SonarQube.Token != ""
	out.SonarQube.Token = ""
	out.MonkeyCode.TokenSet = out.MonkeyCode.APIToken != ""
	out.MonkeyCode.APIToken = ""
	out.MonkeyCode.Email = ""
	out.MonkeyCode.PasswordSet = out.MonkeyCode.Password != ""
	out.MonkeyCode.Password = ""
	out.MonkeyCode.OBSAccessKeySet = out.MonkeyCode.OBSAccessKey != ""
	out.MonkeyCode.OBSAccessKey = ""
	out.MonkeyCode.OBSSecretKeySet = out.MonkeyCode.OBSSecretKey != ""
	out.MonkeyCode.OBSSecretKey = ""
	return &out
}

// GetSecurityScannersSettings 返回脱敏后的全局安全扫描配置
func (s *SettingService) GetSecurityScannersSettings(ctx context.Context) (*model.SecurityScannersSettings, error) {
	cfg, err := s.LoadSecurityScannersSettings(ctx)
	if err != nil {
		return nil, err
	}
	return maskSecurityScannersSettings(cfg), nil
}

// GetSecurityScannersSummary 返回面向编排画布与触发构建弹窗的轻量状态摘要
func (s *SettingService) GetSecurityScannersSummary(ctx context.Context) (*SecurityScannersSummary, error) {
	cfg, err := s.LoadSecurityScannersSettings(ctx)
	if err != nil {
		return nil, err
	}
	mcAuthOK := cfg.MonkeyCode.TokenSet || (strings.TrimSpace(cfg.MonkeyCode.Email) != "" && cfg.MonkeyCode.PasswordSet)
	mcOBSOK := cfg.MonkeyCode.OBSAccessKeySet && cfg.MonkeyCode.OBSSecretKeySet
	return &SecurityScannersSummary{
		MurphySecEnabled:     cfg.MurphySec.Enabled,
		MurphySecConfigured:  strings.TrimSpace(cfg.MurphySec.ServerURL) != "" && cfg.MurphySec.TokenSet,
		SonarQubeEnabled:     cfg.SonarQube.Enabled,
		SonarQubeConfigured:  strings.TrimSpace(cfg.SonarQube.ServerURL) != "" && cfg.SonarQube.TokenSet,
		CodeQLEnabled:        cfg.CodeQL.Enabled,
		DefaultMavenImage:    cfg.CodeQL.DefaultMavenImage,
		MaxConcurrentCodeQL:  cfg.CodeQL.MaxConcurrentJobs,
		MonkeyCodeEnabled:    cfg.MonkeyCode.Enabled,
		MonkeyCodeConfigured: strings.TrimSpace(cfg.MonkeyCode.BaseURL) != "" && mcAuthOK && mcOBSOK,
	}, nil
}

func resolveSecretInput(incoming, existing string) string {
	trimmed := strings.TrimSpace(incoming)
	if trimmed == clearSecretSentinel {
		return ""
	}
	if trimmed == "" || trimmed == webhookSecretMask {
		return existing
	}
	return trimmed
}

func sanitizeSecurityScannersInput(in *model.SecurityScannersSettings, existing *model.SecurityScannersSettings) error {
	in.MurphySec.ServerURL = strings.TrimRight(strings.TrimSpace(in.MurphySec.ServerURL), "/")
	in.MurphySec.DefaultProjectsName = strings.TrimSpace(in.MurphySec.DefaultProjectsName)
	in.MurphySec.ScannerImage = strings.TrimSpace(in.MurphySec.ScannerImage)
	in.MurphySec.APIToken = resolveSecretInput(in.MurphySec.APIToken, existing.MurphySec.APIToken)

	in.SonarQube.ServerURL = strings.TrimRight(strings.TrimSpace(in.SonarQube.ServerURL), "/")
	in.SonarQube.ScannerImage = strings.TrimSpace(in.SonarQube.ScannerImage)
	in.SonarQube.Token = resolveSecretInput(in.SonarQube.Token, existing.SonarQube.Token)

	in.CodeQL.BundleImage = strings.TrimSpace(in.CodeQL.BundleImage)
	in.CodeQL.AnalyzerImage = strings.TrimSpace(in.CodeQL.AnalyzerImage)
	in.CodeQL.DefaultMavenImage = strings.TrimSpace(in.CodeQL.DefaultMavenImage)
	in.CodeQL.QueriesPath = strings.TrimSpace(in.CodeQL.QueriesPath)
	in.CodeQL.MavenCacheHostPath = strings.TrimSpace(in.CodeQL.MavenCacheHostPath)

	in.MonkeyCode.BaseURL = strings.TrimRight(strings.TrimSpace(in.MonkeyCode.BaseURL), "/")
	in.MonkeyCode.Email = resolveSecretInput(in.MonkeyCode.Email, existing.MonkeyCode.Email)
	in.MonkeyCode.GitIdentityID = strings.TrimSpace(in.MonkeyCode.GitIdentityID)
	in.MonkeyCode.HostID = strings.TrimSpace(in.MonkeyCode.HostID)
	in.MonkeyCode.ImageID = strings.TrimSpace(in.MonkeyCode.ImageID)
	in.MonkeyCode.ModelID = strings.TrimSpace(in.MonkeyCode.ModelID)
	in.MonkeyCode.OBSEndpoint = strings.TrimRight(strings.TrimSpace(in.MonkeyCode.OBSEndpoint), "/")
	in.MonkeyCode.OBSBucket = strings.TrimSpace(in.MonkeyCode.OBSBucket)
	in.MonkeyCode.OBSAccessKey = resolveSecretInput(in.MonkeyCode.OBSAccessKey, existing.MonkeyCode.OBSAccessKey)
	in.MonkeyCode.APIToken = resolveSecretInput(in.MonkeyCode.APIToken, existing.MonkeyCode.APIToken)
	in.MonkeyCode.Password = resolveSecretInput(in.MonkeyCode.Password, existing.MonkeyCode.Password)
	in.MonkeyCode.OBSSecretKey = resolveSecretInput(in.MonkeyCode.OBSSecretKey, existing.MonkeyCode.OBSSecretKey)

	cleanedSkills := make([]string, 0, len(in.MonkeyCode.SkillIDs))
	for _, sk := range in.MonkeyCode.SkillIDs {
		if t := strings.TrimSpace(sk); t != "" {
			cleanedSkills = append(cleanedSkills, t)
		}
	}
	in.MonkeyCode.SkillIDs = cleanedSkills

	in.ApplyDefaults()

	if in.MurphySec.ServerURL != "" {
		if err := netguard.ValidateInfraURL(in.MurphySec.ServerURL); err != nil {
			return errx.Validation(fmt.Sprintf("墨菲安全服务端地址不合法: %v", err))
		}
	}
	if in.SonarQube.ServerURL != "" {
		if err := netguard.ValidateInfraURL(in.SonarQube.ServerURL); err != nil {
			return errx.Validation(fmt.Sprintf("SonarQube 服务端地址不合法: %v", err))
		}
	}
	if in.MonkeyCode.BaseURL != "" {
		if err := netguard.ValidateInfraURL(in.MonkeyCode.BaseURL); err != nil {
			return errx.Validation(fmt.Sprintf("MonkeyCode 服务端地址不合法: %v", err))
		}
	}
	if in.MonkeyCode.OBSEndpoint != "" {
		if err := netguard.ValidateInfraURL(in.MonkeyCode.OBSEndpoint); err != nil {
			return errx.Validation(fmt.Sprintf("华为云 OBS Endpoint 不合法: %v", err))
		}
	}
	if in.MurphySec.TimeoutMinutes < 1 || in.MurphySec.TimeoutMinutes > 120 {
		return errx.Validation("墨菲安全超时时间需在 1 ~ 120 分钟之间")
	}
	if in.CodeQL.DefaultThreads < 1 || in.CodeQL.DefaultThreads > 16 {
		return errx.Validation("CodeQL 默认线程数需在 1 ~ 16 之间")
	}
	if in.CodeQL.DefaultRAMMB < 2048 || in.CodeQL.DefaultRAMMB > 32768 {
		return errx.Validation("CodeQL 默认内存上限需在 2048 ~ 32768 MB 之间")
	}
	if in.CodeQL.MaxConcurrentJobs < 1 || in.CodeQL.MaxConcurrentJobs > 16 {
		return errx.Validation("CodeQL 全局最大并发数需在 1 ~ 16 之间")
	}
	if in.MonkeyCode.OBSExpiresSeconds < 300 || in.MonkeyCode.OBSExpiresSeconds > 86400 {
		return errx.Validation("OBS 预签名有效期需在 300 ~ 86400 秒之间")
	}
	if in.CodeQL.MavenCacheHostPath != "" && (!strings.HasPrefix(in.CodeQL.MavenCacheHostPath, "/") || strings.Contains(in.CodeQL.MavenCacheHostPath, "..")) {
		return errx.Validation("Maven 宿主机缓存路径必须为不含 .. 的绝对路径")
	}
	return nil
}

// UpdateSecurityScannersSettings 保存全局安全扫描配置并立即生效
func (s *SettingService) UpdateSecurityScannersSettings(ctx context.Context, in model.SecurityScannersSettings) (*model.SecurityScannersSettings, error) {
	existing, err := s.LoadSecurityScannersSettings(ctx)
	if err != nil {
		return nil, err
	}
	if err := sanitizeSecurityScannersInput(&in, existing); err != nil {
		return nil, err
	}

	plainCopy := in
	plainCopy.MurphySec.TokenSet = plainCopy.MurphySec.APIToken != ""
	plainCopy.SonarQube.TokenSet = plainCopy.SonarQube.Token != ""
	plainCopy.MonkeyCode.TokenSet = plainCopy.MonkeyCode.APIToken != ""
	plainCopy.MonkeyCode.PasswordSet = plainCopy.MonkeyCode.Password != ""
	plainCopy.MonkeyCode.OBSAccessKeySet = plainCopy.MonkeyCode.OBSAccessKey != ""
	plainCopy.MonkeyCode.OBSSecretKeySet = plainCopy.MonkeyCode.OBSSecretKey != ""

	toSave := in
	toSave.MurphySec.TokenSet = false
	toSave.SonarQube.TokenSet = false
	toSave.MonkeyCode.TokenSet = false
	toSave.MonkeyCode.PasswordSet = false
	toSave.MonkeyCode.OBSAccessKeySet = false
	toSave.MonkeyCode.OBSSecretKeySet = false

	if toSave.MurphySec.APIToken, err = crypto.EncryptIfPlain(toSave.MurphySec.APIToken); err != nil {
		return nil, errx.InternalDetail("加密墨菲安全 Token 失败: ", err)
	}
	if toSave.SonarQube.Token, err = crypto.EncryptIfPlain(toSave.SonarQube.Token); err != nil {
		return nil, errx.InternalDetail("加密 SonarQube Token 失败: ", err)
	}
	if toSave.MonkeyCode.APIToken, err = crypto.EncryptIfPlain(toSave.MonkeyCode.APIToken); err != nil {
		return nil, errx.InternalDetail("加密 MonkeyCode Token 失败: ", err)
	}
	if toSave.MonkeyCode.Password, err = crypto.EncryptIfPlain(toSave.MonkeyCode.Password); err != nil {
		return nil, errx.InternalDetail("加密 MonkeyCode 密码失败: ", err)
	}
	if toSave.MonkeyCode.OBSAccessKey, err = crypto.EncryptIfPlain(toSave.MonkeyCode.OBSAccessKey); err != nil {
		return nil, errx.InternalDetail("加密华为云 OBS AccessKey 失败: ", err)
	}
	if toSave.MonkeyCode.OBSSecretKey, err = crypto.EncryptIfPlain(toSave.MonkeyCode.OBSSecretKey); err != nil {
		return nil, errx.InternalDetail("加密华为云 OBS SecretKey 失败: ", err)
	}

	value, err := model.FromStruct(toSave)
	if err != nil {
		return nil, err
	}
	if err := s.settings.Upsert(ctx, &model.SystemSetting{
		Key:   model.SettingKeySecurityScanners,
		Value: value,
	}); err != nil {
		return nil, err
	}
	if s.securityScannersApply != nil {
		s.securityScannersApply(plainCopy)
	}
	return maskSecurityScannersSettings(&plainCopy), nil
}

func newInfraScannerHTTPClient(timeout time.Duration, allowInsecureTLS bool) *http.Client {
	client := netguard.NewInfraClient(timeout)
	if !allowInsecureTLS {
		return client
	}
	if baseTr, ok := client.Transport.(*http.Transport); ok && baseTr != nil {
		cloned := baseTr.Clone()
		if cloned.TLSClientConfig == nil {
			cloned.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		} else {
			cloned.TLSClientConfig = cloned.TLSClientConfig.Clone()
		}
		cloned.TLSClientConfig.InsecureSkipVerify = true
		client.Transport = cloned
	}
	return client
}

// TestSecurityScannerConnection 测试指定安全扫描服务（murphysec / sonarqube / monkeycode / obs）的连通性与认证状态
func (s *SettingService) TestSecurityScannerConnection(ctx context.Context, target string, override *model.SecurityScannersSettings) (*SecurityScannerTestResult, error) {
	existing, err := s.LoadSecurityScannersSettings(ctx)
	if err != nil {
		return nil, err
	}
	cfg := *existing
	if override != nil {
		cfg = *override
		// 安全防护：测试连接修改了目标服务 URL 时拒绝复用已存旧凭据，防止将库内真实 Token/SK 误发至新地址
		existingForTest := *existing
		if u := strings.TrimRight(strings.TrimSpace(cfg.MurphySec.ServerURL), "/"); u != "" && u != strings.TrimRight(strings.TrimSpace(existing.MurphySec.ServerURL), "/") {
			existingForTest.MurphySec.APIToken = ""
		}
		if u := strings.TrimRight(strings.TrimSpace(cfg.SonarQube.ServerURL), "/"); u != "" && u != strings.TrimRight(strings.TrimSpace(existing.SonarQube.ServerURL), "/") {
			existingForTest.SonarQube.Token = ""
		}
		if u := strings.TrimRight(strings.TrimSpace(cfg.MonkeyCode.BaseURL), "/"); u != "" && u != strings.TrimRight(strings.TrimSpace(existing.MonkeyCode.BaseURL), "/") {
			existingForTest.MonkeyCode.APIToken = ""
			existingForTest.MonkeyCode.Email = ""
			existingForTest.MonkeyCode.Password = ""
		}
		if u := strings.TrimRight(strings.TrimSpace(cfg.MonkeyCode.OBSEndpoint), "/"); u != "" && u != strings.TrimRight(strings.TrimSpace(existing.MonkeyCode.OBSEndpoint), "/") {
			existingForTest.MonkeyCode.OBSAccessKey = ""
			existingForTest.MonkeyCode.OBSSecretKey = ""
		}
		if err := sanitizeSecurityScannersInput(&cfg, &existingForTest); err != nil {
			return nil, err
		}
	}

	target = strings.ToLower(strings.TrimSpace(target))
	switch target {
	case "murphysec":
		if cfg.MurphySec.ServerURL == "" {
			return nil, errx.Validation("请先填写墨菲安全服务端地址")
		}
		client := newInfraScannerHTTPClient(10*time.Second, cfg.MurphySec.AllowInsecureTLS)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.MurphySec.ServerURL+"/", nil)
		if err != nil {
			return nil, errx.Validation("构造墨菲安全请求失败: " + err.Error())
		}
		resp, err := client.Do(req)
		if err != nil {
			return &SecurityScannerTestResult{Target: target, OK: false, Message: "墨菲安全连接失败: " + err.Error()}, nil
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 500 {
			return &SecurityScannerTestResult{Target: target, OK: false, StatusCode: resp.StatusCode, Message: fmt.Sprintf("墨菲安全服务端异常 (HTTP %d)", resp.StatusCode)}, nil
		}
		msg := fmt.Sprintf("墨菲安全网络可达 (HTTP %d)", resp.StatusCode)
		if cfg.MurphySec.APIToken == "" {
			msg += "；尚未填写 API Token，流水线扫描执行前请补充 Token"
		} else {
			msg += "，API Token 已就绪"
		}
		return &SecurityScannerTestResult{Target: target, OK: true, StatusCode: resp.StatusCode, Message: msg}, nil

	case "sonarqube":
		if cfg.SonarQube.ServerURL == "" {
			return nil, errx.Validation("请先填写 SonarQube 服务端地址")
		}
		client := newInfraScannerHTTPClient(10*time.Second, cfg.SonarQube.AllowInsecureTLS)
		if cfg.SonarQube.Token != "" {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.SonarQube.ServerURL+"/api/authentication/validate", nil)
			if err != nil {
				return nil, errx.Validation("构造 SonarQube 鉴权请求失败: " + err.Error())
			}
			req.SetBasicAuth(cfg.SonarQube.Token, "")
			resp, err := client.Do(req)
			if err != nil {
				return &SecurityScannerTestResult{Target: target, OK: false, Message: "SonarQube 连接失败: " + err.Error()}, nil
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			if resp.StatusCode != http.StatusOK {
				return &SecurityScannerTestResult{Target: target, OK: false, StatusCode: resp.StatusCode, Message: fmt.Sprintf("SonarQube 鉴权接口返回 HTTP %d", resp.StatusCode)}, nil
			}
			var parsed struct {
				Valid bool `json:"valid"`
			}
			if jerr := json.Unmarshal(body, &parsed); jerr == nil && !parsed.Valid {
				return &SecurityScannerTestResult{Target: target, OK: false, StatusCode: resp.StatusCode, Message: "SonarQube 网络可达，但当前 Token 校验未通过 (valid=false)"}, nil
			}
			return &SecurityScannerTestResult{Target: target, OK: true, StatusCode: resp.StatusCode, Message: "SonarQube 连接与 Token 鉴权均验证通过"}, nil
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.SonarQube.ServerURL+"/api/system/status", nil)
		if err != nil {
			return nil, errx.Validation("构造 SonarQube 状态探测失败: " + err.Error())
		}
		resp, err := client.Do(req)
		if err != nil {
			return &SecurityScannerTestResult{Target: target, OK: false, Message: "SonarQube 连接失败: " + err.Error()}, nil
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 500 {
			return &SecurityScannerTestResult{Target: target, OK: false, StatusCode: resp.StatusCode, Message: fmt.Sprintf("SonarQube 服务端异常 (HTTP %d)", resp.StatusCode)}, nil
		}
		return &SecurityScannerTestResult{Target: target, OK: true, StatusCode: resp.StatusCode, Message: fmt.Sprintf("SonarQube 服务可达 (HTTP %d)；尚未配置 Token", resp.StatusCode)}, nil

	case "monkeycode":
		if cfg.MonkeyCode.BaseURL == "" {
			return nil, errx.Validation("请先填写 MonkeyCode 服务端地址")
		}
		client := newInfraScannerHTTPClient(10*time.Second, cfg.MonkeyCode.AllowInsecureTLS)
		if cfg.MonkeyCode.APIToken != "" {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.MonkeyCode.BaseURL+"/api/v1/users/status", nil)
			if err != nil {
				return nil, errx.Validation("构造 MonkeyCode 请求失败: " + err.Error())
			}
			req.Header.Set("Authorization", "Bearer "+cfg.MonkeyCode.APIToken)
			resp, err := client.Do(req)
			if err != nil {
				return &SecurityScannerTestResult{Target: target, OK: false, Message: "MonkeyCode 连接失败: " + err.Error()}, nil
			}
			defer resp.Body.Close()
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				return &SecurityScannerTestResult{Target: target, OK: false, StatusCode: resp.StatusCode, Message: fmt.Sprintf("MonkeyCode 网络可达，但 API Token 无效或已过期 (HTTP %d)", resp.StatusCode)}, nil
			}
			if resp.StatusCode >= 500 {
				return &SecurityScannerTestResult{Target: target, OK: false, StatusCode: resp.StatusCode, Message: fmt.Sprintf("MonkeyCode 服务端异常 (HTTP %d)", resp.StatusCode)}, nil
			}
			return &SecurityScannerTestResult{Target: target, OK: true, StatusCode: resp.StatusCode, Message: "MonkeyCode 连接与 API Token 鉴权验证通过"}, nil
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.MonkeyCode.BaseURL+"/api/v1/server/config", nil)
		if err != nil {
			return nil, errx.Validation("构造 MonkeyCode 探测请求失败: " + err.Error())
		}
		resp, err := client.Do(req)
		if err != nil {
			return &SecurityScannerTestResult{Target: target, OK: false, Message: "MonkeyCode 连接失败: " + err.Error()}, nil
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 500 {
			return &SecurityScannerTestResult{Target: target, OK: false, StatusCode: resp.StatusCode, Message: fmt.Sprintf("MonkeyCode 服务端异常 (HTTP %d)", resp.StatusCode)}, nil
		}
		msg := fmt.Sprintf("MonkeyCode 服务可达 (HTTP %d)", resp.StatusCode)
		if cfg.MonkeyCode.Email != "" && cfg.MonkeyCode.Password != "" {
			msg += "；已配置账号密码凭据（推荐使用长期 API Token）"
		} else {
			msg += "；尚未填写 API Token 或账号密码"
		}
		return &SecurityScannerTestResult{Target: target, OK: true, StatusCode: resp.StatusCode, Message: msg}, nil

	case "obs":
		if cfg.MonkeyCode.OBSEndpoint == "" {
			return nil, errx.Validation("请先填写华为云 OBS Endpoint")
		}
		client := newInfraScannerHTTPClient(10*time.Second, false)
		probeURL := cfg.MonkeyCode.OBSEndpoint + "/"
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, probeURL, nil)
		if err != nil {
			return nil, errx.Validation("构造 OBS 探测请求失败: " + err.Error())
		}
		resp, err := client.Do(req)
		if err != nil {
			return &SecurityScannerTestResult{Target: target, OK: false, Message: "OBS Endpoint 连接失败: " + err.Error()}, nil
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 500 {
			return &SecurityScannerTestResult{Target: target, OK: false, StatusCode: resp.StatusCode, Message: fmt.Sprintf("OBS Endpoint 返回异常状态 (HTTP %d)", resp.StatusCode)}, nil
		}
		msg := fmt.Sprintf("OBS Endpoint 网络与 TLS 连通正常 (HTTP %d，Bucket=%s)", resp.StatusCode, cfg.MonkeyCode.OBSBucket)
		if cfg.MonkeyCode.OBSAccessKey == "" || cfg.MonkeyCode.OBSSecretKey == "" {
			msg += "；尚未填写 OBS AK/SK"
		} else {
			msg += "，AK/SK 已配置"
		}
		return &SecurityScannerTestResult{Target: target, OK: true, StatusCode: resp.StatusCode, Message: msg}, nil

	default:
		return nil, errx.Validation("target 仅支持 murphysec / sonarqube / monkeycode / obs")
	}
}
