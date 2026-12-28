package model

import (
	"errors"
	"regexp"
	"time"

	"github.com/unideploy/unideploy/pkg/crypto"
	"gorm.io/gorm"
)

// Native 构建凭证类型（build_credentials.type，挂载路径见 internal/native 二期接线）
const (
	// BuildCredentialTypeMavenSettings Maven settings.xml（挂载 ~/.m2/settings.xml）
	BuildCredentialTypeMavenSettings = "maven_settings"
	// BuildCredentialTypeNpmrc NPM .npmrc（挂载 ~/.npmrc）
	BuildCredentialTypeNpmrc = "npmrc"
	// BuildCredentialTypeGitToken Git 访问令牌（构建容器内 insteadOf 重写，服务 go mod 等私仓拉取）
	BuildCredentialTypeGitToken = "git_token"
)

// IsValidBuildCredentialType 校验构建凭证类型
func IsValidBuildCredentialType(t string) bool {
	switch t {
	case BuildCredentialTypeMavenSettings, BuildCredentialTypeNpmrc, BuildCredentialTypeGitToken:
		return true
	}
	return false
}

// gitHostPattern Git 私仓 Host 白名单：主机段（字母/数字/点/下划线/连字符）+ 可选端口。
// host 会被拼进 .gitconfig insteadOf 行（构建容器内由 git 解析），
// 换行/方括号等结构字符可注入任意 gitconfig 指令（credential.helper 等具命令执行
// 语义），因此入库前白名单拦截，渲染端同规则防御存量脏数据
var gitHostPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]+(:[0-9]+)?$`)

// IsValidGitHost 校验 Git 私仓 Host（如 gitlab.example.com 或 192.168.1.10:8443）
func IsValidGitHost(host string) bool {
	return gitHostPattern.MatchString(host)
}

var ErrBuildCredentialNotFound = errors.New("build credential not found")

// BuildCredential Native 构建凭证：编译期私有依赖库的认证材料（全局凭证库）。
// Secret 整文件内容 AES 加密存储，JSON 不回显；仅 git_token 类型使用 Host
// （渲染 .gitconfig insteadOf 的目标私仓 host，其余类型忽略）
type BuildCredential struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0040：仅约束未软删记录
	Name string `gorm:"uniqueIndex:idx_build_credentials_name,where:deleted_at IS NULL;size:255;not null" json:"name"`
	Type string `gorm:"size:50;not null" json:"type"`
	// Secret 凭证内容（settings.xml / .npmrc 全文或 Git Token，AES 加密存储，JSON 中不回显）
	Secret string `gorm:"type:text" json:"-"`
	// Host 私仓 host（git_token 专用，如 gitlab.example.com；其余类型为空）
	Host string `gorm:"size:255;not null;default:''" json:"host,omitempty"`
	// Remarks 用途备注
	Remarks   string     `gorm:"size:500;not null;default:''" json:"remarks,omitempty"`
	CreatedBy string     `gorm:"size:255;not null;default:''" json:"created_by"`
	ExpiresAt *time.Time `gorm:"column:expires_at" json:"expires_at,omitempty"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (c *BuildCredential) BeforeCreate(tx *gorm.DB) error {
	if c.ID == "" {
		c.ID = NewUUID()
	}
	return c.encryptSecrets()
}

func (c *BuildCredential) BeforeUpdate(tx *gorm.DB) error {
	return c.encryptSecrets()
}

func (c *BuildCredential) AfterFind(tx *gorm.DB) error {
	return c.decryptSecrets()
}

func (c *BuildCredential) encryptSecrets() error {
	encrypted, err := crypto.EncryptIfPlain(c.Secret)
	if err != nil {
		return err
	}
	c.Secret = encrypted
	return nil
}

func (c *BuildCredential) decryptSecrets() error {
	decrypted, err := crypto.DecryptIfEncrypted(c.Secret)
	if err != nil {
		return err
	}
	c.Secret = decrypted
	return nil
}

// TableName 对齐 migrations/0040 表名
func (BuildCredential) TableName() string { return "build_credentials" }
