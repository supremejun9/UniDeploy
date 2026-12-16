package repository

import (
	"context"
	"errors"
	"unicode/utf8"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type RoleRepository struct {
	db *gorm.DB
}

func NewRoleRepository(db *gorm.DB) *RoleRepository {
	return &RoleRepository{db: db}
}

func (r *RoleRepository) List(ctx context.Context) ([]model.Role, error) {
	var roles []model.Role
	err := r.db.WithContext(ctx).Order("is_system DESC, name ASC").Find(&roles).Error
	return roles, err
}

func (r *RoleRepository) FindByID(ctx context.Context, id string) (*model.Role, error) {
	var role model.Role
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&role).Error; err != nil {
		return nil, err
	}
	return &role, nil
}

func (r *RoleRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.Role{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

func (r *RoleRepository) Create(ctx context.Context, role *model.Role) error {
	return r.db.WithContext(ctx).Create(role).Error
}

func (r *RoleRepository) Update(ctx context.Context, role *model.Role) error {
	return r.db.WithContext(ctx).Model(role).
		Select("description", "permissions", "updated_at").
		Updates(role).Error
}

func (r *RoleRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var role model.Role
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&role, "id = ?", id).Error; err != nil {
			return err
		}
		if role.IsSystem {
			return errx.Validation("内置角色不可删除")
		}
		var users int64
		if err := tx.Model(&model.UserRole{}).Where("role_id = ?", id).Count(&users).Error; err != nil {
			return err
		}
		if users != 0 {
			return errx.Conflict("仍有用户被分配该角色，请先调整用户角色")
		}
		return tx.Delete(&role).Error
	})
}

func (r *RoleRepository) SetUserRoles(ctx context.Context, userID string, roleNames []string, operator string) (*model.User, []model.Role, error) {
	if len(roleNames) == 0 {
		return nil, nil, errx.Validation("至少分配一个角色")
	}
	if utf8.RuneCountInString(roleNames[0]) > 50 {
		return nil, nil, errx.Validation("主角色名不能超过 50 字符")
	}
	var user model.User
	resolved := make([]model.Role, 0, len(roleNames))
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&user, "id = ?", userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errx.NotFound("用户不存在")
			}
			return err
		}
		if user.Username == operator {
			return errx.Validation("不能修改自己的角色（避免失去管理员权限）")
		}
		// Role deletion must not pass its membership check while a new assignment is being committed.
		var roles []model.Role
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Where("name IN ?", roleNames).Order("id").Find(&roles).Error; err != nil {
			return err
		}
		byName := make(map[string]model.Role, len(roles))
		for _, role := range roles {
			byName[role.Name] = role
		}
		links := make([]model.UserRole, 0, len(roleNames))
		for _, name := range roleNames {
			role, ok := byName[name]
			if !ok {
				return errx.Validation("角色不存在或重复: " + name)
			}
			delete(byName, name)
			links = append(links, model.UserRole{UserID: userID, RoleID: role.ID})
			resolved = append(resolved, role)
		}
		if err := tx.Where("user_id = ?", userID).Delete(&model.UserRole{}).Error; err != nil {
			return err
		}
		if err := tx.Create(&links).Error; err != nil {
			return err
		}
		user.Role = resolved[0].Name
		return tx.Model(&user).Update("role", user.Role).Error
	})
	if err != nil {
		return nil, nil, err
	}
	return &user, resolved, nil
}

// Read the fallback role and its assignments in one database snapshot, without per-replica caching.
func (r *RoleRepository) EffectivePermissions(ctx context.Context, userID string) (map[string]struct{}, error) {
	var rows []struct {
		PrimaryRole string
		Assignment  *string
		Permissions model.StringList
	}
	if err := r.db.WithContext(ctx).Table("users u").
		Select("u.role AS primary_role, ur.role_id AS assignment, r.permissions").
		Joins("LEFT JOIN user_roles ur ON ur.user_id = u.id").
		Joins("LEFT JOIN roles r ON r.id = ur.role_id AND r.deleted_at IS NULL").
		Where("u.id = ? AND u.deleted_at IS NULL", userID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	perms := make(map[string]struct{})
	for _, row := range rows {
		values := row.Permissions
		if row.Assignment == nil {
			values = model.BuiltinPermissions(row.PrimaryRole)
		}
		for _, permission := range values {
			perms[permission] = struct{}{}
		}
	}
	return perms, nil
}

// EffectiveRoles 返回用户全部有效角色名（多角色判定单一事实源，与 EffectivePermissions 同源）：
// 有显式 user_roles 分配时取全部分配且未软删的角色名；无显式分配时回退内置主角色 users.role。
// 用户不存在/无有效角色返回空切片（调用方回退主角色或拒绝）
func (r *RoleRepository) EffectiveRoles(ctx context.Context, userID string) ([]string, error) {
	var rows []struct {
		PrimaryRole string
		Assignment  *string
		RoleName    *string
	}
	if err := r.db.WithContext(ctx).Table("users u").
		Select("u.role AS primary_role, ur.role_id AS assignment, r.name AS role_name").
		Joins("LEFT JOIN user_roles ur ON ur.user_id = u.id").
		Joins("LEFT JOIN roles r ON r.id = ur.role_id AND r.deleted_at IS NULL").
		Where("u.id = ? AND u.deleted_at IS NULL", userID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	roles := make([]string, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		name := row.PrimaryRole
		if row.Assignment != nil {
			name = ""
			if row.RoleName != nil {
				name = *row.RoleName
			}
		}
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		roles = append(roles, name)
	}
	return roles, nil
}

// effectiveRoleAllowedTx 在事务内判定用户是否具备指定有效角色（多角色并集，含无显式分配时
// 的主角色回退）。有效角色为空（用户无显式分配且无主角色 / 分配已失效）按不命中处理
func effectiveRoleAllowedTx(tx *gorm.DB, userID, want string) (bool, error) {
	ctx := context.Background()
	if tx.Statement != nil && tx.Statement.Context != nil {
		ctx = tx.Statement.Context
	}
	roles, err := NewRoleRepository(tx).EffectiveRoles(ctx, userID)
	if err != nil {
		return false, err
	}
	for _, r := range roles {
		if r == want {
			return true, nil
		}
	}
	return false, nil
}

// UserRoleIDs 返回用户显式分配的角色 ID
func (r *RoleRepository) UserRoleIDs(ctx context.Context, userID string) ([]string, error) {
	var links []model.UserRole
	if err := r.db.WithContext(ctx).Where("user_id = ?", userID).Find(&links).Error; err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(links))
	for _, link := range links {
		ids = append(ids, link.RoleID)
	}
	return ids, nil
}

// UserRoles 返回用户显式分配的角色（含角色详情）
func (r *RoleRepository) UserRoles(ctx context.Context, userID string) ([]model.Role, error) {
	var roles []model.Role
	err := r.db.WithContext(ctx).
		Joins("JOIN user_roles ur ON ur.role_id = roles.id").
		Where("ur.user_id = ?", userID).
		Find(&roles).Error
	return roles, err
}
