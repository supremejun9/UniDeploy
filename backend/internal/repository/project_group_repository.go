package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

// ProjectGroupMemberView 项目组成员视图（含用户名与邮箱，供前端成员抽屉展示）
type ProjectGroupMemberView struct {
	ID             string    `json:"id"`
	ProjectGroupID string    `json:"project_group_id"`
	UserID         string    `json:"user_id"`
	Username       string    `json:"username"`
	Email          string    `json:"email"`
	Role           string    `json:"role"`
	CreatedAt      time.Time `json:"created_at"`
}

// ProjectGroupRepository 项目/业务组及其成员持久化。
type ProjectGroupRepository struct {
	db *gorm.DB
}

func NewProjectGroupRepository(db *gorm.DB) *ProjectGroupRepository {
	return &ProjectGroupRepository{db: db}
}

// List 返回全部活跃项目组，并批量装配 application_count 与 member_count（零 N+1）。
func (r *ProjectGroupRepository) List(ctx context.Context) ([]model.ProjectGroup, error) {
	var groups []model.ProjectGroup
	if err := r.db.WithContext(ctx).
		Order("created_at ASC, name ASC").
		Find(&groups).Error; err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return groups, nil
	}
	ids := make([]string, 0, len(groups))
	idxByID := make(map[string]int, len(groups))
	for i := range groups {
		ids = append(ids, groups[i].ID)
		idxByID[groups[i].ID] = i
	}

	var appCounts []struct {
		ProjectID string `gorm:"column:project_id"`
		N         int64  `gorm:"column:n"`
	}
	if err := r.db.WithContext(ctx).
		Model(&model.Application{}).
		Select("project_id::text AS project_id, COUNT(*) AS n").
		Where("project_id IN ?", ids).
		Group("project_id").
		Scan(&appCounts).Error; err != nil {
		return nil, err
	}
	for _, row := range appCounts {
		if idx, ok := idxByID[row.ProjectID]; ok {
			groups[idx].ApplicationCount = row.N
		}
	}

	var memberCounts []struct {
		ProjectGroupID string `gorm:"column:project_group_id"`
		N              int64  `gorm:"column:n"`
	}
	if err := r.db.WithContext(ctx).
		Model(&model.ProjectGroupMember{}).
		Select("project_group_members.project_group_id::text AS project_group_id, COUNT(*) AS n").
		Joins("JOIN users u ON u.id = project_group_members.user_id AND u.deleted_at IS NULL").
		Where("project_group_members.project_group_id IN ?", ids).
		Group("project_group_members.project_group_id").
		Scan(&memberCounts).Error; err != nil {
		return nil, err
	}
	for _, row := range memberCounts {
		if idx, ok := idxByID[row.ProjectGroupID]; ok {
			groups[idx].MemberCount = row.N
		}
	}
	return groups, nil
}

func (r *ProjectGroupRepository) FindByID(ctx context.Context, id string) (*model.ProjectGroup, error) {
	var g model.ProjectGroup
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&g).Error; err != nil {
		return nil, err
	}
	return &g, nil
}

func (r *ProjectGroupRepository) FindByIDs(ctx context.Context, ids []string) (map[string]model.ProjectGroup, error) {
	out := make(map[string]model.ProjectGroup, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var groups []model.ProjectGroup
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&groups).Error; err != nil {
		return nil, err
	}
	for _, g := range groups {
		out[g.ID] = g
	}
	return out, nil
}

func (r *ProjectGroupRepository) ExistsByName(ctx context.Context, name, excludeID string) (bool, error) {
	var n int64
	q := r.db.WithContext(ctx).Model(&model.ProjectGroup{}).Where("name = ?", name)
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	err := q.Count(&n).Error
	return n > 0, err
}

func (r *ProjectGroupRepository) Create(ctx context.Context, g *model.ProjectGroup) error {
	return r.db.WithContext(ctx).Create(g).Error
}

func (r *ProjectGroupRepository) Update(ctx context.Context, g *model.ProjectGroup) error {
	return r.db.WithContext(ctx).Model(g).
		Select("name", "code", "description", "updated_at").
		Updates(g).Error
}

