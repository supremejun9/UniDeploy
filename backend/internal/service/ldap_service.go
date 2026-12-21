package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/ldap"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// 系统设置键
const (
	settingKeyLDAP = "ldap"
)

// LDAPService LDAP 配置、连通性测试、用户同步与登录认证
type LDAPService struct {
	settings *repository.SystemSettingRepository
	users    *repository.UserRepository
}

func NewLDAPService(settings *repository.SystemSettingRepository, users *repository.UserRepository) *LDAPService {
	return &LDAPService{settings: settings, users: users}
}

func ldapClientFor(cfg *ldap.Config) *ldap.Client { return ldap.NewClient(*cfg) }

// loadConfig 内部读取：Bind 密码解密为明文（连接/同步/认证使用）
func (s *LDAPService) loadConfig(ctx context.Context) (*ldap.Config, error) {
	cfg := &ldap.Config{Enabled: false}
	setting, err := s.settings.FindByKey(ctx, settingKeyLDAP)
	if err != nil {
		return nil, err
	}
	if setting == nil {
		return cfg, nil
	}
	if err := setting.Decode(cfg); err != nil {
		return nil, errx.InternalDetail("解析 LDAP 配置失败: ", err)
	}
	// 兼容历史明文数据；解密失败返回明确错误，避免把密文当作明文密码发起 LDAP Bind
	decrypted, err := crypto.DecryptIfEncrypted(cfg.BindPassword)
	if err != nil {
		return nil, errx.InternalDetail("解密 LDAP Bind 密码失败: ", err)
	}
	cfg.BindPassword = decrypted
	cfg.Defaults()
	return cfg, nil
}

// GetConfig 读取 LDAP 配置（Bind 密码脱敏：仅返回 bind_password_set 标记）
func (s *LDAPService) GetConfig(ctx context.Context) (*ldap.Config, error) {
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return nil, err
	}
	cfg.BindPasswordSet = cfg.BindPassword != ""
	cfg.BindPassword = ""
	return cfg, nil
}

// UpdateConfig 保存 LDAP 配置（Bind 密码留空沿用旧值，落库前加密）
func (s *LDAPService) UpdateConfig(ctx context.Context, cfg *ldap.Config) (*ldap.Config, error) {
	cfg.Defaults()
	existing, err := s.loadConfig(ctx)
	if err != nil {
		return nil, err
	}
	if cfg.BindPassword == "" && existing.Host == cfg.Host && existing.Port == cfg.Port && existing.BindDN == cfg.BindDN {
		// 密码留空且连接信息未变：沿用已保存密码
		cfg.BindPassword = existing.BindPassword
	}
	if cfg.Enabled {
		if err := ldap.NewClient(*cfg).TestConnection(ctx); err != nil {
			return nil, errx.Validation("LDAP 连接校验失败: " + err.Error())
		}
	}
	if cfg.BindPassword, err = crypto.EncryptIfPlain(cfg.BindPassword); err != nil {
		return nil, errx.InternalDetail("加密 LDAP Bind 密码失败: ", err)
	}
	value, err := model.FromStruct(cfg)
	if err != nil {
		return nil, err
	}
	setting := &model.SystemSetting{Key: settingKeyLDAP, Value: value}
	if err := s.settings.Upsert(ctx, setting); err != nil {
		return nil, err
	}
	return s.GetConfig(ctx)
}

// Test 使用已保存（或传入）的配置测试连接。
// 传入配置且未传新密码时，仅在 (Host, Port, BindDN) 三元组与已保存配置完全一致时才复用已存密码，
// 防止修改目标服务器后借测试连接把已存明文绑定密码外泄（SSRF 防护）。
func (s *LDAPService) Test(ctx context.Context, override *ldap.Config) error {
	var cfg *ldap.Config
	if override == nil {
		saved, err := s.loadConfig(ctx)
		if err != nil {
			return err
		}
		cfg = saved
	} else {
		copied := *override
		copied.Defaults()
		if copied.BindPassword == "" {
			saved, err := s.loadConfig(ctx)
			if err != nil {
				return err
			}
			if saved.Host == copied.Host && saved.Port == copied.Port && saved.BindDN == copied.BindDN {
				copied.BindPassword = saved.BindPassword
			}
		}
		cfg = &copied
	}
	cfg.Defaults()
	if strings.TrimSpace(cfg.Host) == "" {
		return errx.Validation("请先配置 LDAP 服务器地址")
	}
	return ldap.NewClient(*cfg).TestConnection(ctx)
}

// ListLDAPUsers 列出 LDAP 中的用户，并标记平台同步状态
func (s *LDAPService) ListLDAPUsers(ctx context.Context) ([]map[string]any, error) {
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, errx.Validation("LDAP 未启用，请先在设置中开启并保存配置")
	}
	ldapUsers, err := ldap.NewClient(*cfg).ListUsers(ctx)
	if err != nil {
		return nil, errx.ServiceUnavailableDetail("LDAP 目录操作失败", err)
	}
	result := make([]map[string]any, 0, len(ldapUsers))
	for _, u := range ldapUsers {
		_, err := s.users.FindByUsername(ctx, u.Username)
		provisioned := err == nil
		result = append(result, map[string]any{
			"username":    u.Username,
			"email":       u.Email,
			"dn":          u.DN,
			"provisioned": provisioned,
		})
	}
	return result, nil
}

