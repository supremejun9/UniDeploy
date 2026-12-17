package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// idxArtifactUniqueVersion 部分唯一索引名（migrations/0018 与 AutoMigrate 同名），
// 并发上传同名同版本时唯一冲突兜底的判定依据
const idxArtifactUniqueVersion = "idx_artifacts_repo_name_version"

// IsDuplicateArtifact 判断写入错误是否由制品同名同版本唯一索引（并发兜底）触发
func IsDuplicateArtifact(err error) bool {
	return err != nil && strings.Contains(err.Error(), idxArtifactUniqueVersion)
}

type ArtifactRepository struct {
	db *gorm.DB
}

func NewArtifactRepository(db *gorm.DB) *ArtifactRepository {
	return &ArtifactRepository{db: db}
}

func (r *ArtifactRepository) List(ctx context.Context) ([]model.ArtifactRepository, error) {
	var repos []model.ArtifactRepository
	// ArtifactRepository 模型无关联字段，不 Preload（误加关联会直接 500）
	err := r.db.WithContext(ctx).Order("created_at DESC").Find(&repos).Error
	return repos, err
}

func (r *ArtifactRepository) FindByID(ctx context.Context, id string) (*model.ArtifactRepository, error) {
	var repo model.ArtifactRepository
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&repo).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		return nil, err
	}
	return &repo, nil
}

func (r *ArtifactRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.ArtifactRepository{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

func (r *ArtifactRepository) Create(ctx context.Context, repo *model.ArtifactRepository) error {
	return r.db.WithContext(ctx).Create(repo).Error
}

// DeleteWithArtifacts 软删仓库及其全部子制品（生产就绪第 13 项）：同一事务内
// 先锁仓库行（与覆盖上传锁序一致），再软删子制品、仓库，返回待物理清理的存储键。
// 已软删仓库在锁内查不到（gorm 软删过滤），返回 gorm.ErrRecordNotFound
func (r *ArtifactRepository) DeleteWithArtifacts(ctx context.Context, id string) ([]string, error) {
	var keys []string
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := r.LockRepositoryForWrite(tx, id); err != nil {
			return err
		}
		if err := tx.Model(&model.Artifact{}).
			Where("repository_id = ?", id).
			Pluck("storage_key", &keys).Error; err != nil {
			return err
		}
		if err := tx.Delete(&model.Artifact{}, "repository_id = ?", id).Error; err != nil {
			return err
		}
		return tx.Delete(&model.ArtifactRepository{}, "id = ?", id).Error
	})
	return keys, err
}

// CreateArtifactLocked 在仓库活跃校验事务内落库制品：与仓库删除互斥，避免
// 「查仓库存在→并发删除→插入制品」留下已删仓库下的可见行。锁用共享模式而非
// FOR UPDATE：子行外键在插入时对父行持有 KEY SHARE，共享锁与之兼容（并发上传
// 不互斥），仅与删除的 FOR UPDATE 冲突；删除先提交时共享锁重判 deleted_at
// 过滤后查无 → gorm.ErrRecordNotFound
func (r *ArtifactRepository) CreateArtifactLocked(ctx context.Context, artifact *model.Artifact) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var repo model.ArtifactRepository
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).
			Select("id").
			Where("id = ?", artifact.RepositoryID).
			First(&repo).Error; err != nil {
			return err
		}
		return r.CreateArtifactTx(tx, artifact)
	})
}

