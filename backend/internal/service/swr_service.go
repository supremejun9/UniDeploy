package service

import (
	"context"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
)

// SWRService 华为云 SWR 镜像仓库配置（存系统设置，热更新到 registry.Manager）
type SWRService struct {
	settings *repository.SystemSettingRepository
	manager  *registry.Manager
}

func NewSWRService(settings *repository.SystemSettingRepository, manager *registry.Manager) *SWRService {
	return &SWRService{settings: settings, manager: manager}
}

// loadConfig 内部读取：SK 解密为明文（换取临时 Token 使用）
func (s *SWRService) loadConfig(ctx context.Context) (*registry.SWRConfig, error) {
	cfg := &registry.SWRConfig{}
	setting, err := s.settings.FindByKey(ctx, settingKeyRegistrySWR)
	if err != nil {
		return nil, err
	}
	if setting == nil {
		return cfg, nil
	}
	if err := setting.Decode(cfg); err != nil {
		return nil, errx.InternalDetail("解析 SWR 配置失败: ", err)
	}
	// 兼容历史明文数据
	if v, err := crypto.DecryptIfEncrypted(cfg.SecretKey); err == nil {
		cfg.SecretKey = v
	}
	return cfg, nil
}

// GetConfig 读取配置（SK 脱敏：仅返回 secret_key_set 标记）
func (s *SWRService) GetConfig(ctx context.Context) (*registry.SWRConfig, error) {
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return nil, err
	}
	cfg.SecretKeySet = cfg.SecretKey != ""
	cfg.SecretKey = ""
	return cfg, nil
}

// UpdateConfig 保存配置并热更新（SK 留空沿用旧值，落库前加密）
func (s *SWRService) UpdateConfig(ctx context.Context, cfg *registry.SWRConfig) (*registry.SWRConfig, error) {
	existing, err := s.loadConfig(ctx)
	if err != nil {
		return nil, err
	}
	if cfg.SecretKey == "" && existing.Region == cfg.Region && existing.AccessKey == cfg.AccessKey && existing.ProjectID == cfg.ProjectID {
		// SK 留空且 AK/区域未变：沿用已保存 SK
		cfg.SecretKey = existing.SecretKey
	}
	if cfg.SecretKey, err = crypto.EncryptIfPlain(cfg.SecretKey); err != nil {
		return nil, errx.InternalDetail("加密 SWR SK 失败: ", err)
	}
	value, err := model.FromStruct(cfg)
	if err != nil {
		return nil, err
	}
	setting := &model.SystemSetting{Key: settingKeyRegistrySWR, Value: value}
	if err := s.settings.Upsert(ctx, setting); err != nil {
		return nil, err
	}
	s.manager.UpdateSWRConfig(*cfg)
	return s.GetConfig(ctx)
}

// LoadOnStartup 启动时从库中加载 SWR 配置到 Manager
func (s *SWRService) LoadOnStartup(ctx context.Context) error {
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return err
	}
	if cfg == nil || strings.TrimSpace(cfg.Region) == "" {
		return nil
	}
	s.manager.UpdateSWRConfig(*cfg)
	return nil
}
