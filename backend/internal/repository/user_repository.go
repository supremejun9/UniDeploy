package repository

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type UserRepository struct {
	db *gorm.DB
}

func NewUserRepository(db *gorm.DB) *UserRepository {
	return &UserRepository{db: db}
}

func (r *UserRepository) FindByUsername(ctx context.Context, username string) (*model.User, error) {
	var u model.User
	if err := r.db.WithContext(ctx).Where("username = ?", username).First(&u).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

// FindByUsernameUnscoped 含软删除记录的按用户名查询（供 LDAP 防复活检查）
func (r *UserRepository) FindByUsernameUnscoped(ctx context.Context, username string) (*model.User, error) {
	var u model.User
	if err := r.db.WithContext(ctx).Unscoped().Where("username = ?", username).First(&u).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

// ListAllUsernamesUnscoped 批量加载全部用户名（含软删除），供 LDAP 同步单次查表消除 N+1 并防复活
func (r *UserRepository) ListAllUsernamesUnscoped(ctx context.Context) (map[string]struct{}, error) {
	var names []string
	if err := r.db.WithContext(ctx).Unscoped().Model(&model.User{}).Pluck("username", &names).Error; err != nil {
		return nil, err
	}
	out := make(map[string]struct{}, len(names))
	for _, n := range names {
		out[n] = struct{}{}
	}
	return out, nil
}

// UserOption 轻量用户目录选项（应用成员邀请下拉，仅暴露最小字段）
type UserOption struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Email    string `json:"email"`
}

// SearchOptions 按用户名或邮箱搜索活跃（未软删）用户轻量目录，最多返回 limit 条
func (r *UserRepository) SearchOptions(ctx context.Context, q string, limit int) ([]UserOption, error) {
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	query := r.db.WithContext(ctx).Model(&model.User{}).Select("id", "username", "email")
	if trimmed := strings.TrimSpace(q); trimmed != "" {
		like := "%" + trimmed + "%"
		query = query.Where("username ILIKE ? OR email ILIKE ?", like, like)
	}
	out := make([]UserOption, 0, limit)
	if err := query.Order("username ASC").Limit(limit).Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

func (r *UserRepository) FindByID(ctx context.Context, id string) (*model.User, error) {
	var u model.User
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&u).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

// ExistsByID 判断用户 ID 是否存在（未删除），供成员添加前的目标用户校验
func (r *UserRepository) ExistsByID(ctx context.Context, id string) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", id).Count(&n).Error
	return n > 0, err
}

func (r *UserRepository) Create(ctx context.Context, u *model.User) error {
	return r.db.WithContext(ctx).Create(u).Error
}

func (r *UserRepository) UpdateEmail(ctx context.Context, id, email string) error {
	return r.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", id).Update("email", email).Error
}

// UpdateCredentials 更新密码哈希并写入新的 Token 版本（旧 Token 全部吊销）
func (r *UserRepository) UpdateCredentials(ctx context.Context, id string, passwordHash string, tokenVersion int) error {
	return r.db.WithContext(ctx).Model(&model.User{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"password_hash": passwordHash,
			"token_version": tokenVersion,
			"updated_at":    time.Now(),
		}).Error
}

func (r *UserRepository) Count(ctx context.Context) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.User{}).Count(&n).Error
	return n, err
}

type UserListFilter struct {
	Role string
}

func (r *UserRepository) List(ctx context.Context, filter UserListFilter) ([]model.User, error) {
	query := r.db.WithContext(ctx).Model(&model.User{})
	if filter.Role != "" {
		query = query.Where("role = ?", filter.Role)
	}
	var users []model.User
	err := query.Order("created_at DESC").Find(&users).Error
	return users, err
}