// ArtifactPage 制品分页结果（R14）
type ArtifactPage struct {
	Items    []model.Artifact `json:"items"`
	Total    int64            `json:"total"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
}

// ListArtifacts 制品分页列表（可按文件名/版本模糊过滤；批次 3.9 支持 application_id
// 过滤：应用详情制品页服务端过滤，替代全量拉取后前端 filter；默认 20 条/页，上限 100）
func (r *ArtifactRepository) ListArtifacts(ctx context.Context, repositoryID string, search string, applicationID string, page int, pageSize int) (*ArtifactPage, error) {
	return r.ListArtifactsForUser(ctx, repositoryID, search, applicationID, "", true, page, pageSize)
}

// ListArtifactsForUser 制品分页列表（R01 应用成员隔离）：非管理员仅返回未绑定应用的公共制品
// （application_id IS NULL）以及用户所属应用的制品。
func (r *ArtifactRepository) ListArtifactsForUser(ctx context.Context, repositoryID string, search string, applicationID string, memberUserID string, isAdmin bool, page int, pageSize int) (*ArtifactPage, error) {
	page = ClampPage(page)
	pageSize = ClampPageSize(pageSize, 20, 100)
	query := r.db.WithContext(ctx).Model(&model.Artifact{}).
		Preload("Application").
		Where("repository_id = ?", repositoryID)
	if search != "" {
		like := "%" + search + "%"
		query = query.Where("file_name ILIKE ? OR version ILIKE ?", like, like)
	}
	if applicationID != "" {
		query = query.Where("application_id = ?", applicationID)
	}
	if !isAdmin {
		if memberUserID == "" {
			query = query.Where("application_id IS NULL")
		} else {
			query = query.Where(
				"application_id IS NULL OR EXISTS (SELECT 1 FROM application_members am "+
					"WHERE am.application_id = artifacts.application_id "+
					"AND am.user_id = ? AND am.deleted_at IS NULL)",
				memberUserID,
			)
		}
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var artifacts []model.Artifact
	if err := query.Order("created_at DESC").
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Find(&artifacts).Error; err != nil {
		return nil, err
	}
	return &ArtifactPage{Items: artifacts, Total: total, Page: page, PageSize: pageSize}, nil
}

// HasInaccessibleAppArtifact 判断仓库内是否存在绑定了「当前非管理员无权访问应用」的未删除制品。
func (r *ArtifactRepository) HasInaccessibleAppArtifact(ctx context.Context, repositoryID string, memberUserID string) (bool, error) {
	var count int64
	query := r.db.WithContext(ctx).Model(&model.Artifact{}).
		Where("repository_id = ? AND application_id IS NOT NULL", repositoryID)
	if memberUserID != "" {
		query = query.Where(
			"NOT EXISTS (SELECT 1 FROM application_members am "+
				"WHERE am.application_id = artifacts.application_id "+
				"AND am.user_id = ? AND am.deleted_at IS NULL)",
			memberUserID,
		)
	}
	err := query.Count(&count).Error
	return count > 0, err
}

func (r *ArtifactRepository) FindArtifactByID(ctx context.Context, id string) (*model.Artifact, error) {
	var artifact model.Artifact
	if err := r.db.WithContext(ctx).Preload("Application").Where("id = ?", id).First(&artifact).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		return nil, err
	}
	return &artifact, nil
}

// ExistsArtifact 判断同仓库下是否已存在同名同版本制品（防静默覆盖的前置查重）
func (r *ArtifactRepository) ExistsArtifact(ctx context.Context, repositoryID string, fileName string, version string) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&model.Artifact{}).
		Where("repository_id = ? AND file_name = ? AND version = ?", repositoryID, fileName, version).
		Count(&count).Error
	return count > 0, err
}

// FindArtifactsByName 查询同仓库下同名同版本的全部制品记录（覆盖上传时定位旧物理文件）
func (r *ArtifactRepository) FindArtifactsByName(ctx context.Context, repositoryID string, fileName string, version string) ([]model.Artifact, error) {
	var artifacts []model.Artifact
	err := r.db.WithContext(ctx).
		Where("repository_id = ? AND file_name = ? AND version = ?", repositoryID, fileName, version).
		Find(&artifacts).Error
	return artifacts, err
}

// DeleteArtifactsByName 软删同仓库下同名同版本的全部制品记录（覆盖上传时清理旧记录；
// 旧物理文件由调用方按记录的 StorageKey 显式清理——每次上传的 StorageKey 独立，
// 不再依赖「新文件覆盖同名路径」的隐式替换）
func (r *ArtifactRepository) DeleteArtifactsByName(ctx context.Context, repositoryID string, fileName string, version string) (int64, error) {
	res := r.db.WithContext(ctx).Delete(&model.Artifact{},
		"repository_id = ? AND file_name = ? AND version = ?", repositoryID, fileName, version)
	return res.RowsAffected, res.Error
}

// FindArtifactsByNameTx 事务内版本：覆盖上传在仓库行锁内重查同名制品，
// 锁定的是其他并发覆盖提交后的最新已提交状态
func (r *ArtifactRepository) FindArtifactsByNameTx(tx *gorm.DB, repositoryID string, fileName string, version string) ([]model.Artifact, error) {
	var artifacts []model.Artifact
	err := tx.
		Where("repository_id = ? AND file_name = ? AND version = ?", repositoryID, fileName, version).
		Find(&artifacts).Error
	return artifacts, err
}

// DeleteArtifactsByNameTx 事务内版本：软删动作与行锁、落库同事务，失败整体回滚
func (r *ArtifactRepository) DeleteArtifactsByNameTx(tx *gorm.DB, repositoryID string, fileName string, version string) (int64, error) {
	res := tx.Delete(&model.Artifact{},
		"repository_id = ? AND file_name = ? AND version = ?", repositoryID, fileName, version)
	return res.RowsAffected, res.Error
}

// CreateArtifactTx 事务内版本：新记录与软删旧记录同事务提交，避免「旧已删、新未建」窗口
func (r *ArtifactRepository) CreateArtifactTx(tx *gorm.DB, artifact *model.Artifact) error {
	return tx.Create(artifact).Error
}

func (r *ArtifactRepository) DeleteArtifact(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&model.Artifact{}, "id = ?", id).Error
}

// ArtifactTombstone 已软删制品的对账锚点（D2 墓碑 GC：物理删除成功后硬删行）
type ArtifactTombstone struct {
	ID         string
	StorageKey string
}

// DeleteArtifactsCreatedBefore 制品 TTL 清理（R07，默认关闭）：软删 created_at 早于
// cutoff 的制品记录并返回本批存储键（D2：调用方同步物理删除对象，失败由墓碑 GC 兜底）。
// 单批最多 batchLimit 行，返回本批删除数与存储键
func (r *ArtifactRepository) DeleteArtifactsCreatedBefore(ctx context.Context, cutoff time.Time, batchLimit int) (int64, []string, error) {
	if batchLimit <= 0 {
		batchLimit = 1000
	}
	var rows []model.Artifact
	if err := r.db.WithContext(ctx).
		Where("created_at < ?", cutoff).
		Order("created_at").
		Limit(batchLimit).
		Find(&rows).Error; err != nil {
		return 0, nil, err
	}
	if len(rows) == 0 {
		return 0, nil, nil
	}
	ids := make([]string, 0, len(rows))
	keys := make([]string, 0, len(rows))
	for _, a := range rows {
		ids = append(ids, a.ID)
		keys = append(keys, a.StorageKey)
	}
	res := r.db.WithContext(ctx).Where("id IN ?", ids).Delete(&model.Artifact{})
	return res.RowsAffected, keys, res.Error
}

// FindArtifactTombstonesBefore 软删时间早于 cutoff 的墓碑行（D2 墓碑 GC 对账锚点）
func (r *ArtifactRepository) FindArtifactTombstonesBefore(ctx context.Context, cutoff time.Time, batchLimit int) ([]ArtifactTombstone, error) {
	if batchLimit <= 0 {
		batchLimit = 1000
	}
	var tombs []ArtifactTombstone
	err := r.db.WithContext(ctx).Unscoped().
		Model(&model.Artifact{}).
		Where("deleted_at IS NOT NULL AND deleted_at < ?", cutoff).
		Select("id", "storage_key").
		Order("deleted_at").
		Limit(batchLimit).
		Scan(&tombs).Error
	return tombs, err
}

// HardDeleteArtifactsByID 物理删除成功的墓碑行硬删（下轮 GC 不再扫描）
func (r *ArtifactRepository) HardDeleteArtifactsByID(ctx context.Context, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	res := r.db.WithContext(ctx).Unscoped().Where("id IN ?", ids).Delete(&model.Artifact{})
	return res.RowsAffected, res.Error
}

// Transaction 事务包装：制品覆盖上传的「行锁查重 → 清理旧记录 → 落库」序列
// 需要在同一事务内完成，错误即整体回滚
func (r *ArtifactRepository) Transaction(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return r.db.WithContext(ctx).Transaction(fn)
}

// LockRepositoryForWrite 仓库行写锁（SELECT ... FOR UPDATE，F-21）：
// 覆盖上传的「查重→软删旧记录→落库」是 check-then-act 序列，仅靠唯一索引无法
// 阻止两个覆盖上传交错——后到者在锁内重查时会见到先到者已提交的最新状态，
// 不会误删他方刚写入的制品。锁粒度为仓库行，覆盖上传低频，串行化代价可接受。
// 锁定同时校验仓库存在（软删仓库自动过滤），返回 ErrRecordNotFound 即仓库不存在
func (r *ArtifactRepository) LockRepositoryForWrite(tx *gorm.DB, repositoryID string) error {
	var repo model.ArtifactRepository
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id").
		Where("id = ?", repositoryID).
		First(&repo).Error
}
