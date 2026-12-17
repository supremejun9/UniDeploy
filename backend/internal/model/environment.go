package model

import (
	"time"

	"github.com/unideploy/unideploy/pkg/crypto"
	"gorm.io/gorm"
)

type Environment struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0002：仅约束未软删环境
	Name          string `gorm:"uniqueIndex:idx_environments_name_active,where:deleted_at IS NULL;size:100;not null" json:"name"`
	K8sClusterURL string `gorm:"column:k8s_cluster_url;size:255;not null" json:"k8s_cluster_url"`
	K8sKubeconfig string `gorm:"column:k8s_kubeconfig;type:text;not null" json:"-"`
	ArgoCDURL     string `gorm:"column:argocd_url;size:255;not null" json:"argocd_url"`
	ArgoCDToken   string `gorm:"column:argocd_token;size:500;not null" json:"-"`
	// RegistryURL 历史遗留字段（已由应用/环境构建配置 + 镜像凭证取代，保留列兼容旧响应与回滚，不再必填）
	RegistryURL   string `gorm:"column:registry_url;size:255;not null;default:''" json:"registry_url"`
	IsActive      bool   `gorm:"column:is_active;default:true" json:"is_active"`
	// 生产部署审批配置
	RequireApproval  bool       `gorm:"column:require_approval;default:false" json:"require_approval"`
	DefaultApprovers StringList `gorm:"column:default_approvers;type:jsonb" json:"default_approvers"`
	// ApprovalStepsConfig 多级审批链配置（R22）：非空时审批按链展开（展开物化到
	// approval_steps），空时走单级 default_approvers 路径（向后兼容，旧数据不迁移）
	ApprovalStepsConfig ApprovalStepConfigList `gorm:"column:approval_steps_config;type:jsonb" json:"approval_steps_config"`
	// 回滚审批独立开关：默认 false（回滚是故障恢复动作，免审批保证 MTTR）；
	// 置 true 时该环境的回滚与部署同样走审批流
	RollbackRequireApproval bool `gorm:"column:rollback_require_approval;default:false" json:"rollback_require_approval"`
	// 生产环境显式标记：角色限制（部署/回滚）与 Pod 生产操作开关均以此为准，
	// 不再依赖环境命名约定（name=="prod"）
	IsProduction bool `gorm:"column:is_production;default:false" json:"is_production"`
	// 连通性测试结果（test-connection 时写入，仪表盘复用）
	LastConnectionStatus string         `gorm:"column:last_connection_status;size:20;default:'unknown'" json:"last_connection_status"`
	LastConnectionAt     *time.Time     `gorm:"column:last_connection_at" json:"last_connection_at"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
	DeletedAt            gorm.DeletedAt `gorm:"index" json:"-"`
	// Counts 环境关联统计（List 接口装配，非持久化）
	Counts *EnvironmentCounts `gorm:"-" json:"counts,omitempty"`
}

// EnvironmentCounts 环境关联统计
type EnvironmentCounts struct {
	Applications        int64 `json:"applications"`         // 部署过(含历史)的去重应用数
	Deployments         int64 `json:"deployments"`          // 总部署数
	ActiveDeployments   int64 `json:"active_deployments"`   // 在途部署数(pending_approval/approved/pending/running)
	RegisteredTakeovers int64 `json:"registered_takeovers"` // registered 接管绑定数
}

func (e *Environment) BeforeCreate(tx *gorm.DB) error {
	if e.ID == "" {
		e.ID = NewUUID()
	}
	return e.encryptSecrets()
}

func (e *Environment) BeforeUpdate(tx *gorm.DB) error {
	return e.encryptSecrets()
}

func (e *Environment) AfterFind(tx *gorm.DB) error {
	return e.decryptSecrets()
}

func (e *Environment) encryptSecrets() error {
	for _, field := range []*string{&e.K8sKubeconfig, &e.ArgoCDToken} {
		encrypted, err := crypto.EncryptIfPlain(*field)
		if err != nil {
			return err
		}
		*field = encrypted
	}
	return nil
}

func (e *Environment) decryptSecrets() error {
	for _, field := range []*string{&e.K8sKubeconfig, &e.ArgoCDToken} {
		decrypted, err := crypto.DecryptIfEncrypted(*field)
		if err != nil {
			return err
		}
		*field = decrypted
	}
	return nil
}