func (r *UserRepository) ExistsByName(ctx context.Context, username string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.User{}).Where("username = ?", username)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// lockUsersAndActiveAdminsTx 在同一事务内按主键升序锁住目标用户与全部活跃 admin 用户行，
// 避免并发降级/删除最后一个管理员的竞态与交叉加锁死锁。返回全部活跃 admin 的用户 ID 列表。
func lockUsersAndActiveAdminsTx(tx *gorm.DB, targetUserID string) ([]string, error) {
	var lockedIDs []string
	if err := tx.Raw(`
		SELECT u.id FROM users u
		WHERE u.deleted_at IS NULL AND (
			u.id = ?
			OR EXISTS (
				SELECT 1 FROM user_roles ur
				JOIN roles r ON r.id = ur.role_id AND r.deleted_at IS NULL
				WHERE ur.user_id = u.id AND r.name = ?
			)
			OR (NOT EXISTS (SELECT 1 FROM user_roles ur WHERE ur.user_id = u.id) AND u.role = ?)
		)
		ORDER BY u.id ASC
		FOR UPDATE OF u
	`, targetUserID, model.RoleAdmin, model.RoleAdmin).Scan(&lockedIDs).Error; err != nil {
		return nil, err
	}
	var adminIDs []string
	if err := tx.Raw(`
		SELECT u.id FROM users u
		WHERE u.deleted_at IS NULL AND (
			EXISTS (
				SELECT 1 FROM user_roles ur
				JOIN roles r ON r.id = ur.role_id AND r.deleted_at IS NULL
				WHERE ur.user_id = u.id AND r.name = ?
			)
			OR (NOT EXISTS (SELECT 1 FROM user_roles ur WHERE ur.user_id = u.id) AND u.role = ?)
		)
		ORDER BY u.id ASC
	`, model.RoleAdmin, model.RoleAdmin).Scan(&adminIDs).Error; err != nil {
		return nil, err
	}
	return adminIDs, nil
}

// Delete 删除用户（软删除）并在同一事务清理 SSO 身份绑定、角色分配与应用成员记录：
// 软删不触发 user_identities 的 ON DELETE CASCADE，残留绑定会让该 subject
// 永久 403 且无法重新绑定到其他账号（唯一索引仍占用）；残留应用成员会保留幽灵记录
func (r *UserRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return deleteUserCascadeTx(tx, id)
	})
}

// DeleteProtected 在单事务内校验自删、非 admin 不可删 admin、不可删最后一个活跃 admin，
// 通过后执行软删除及关联清理，消除并发删除最后一名管理员的竞态
func (r *UserRepository) DeleteProtected(ctx context.Context, id string, operator string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		adminIDs, err := lockUsersAndActiveAdminsTx(tx, id)
		if err != nil {
			return err
		}
		var user model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&user, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errx.NotFound("用户不存在")
			}
			return err
		}
		if user.Username == operator {
			return errx.Validation("不能删除当前登录的账号")
		}
		if slices.Contains(adminIDs, user.ID) {
			// 目标是有效 admin：仅有效 admin 操作者可删，且不可删最后一个活跃 admin
			var op model.User
			if err := tx.Select("id", "role").Where("username = ?", operator).First(&op).Error; err != nil {
				return errx.Forbidden("仅 admin 可以删除 admin 账号")
			}
			opIsAdmin, oerr := effectiveRoleAllowedTx(tx, op.ID, model.RoleAdmin)
			if oerr != nil {
				return errx.ServiceUnavailableDetail("角色信息查询失败，请稍后重试", oerr)
			}
			if !opIsAdmin {
				return errx.Forbidden("仅 admin 可以删除 admin 账号")
			}
			if len(adminIDs) <= 1 {
				return errx.Conflict("系统至少保留一名活跃管理员，不能删除最后一个管理员账号")
			}
		}
		return deleteUserCascadeTx(tx, id)
	})
}

func deleteUserCascadeTx(tx *gorm.DB, id string) error {
	if err := tx.Delete(&model.User{}, "id = ?", id).Error; err != nil {
		return err
	}
	if err := tx.Where("user_id = ?", id).Delete(&model.UserIdentity{}).Error; err != nil {
		return err
	}
	if err := tx.Where("user_id = ?", id).Delete(&model.UserRole{}).Error; err != nil {
		return err
	}
	return tx.Where("user_id = ?", id).Delete(&model.ApplicationMember{}).Error
}
