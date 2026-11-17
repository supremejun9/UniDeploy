package model

import (
	"time"

	"gorm.io/gorm"
)

// UserIdentity 外部身份（OAuth2/OIDC）绑定：以 (issuer, subject) 唯一定位平台账号，
// 不以 IdP 侧可自定义的用户名匹配。索引名与 migrations/0051 一致（唯一冲突按名判定）
type UserIdentity struct {
	ID        string    `gorm:"primaryKey;type:uuid" json:"id"`
	UserID    string    `gorm:"type:uuid;not null;uniqueIndex:uk_user_identities_user_issuer,priority:1" json:"user_id"`
	Issuer    string    `gorm:"size:512;not null;uniqueIndex:uk_user_identities_issuer_subject,priority:1;uniqueIndex:uk_user_identities_user_issuer,priority:2" json:"issuer"`
	Subject   string    `gorm:"size:255;not null;uniqueIndex:uk_user_identities_issuer_subject,priority:2" json:"subject"`
	CreatedAt time.Time `gorm:"not null" json:"created_at"`

	User *User `gorm:"foreignKey:UserID;constraint:OnDelete:CASCADE" json:"-"`
}

func (i *UserIdentity) BeforeCreate(tx *gorm.DB) error {
	if i.ID == "" {
		i.ID = NewUUID()
	}
	return nil
}
