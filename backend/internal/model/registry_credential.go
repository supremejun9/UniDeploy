package model

import (
	"time"

	"github.com/unideploy/unideploy/pkg/crypto"
	"gorm.io/gorm"
)

// 镜像仓库凭证类型（与应用 registry_type 对应）
const (
	CredentialTypeHarbor         = "harbor"
	CredentialTypeDockerHub      = "dockerhub"
	CredentialTypeHuaweiCloudSWR = "huaweicloud_swr"
)

// IsValidCredentialType 校验凭证类型
func IsValidCredentialType(t string) bool {
	switch t {
	case CredentialTypeHarbor, CredentialTypeDockerHub, CredentialTypeHuaweiCloudSWR:
		return true
	}
	return false
}

// RegistryCredential 镜像仓库凭证（用户名/AK + 密码/SK，Secret 加密存储）
type RegistryCredential struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0009：仅约束未软删凭证
	Name     string `gorm:"uniqueIndex:idx_registry_credentials_name,where:deleted_at IS NULL;size:255;not null" json:"name"`
	Type     string `gorm:"size:50;not null" json:"type"`
	Username string `gorm:"size:255" json:"username"`
	// Secret 密码/SecretKey（AES 加密存储，JSON 中不回显）
	Secret string `gorm:"size:1000" json:"-"`
	// RegistryURL 仓库地址（Harbor 必填，如 https://harbor.example.com；DockerHub/SWR 可空）
	RegistryURL string `gorm:"size:500" json:"registry_url,omitempty"`
	// Region 华为云 SWR 专用：IAM 区域（其他类型忽略）
	Region string `gorm:"size:100" json:"region,omitempty"`
	// ProjectID 华为云 SWR 专用：IAM 项目 ID（测试连通性时可选，拉取 Tag 必填）
	ProjectID             string     `gorm:"size:100" json:"project_id,omitempty"`
	InsecureSkipTLSVerify bool       `gorm:"column:insecure_skip_tls_verify;not null;default:false" json:"insecure_skip_tls_verify"`
	ExpiresAt             *time.Time `gorm:"column:expires_at" json:"expires_at,omitempty"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (c *RegistryCredential) BeforeCreate(tx *gorm.DB) error {
	if c.ID == "" {
		c.ID = NewUUID()
	}
	return c.encryptSecrets()
}

func (c *RegistryCredential) BeforeUpdate(tx *gorm.DB) error {
	return c.encryptSecrets()
}

func (c *RegistryCredential) AfterFind(tx *gorm.DB) error {
	return c.decryptSecrets()
}

func (c *RegistryCredential) encryptSecrets() error {
	encrypted, err := crypto.EncryptIfPlain(c.Secret)
	if err != nil {
		return err
	}
	c.Secret = encrypted
	return nil
}

func (c *RegistryCredential) decryptSecrets() error {
	decrypted, err := crypto.DecryptIfEncrypted(c.Secret)
	if err != nil {
		return err
	}
	c.Secret = decrypted
	return nil
}
