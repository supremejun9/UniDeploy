package model

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/unideploy/unideploy/pkg/crypto"
	"gorm.io/gorm"
)

// ApplicationSecret 平台托管的加密业务 Secret（只写不回显，严禁落入 GitLab，通过目标集群窄权限 SSA 下发）。
type ApplicationSecret struct {
	ID            string         `gorm:"primaryKey;type:uuid" json:"id"`
	ApplicationID string         `gorm:"column:application_id;type:uuid;not null;index:idx_app_secrets_app_env" json:"application_id"`
	EnvironmentID string         `gorm:"column:environment_id;type:uuid;not null;index:idx_app_secrets_app_env" json:"environment_id"`
	SecretName    string         `gorm:"column:secret_name;size:253;not null" json:"secret_name"`
	Description   string         `gorm:"column:description;size:500;not null;default:''" json:"description"`
	DataEncrypted string         `gorm:"column:data_encrypted;type:text;not null;default:''" json:"-"`
	Keys          StringList     `gorm:"column:keys;type:jsonb;not null;default:'[]'" json:"keys"`
	AttachEnvFrom bool           `gorm:"column:attach_env_from;not null;default:true" json:"attach_env_from"`
	LastSyncedAt  *time.Time     `gorm:"column:last_synced_at" json:"last_synced_at,omitempty"`
	LastSyncError string         `gorm:"column:last_sync_error;type:text;not null;default:''" json:"last_sync_error,omitempty"`
	CreatedBy     string         `gorm:"column:created_by;size:255;not null;default:''" json:"created_by"`
	UpdatedBy     string         `gorm:"column:updated_by;size:255;not null;default:''" json:"updated_by"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `gorm:"index:idx_app_secrets_deleted_at" json:"-"`
}

func (ApplicationSecret) TableName() string { return "application_secrets" }

// SetPlainData 将明文键值 map 序列化写入 DataEncrypted（落库 Hook 自动 AES-256-GCM 加密）并更新非敏感 Keys 列表。
func (s *ApplicationSecret) SetPlainData(data map[string]string) error {
	clean := make(map[string]string, len(data))
	keys := make([]string, 0, len(data))
	for k, v := range data {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" {
			continue
		}
		clean[trimmed] = v
		keys = append(keys, trimmed)
	}
	sort.Strings(keys)
	raw, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	s.DataEncrypted = string(raw)
	s.Keys = StringList(keys)
	return nil
}

// GetPlainData 解密并解析业务 Secret 明文键值（仅用于 K8s SSA 同步内部调用，严禁返回给前端 API）。
func (s *ApplicationSecret) GetPlainData() (map[string]string, error) {
	if strings.TrimSpace(s.DataEncrypted) == "" {
		return map[string]string{}, nil
	}
	plain, err := crypto.DecryptIfEncrypted(s.DataEncrypted)
	if err != nil {
		return nil, err
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(plain), &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]string{}
	}
	return out, nil
}

func (s *ApplicationSecret) BeforeCreate(tx *gorm.DB) error {
	if s.ID == "" {
		s.ID = NewUUID()
	}
	if s.Keys == nil {
		s.Keys = StringList{}
	}
	return s.encryptData()
}

func (s *ApplicationSecret) BeforeUpdate(tx *gorm.DB) error {
	if s.Keys == nil {
		s.Keys = StringList{}
	}
	return s.encryptData()
}

func (s *ApplicationSecret) AfterFind(tx *gorm.DB) error {
	if s.DataEncrypted == "" {
		return nil
	}
	dec, err := crypto.DecryptIfEncrypted(s.DataEncrypted)
	if err != nil {
		return err
	}
	s.DataEncrypted = dec
	return nil
}

func (s *ApplicationSecret) encryptData() error {
	if s.DataEncrypted == "" {
		return nil
	}
	enc, err := crypto.EncryptIfPlain(s.DataEncrypted)
	if err != nil {
		return err
	}
	s.DataEncrypted = enc
	return nil
}