// SyncUsers 将 LDAP 用户同步到平台（已存在跳过，缺失创建，密码随机不可本地登录）
func (s *LDAPService) SyncUsers(ctx context.Context) (created int, skipped int, err error) {
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return 0, 0, err
	}
	if !cfg.Enabled {
		return 0, 0, errx.Validation("LDAP 未启用")
	}
	ldapUsers, err := ldap.NewClient(*cfg).ListUsers(ctx)
	if err != nil {
		return 0, 0, errx.ServiceUnavailableDetail("LDAP 目录操作失败", err)
	}
	// 批量加载全部已存在用户名（含已软删除账号）：一次查询消除 N+1，且避免管理员删除的 LDAP 账号被定时同步静默复活
	existingNames, err := s.users.ListAllUsernamesUnscoped(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, u := range ldapUsers {
		if _, exists := existingNames[u.Username]; exists {
			skipped++
			continue
		}
		buf := make([]byte, 24)
		if _, err := rand.Read(buf); err != nil {
			return created, skipped, err
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(base64.RawURLEncoding.EncodeToString(buf)), bcrypt.DefaultCost)
		if err != nil {
			return created, skipped, err
		}
		user := &model.User{
			Username:     u.Username,
			Email:        u.Email,
			Role:         model.RoleDeveloper,
			AuthSource:   model.AuthSourceLDAP,
			PasswordHash: string(hash),
		}
		if err := s.users.Create(ctx, user); err != nil {
			logger.L.Warn("LDAP 用户同步失败",
				zap.String("username", u.Username), zap.Error(err))
			continue
		}
		existingNames[u.Username] = struct{}{}
		created++
	}
	logger.L.Info("LDAP 用户同步完成", zap.Int("created", created), zap.Int("skipped", skipped))
	return created, skipped, nil
}

// AuthenticateLogin 登录时的 LDAP 认证 + 自动创建账号：
// 仅在 LDAP 启用且本地认证不可行（用户不存在或无本地密码）时走此路径。
// 返回 (用户, 是否由 LDAP 处理, 错误)。
func (s *LDAPService) AuthenticateLogin(ctx context.Context, username string, password string) (*model.User, bool, error) {
	cfg, err := s.loadConfig(ctx)
	if err != nil || !cfg.Enabled {
		return nil, false, nil // LDAP 未启用，交还本地认证
	}
	ldapUser, err := ldap.NewClient(*cfg).Authenticate(ctx, username, password)
	if err != nil {
		return nil, true, errx.Unauthorized("用户名或密码错误")
	}
	// auto-provision：首次登录自动创建平台账号；必须区分 ErrRecordNotFound 与 DB 故障，
	// 并通过 Unscoped 查询拒绝已被管理员软删除的 LDAP 账号自动复活
	user, err := s.users.FindByUsername(ctx, ldapUser.Username)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, true, err
		}
		if _, uerr := s.users.FindByUsernameUnscoped(ctx, ldapUser.Username); uerr == nil {
			return nil, true, errx.Forbidden("该账号已被管理员停用或删除，请联系管理员恢复")
		} else if !errors.Is(uerr, gorm.ErrRecordNotFound) {
			return nil, true, uerr
		}
		buf := make([]byte, 24)
		if _, err := rand.Read(buf); err != nil {
			return nil, true, err
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(base64.RawURLEncoding.EncodeToString(buf)), bcrypt.DefaultCost)
		if err != nil {
			return nil, true, err
		}
		user = &model.User{
			Username:     ldapUser.Username,
			Email:        ldapUser.Email,
			Role:         model.RoleDeveloper,
			AuthSource:   model.AuthSourceLDAP,
			PasswordHash: string(hash),
		}
		if err := s.users.Create(ctx, user); err != nil {
			return nil, true, err
		}
		logger.L.Info("LDAP 用户首次登录，已自动创建平台账号", zap.String("username", user.Username))
	} else if user.AuthSource != model.AuthSourceLDAP {
		// 已有账号但非 LDAP 来源（local/SSO）：LDAP 凭据不得登录，按用户名返回
		// 已有账号等于接管（与 OAuth2 同名接管同类风险）
		return nil, true, errx.Unauthorized("用户名或密码错误")
	}
	return user, true, nil
}

// StartSyncScheduler 启动 LDAP 定时同步（按配置的同步周期，30s 粒度检查）
func (s *LDAPService) StartSyncScheduler(ctx context.Context) {
	goSafe("ldap.syncScheduler", func() {
		var lastSync time.Time
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cfg, err := s.loadConfig(ctx)
				if err != nil || !cfg.Enabled {
					continue
				}
				if !lastSync.IsZero() && time.Since(lastSync) < time.Duration(cfg.SyncIntervalHours)*time.Hour {
					continue
				}
				created, skipped, err := s.SyncUsers(ctx)
				if err != nil {
					logger.L.Warn("LDAP 定时同步失败", zap.Error(err))
					continue
				}
				lastSync = time.Now()
				logger.L.Info("LDAP 定时同步完成",
					zap.Int("created", created), zap.Int("skipped", skipped),
					zap.Int("interval_hours", cfg.SyncIntervalHours))
			}
		}
	})
}
