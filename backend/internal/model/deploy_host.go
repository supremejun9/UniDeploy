package model

import (
	"errors"
	"time"

	"github.com/unideploy/unideploy/pkg/crypto"
	"gorm.io/gorm"
)

const (
	SSHAuthTypePassword   = "password"
	SSHAuthTypePrivateKey = "private_key"
)

// IsValidSSHAuthType 校验 SSH 认证方式
func IsValidSSHAuthType(t string) bool {
	return t == SSHAuthTypePassword || t == SSHAuthTypePrivateKey
}

var ErrDeployHostNotFound = errors.New("deploy host not found")

// DeployHost 全局部署主机资源：系统设置「部署资源 → 部署主机」维护，
// SSH 凭证（password/private_key）以 AES-256-GCM 加密落库，JSON 永不回显明文。
type DeployHost struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0080：仅约束未软删记录
	Name                 string         `gorm:"uniqueIndex:idx_deploy_hosts_name,where:deleted_at IS NULL;size:128;not null" json:"name"`
	Host                 string         `gorm:"size:255;not null" json:"host"`
	Port                 int            `gorm:"not null;default:22" json:"port"`
	Username             string         `gorm:"size:64;not null" json:"username"`
	AuthType             string         `gorm:"column:auth_type;size:20;not null;default:'password'" json:"auth_type"`
	Password             string         `gorm:"type:text;not null;default:''" json:"-"`
	PrivateKey           string         `gorm:"column:private_key;type:text;not null;default:''" json:"-"`
	KnownHosts           string         `gorm:"column:known_hosts;type:text;not null;default:''" json:"known_hosts,omitempty"`
	Tags                 StringList     `gorm:"type:jsonb;not null;default:'[]'" json:"tags"`
	Remarks              string         `gorm:"size:500;not null;default:''" json:"remarks,omitempty"`
	LastConnectionStatus string         `gorm:"column:last_connection_status;size:20;not null;default:'unknown'" json:"last_connection_status"`
	LastConnectionAt     *time.Time     `gorm:"column:last_connection_at" json:"last_connection_at,omitempty"`
	CreatedBy            string         `gorm:"column:created_by;size:255;not null;default:''" json:"created_by"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
	DeletedAt            gorm.DeletedAt `gorm:"index" json:"-"`

	// 脱敏状态标记（非持久化，供前端表单感知是否已配置凭证）
	HasPassword   bool `gorm:"-" json:"has_password"`
	HasPrivateKey bool `gorm:"-" json:"has_private_key"`
}

func (DeployHost) TableName() string { return "deploy_hosts" }

func (h *DeployHost) BeforeCreate(tx *gorm.DB) error {
	if h.ID == "" {
		h.ID = NewUUID()
	}
	if h.Port == 0 {
		h.Port = 22
	}
	if h.AuthType == "" {
		h.AuthType = SSHAuthTypePassword
	}
	if h.Tags == nil {
		h.Tags = StringList{}
	}
	return h.encryptSecrets()
}

func (h *DeployHost) BeforeUpdate(tx *gorm.DB) error {
	if h.Tags == nil {
		h.Tags = StringList{}
	}
	return h.encryptSecrets()
}

func (h *DeployHost) AfterFind(tx *gorm.DB) error {
	if err := h.decryptSecrets(); err != nil {
		return err
	}
	h.SyncSecretFlags()
	return nil
}

// SyncSecretFlags 根据明文/密文非空状态刷新脱敏标记
func (h *DeployHost) SyncSecretFlags() {
	h.HasPassword = h.Password != ""
	h.HasPrivateKey = h.PrivateKey != ""
}

func (h *DeployHost) encryptSecrets() error {
	for _, field := range []*string{&h.Password, &h.PrivateKey} {
		encrypted, err := crypto.EncryptIfPlain(*field)
		if err != nil {
			return err
		}
		*field = encrypted
	}
	return nil
}

func (h *DeployHost) decryptSecrets() error {
	for _, field := range []*string{&h.Password, &h.PrivateKey} {
		decrypted, err := crypto.DecryptIfEncrypted(*field)
		if err != nil {
			return err
		}
		*field = decrypted
	}
	return nil
}

// HasAnyTag 判断主机标签与给定环境可见标签集合是否有交集；
// allowedTags 为空表示环境不限制标签（允许全部主机）
func (h *DeployHost) MatchesEnvTags(allowedTags []string) bool {
	if len(allowedTags) == 0 {
		return true
	}
	set := make(map[string]struct{}, len(allowedTags))
	for _, t := range allowedTags {
		set[t] = struct{}{}
	}
	for _, t := range h.Tags {
		if _, ok := set[t]; ok {
			return true
		}
	}
	return false
}