// Delete 事务内先把 applications.project_id 置 NULL，再软删除项目组成员与项目组本身（绝不级联删应用）。
func (r *ProjectGroupRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var g model.ProjectGroup
		if err := tx.Where("id = ?", id).First(&g).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.Application{}).
			Where("project_id = ?", id).
			Update("project_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Delete(&model.ProjectGroupMember{}, "project_group_id = ?", id).Error; err != nil {
			return err
		}
		return tx.Delete(&model.ProjectGroup{}, "id = ?", id).Error
	})
}

func (r *ProjectGroupRepository) ListMembers(ctx context.Context, groupID string) ([]ProjectGroupMemberView, error) {
	var members []ProjectGroupMemberView
	err := r.db.WithContext(ctx).Model(&model.ProjectGroupMember{}).
		Select("project_group_members.id::text AS id, project_group_members.project_group_id::text AS project_group_id, project_group_members.user_id::text AS user_id, users.username, users.email, project_group_members.role, project_group_members.created_at").
		Joins("JOIN users ON users.id = project_group_members.user_id AND users.deleted_at IS NULL").
		Where("project_group_members.project_group_id = ?", groupID).
		Order("project_group_members.created_at ASC").
		Scan(&members).Error
	if members == nil {
		members = []ProjectGroupMemberView{}
	}
	return members, err
}

func (r *ProjectGroupRepository) RoleInGroup(ctx context.Context, groupID, userID string) (string, bool, error) {
	var m model.ProjectGroupMember
	err := r.db.WithContext(ctx).
		Where("project_group_id = ? AND user_id = ?", groupID, userID).
		First(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	return m.Role, true, nil
}

// AddMember 添加或恢复项目组成员。
func (r *ProjectGroupRepository) AddMember(ctx context.Context, groupID, userID, role string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing model.ProjectGroupMember
		err := tx.Unscoped().Take(&existing, "project_group_id = ? AND user_id = ?", groupID, userID).Error
		if err == nil {
			return tx.Unscoped().Model(&existing).Updates(map[string]any{"role": role, "deleted_at": nil, "updated_at": time.Now()}).Error
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		return tx.Create(&model.ProjectGroupMember{
			ProjectGroupID: groupID,
			UserID:         userID,
			Role:           role,
		}).Error
	})
}

// RemoveMember 软删项目组成员。
func (r *ProjectGroupRepository) RemoveMember(ctx context.Context, groupID, userID string) error {
	return r.db.WithContext(ctx).
		Delete(&model.ProjectGroupMember{}, "project_group_id = ? AND user_id = ?", groupID, userID).Error
}

// RoleForApp 查询用户通过应用所属活跃项目组继承得到的角色；无继承关系返回 ("", false, nil)。
func (r *ProjectGroupRepository) RoleForApp(ctx context.Context, appID, userID string) (string, bool, error) {
	var row struct {
		Role string `gorm:"column:role"`
	}
	err := r.db.WithContext(ctx).
		Table("applications a").
		Select("pgm.role").
		Joins("JOIN project_groups pg ON pg.id = a.project_id AND pg.deleted_at IS NULL").
		Joins("JOIN project_group_members pgm ON pgm.project_group_id = pg.id AND pgm.user_id = ? AND pgm.deleted_at IS NULL", userID).
		Where("a.id = ? AND a.deleted_at IS NULL AND a.project_id IS NOT NULL", appID).
		Take(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	return row.Role, true, nil
}

// ListAppIDsByUser 返回用户通过项目组成员关系继承可见的全部活跃应用 ID。
func (r *ProjectGroupRepository) ListAppIDsByUser(ctx context.Context, userID string) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).
		Table("applications a").
		Select("a.id::text").
		Joins("JOIN project_groups pg ON pg.id = a.project_id AND pg.deleted_at IS NULL").
		Joins("JOIN project_group_members pgm ON pgm.project_group_id = pg.id AND pgm.user_id = ? AND pgm.deleted_at IS NULL", userID).
		Where("a.deleted_at IS NULL AND a.project_id IS NOT NULL").
		Pluck("a.id::text", &ids).Error
	return ids, err
}
