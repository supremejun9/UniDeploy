package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
)

// ArtifactActor 制品操作主体（供 R01 应用成员归属隔离判定）
type ArtifactActor struct {
	UserID  string
	IsAdmin bool
}

// ArtifactService 制品库：仓库管理、上传/下载/删除
type ArtifactService struct {
	repos    *repository.ArtifactRepository
	apps     *repository.ApplicationRepository
	members  *ApplicationMemberService
	storage  artifact.Storage
	maxBytes int64
}

func NewArtifactService(
	repos *repository.ArtifactRepository,
	apps *repository.ApplicationRepository,
	storage artifact.Storage,
) *ArtifactService {
	return &ArtifactService{repos: repos, apps: apps, storage: storage, maxBytes: MaxUploadBytes()}
}

// SetMemberGate 注入应用成员归属校验（R01）：绑定了应用的制品仅对应用成员或管理员可见/可操作。
func (s *ArtifactService) SetMemberGate(members *ApplicationMemberService) {
	s.members = members
}

func (s *ArtifactService) requireAppVisible(ctx context.Context, applicationID string, actor ArtifactActor) error {
	if s.members == nil || actor.IsAdmin || strings.TrimSpace(applicationID) == "" {
		return nil
	}
	return s.members.RequireVisible(ctx, strings.TrimSpace(applicationID), actor.UserID, actor.IsAdmin)
}

func (s *ArtifactService) maxUploadBytes() int64 {
	if s.maxBytes <= 0 {
		return MaxUploadBytes()
	}
	return s.maxBytes
}

// ListRepositories 制品仓库列表
func (s *ArtifactService) ListRepositories(ctx context.Context) ([]model.ArtifactRepository, error) {
	return s.repos.List(ctx)
}

type CreateArtifactRepoInput struct {
	Name        string
	Description string
	StoragePath string // 本地存储相对目录；留空按仓库名
}

// storagePathPattern 制品仓库存储目录白名单：单段名（无斜杠），仅字母/数字/._-。
// StoragePath 与存储根目录 path.Join 拼接，含 ../、绝对路径或多级路径时
// Clean 后可逃逸存储根目录（任意文件读写）
var storagePathPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// CreateRepository 创建制品仓库（本地目录 = 存储根目录/storagePath）
func (s *ArtifactService) CreateRepository(ctx context.Context, in CreateArtifactRepoInput, operator string) (*model.ArtifactRepository, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errx.Validation("仓库名称不能为空")
	}
	if exists, err := s.repos.ExistsByName(ctx, name, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("制品仓库名称已存在: " + name)
	}
	storagePath := strings.TrimSpace(in.StoragePath)
	if storagePath == "" {
		storagePath = name
	}
	// 存储目录路径穿越防护：拒绝 ../、绝对路径与多级路径（最终值校验，
	// 覆盖「留空取仓库名」的默认路径）
	if !storagePathPattern.MatchString(storagePath) {
		return nil, errx.Validation("存储目录不合法：仅允许字母、数字与 . _ -（单段目录名，不含斜杠）")
	}
	repo := &model.ArtifactRepository{
		Name:        name,
		Description: strings.TrimSpace(in.Description),
		StoragePath: storagePath,
		CreatedBy:   operator,
	}
	if err := s.repos.Create(ctx, repo); err != nil {
		return nil, err
	}
	return repo, nil
}

// DeleteRepository 删除仓库及其全部制品（含物理文件）
func (s *ArtifactService) DeleteRepository(ctx context.Context, id string) error {
	return s.DeleteRepositoryForActor(ctx, id, ArtifactActor{IsAdmin: true})
}

// DeleteRepositoryForActor 删除仓库（R01 归属校验：非管理员不可删除包含他方应用制品的仓库）
func (s *ArtifactService) DeleteRepositoryForActor(ctx context.Context, id string, actor ArtifactActor) error {
	if s.members != nil && !actor.IsAdmin {
		if _, err := s.repos.FindByID(ctx, id); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errx.NotFound("制品仓库不存在")
			}
			return err
		}
		hasInaccessible, err := s.repos.HasInaccessibleAppArtifact(ctx, id, actor.UserID)
		if err != nil {
			return err
		}
		if hasInaccessible {
			return errx.Forbidden("仓库内包含无权访问应用的制品，不能删除整个仓库")
		}
	}
	// 仓库与子制品同事务软删（生产就绪第 13 项）：软删后列表/下载均因软删过滤不可见，
	// 子制品行同时成为墓碑，物理清理失败可被墓碑 GC 补偿
	storageKeys, err := s.repos.DeleteWithArtifacts(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("制品仓库不存在")
		}
		return err
	}
	// 物理清理尽力而为，失败残留对象由墓碑 GC 兜底
	for _, key := range storageKeys {
		if err := s.deletePhysical(ctx, key); err != nil {
			logger.WithCtx(ctx).Warn("制品仓库物理清理失败（对象残留，等待墓碑 GC 重试）",
				zap.String("storage_key", key), zap.Error(err))
		}
	}
	return nil
}

func (s *ArtifactService) deletePhysical(ctx context.Context, key string) error {
	if s.storage == nil {
		return nil
	}
	return s.storage.Delete(ctx, key)
}

// ListArtifacts 制品分页列表（支持文件名/版本模糊过滤与 application_id 关联过滤；
// 默认 20 条/页，上限 100）
func (s *ArtifactService) ListArtifacts(ctx context.Context, repositoryID string, search string, applicationID string, page int, pageSize int) (*repository.ArtifactPage, error) {
	return s.ListArtifactsForActor(ctx, repositoryID, search, applicationID, page, pageSize, ArtifactActor{IsAdmin: true})
}

// ListArtifactsForActor 制品分页列表（R01 应用成员隔离）
func (s *ArtifactService) ListArtifactsForActor(ctx context.Context, repositoryID string, search string, applicationID string, page int, pageSize int, actor ArtifactActor) (*repository.ArtifactPage, error) {
	if _, err := s.repos.FindByID(ctx, repositoryID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("制品仓库不存在")
		}
		return nil, err
	}
	appID := strings.TrimSpace(applicationID)
	if appID != "" {
		if err := s.requireAppVisible(ctx, appID, actor); err != nil {
			return nil, err
		}
	}
	isAdmin := actor.IsAdmin || s.members == nil
	return s.repos.ListArtifactsForUser(ctx, repositoryID, strings.TrimSpace(search), appID, actor.UserID, isAdmin, page, pageSize)
}

type UploadArtifactInput struct {
	FileName      string
	Version       string
	ContentType   string
	ApplicationID string
	Reader        io.Reader
	// Overwrite 同名制品（同仓库 + 同文件名 + 同版本）覆盖上传：
	// 默认 false，同名返回 409——静默覆盖等于开放制品投毒面
	Overwrite bool
}

// MaxUploadBytes 制品上传大小上限（字节）：ARTIFACT_MAX_SIZE_MB 覆盖，默认 512MB。
// 防止上传无限制打满磁盘
func MaxUploadBytes() int64 {
	if v := os.Getenv("ARTIFACT_MAX_SIZE_MB"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return int64(n) << 20
		}
	}
	return 512 << 20
}

// artifactVersionPattern 版本号白名单：字母/数字开头，仅允许 . _ + @ - 与字母数字，
// 拒绝路径符号与控制字符（防跨仓库路径覆盖/供应链投毒面）
var artifactVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+@-]{0,127}$`)

// Upload 上传制品：写入存储后落库元数据；可关联应用
func (s *ArtifactService) Upload(ctx context.Context, repositoryID string, in UploadArtifactInput, operator string) (*model.Artifact, error) {
	return s.UploadForActor(ctx, repositoryID, in, operator, ArtifactActor{IsAdmin: true})
}

// UploadForActor 上传制品（R01 归属校验：禁止挂载到无权访问的应用或覆盖他方应用的同名制品）
func (s *ArtifactService) UploadForActor(ctx context.Context, repositoryID string, in UploadArtifactInput, operator string, actor ArtifactActor) (*model.Artifact, error) {
	repo, err := s.repos.FindByID(ctx, repositoryID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("制品仓库不存在")
		}
		return nil, err
	}
	in.FileName = strings.TrimSpace(in.FileName)
	if in.FileName == "" || strings.Contains(in.FileName, "/") || strings.Contains(in.FileName, "\\") {
		return nil, errx.Validation("文件名不合法")
	}
	in.Version = strings.TrimSpace(in.Version)
	if in.Version != "" && !artifactVersionPattern.MatchString(in.Version) {
		return nil, errx.Validation("版本号不合法：仅允许字母或数字开头，可包含 . _ + @ -，长度 ≤ 128")
	}
	if in.Reader == nil {
		return nil, errx.Validation("缺少制品文件")
	}

	var applicationID *string
	if appID := strings.TrimSpace(in.ApplicationID); appID != "" {
		if err := s.requireAppVisible(ctx, appID, actor); err != nil {
			return nil, err
		}
		app, err := s.apps.FindByID(ctx, appID)
		if err != nil {
			if errors.Is(err, model.ErrApplicationNotFound) {
				return nil, errx.Validation("关联的应用不存在")
			}
			return nil, err
		}
		applicationID = &app.ID
	}

	// 同名制品防静默覆盖：默认 409，显式 overwrite=true 时进入仓库行锁事务整体重做
	exists, err := s.repos.ExistsArtifact(ctx, repo.ID, in.FileName, in.Version)
	if err != nil {
		return nil, err
	}
	if exists && !in.Overwrite {
		return nil, errx.Conflict("同名制品已存在（同文件名与版本），如需覆盖请携带 overwrite=true")
	}
	if exists && in.Overwrite && s.members != nil && !actor.IsAdmin {
		existing, err := s.repos.FindArtifactsByName(ctx, repo.ID, in.FileName, in.Version)
		if err != nil {
			return nil, err
		}
		for _, old := range existing {
			if old.ApplicationID != nil && *old.ApplicationID != "" {
				if err := s.requireAppVisible(ctx, *old.ApplicationID, actor); err != nil {
					return nil, err
				}
			}
		}
	}

	// StorageKey 每次上传独立（追加 UUID 片段）：并发上传同名同版本时各写各的物理文件，
	// 败者回滚时删除自己的文件不会误伤胜者，胜者内容也不会被后写覆盖（SHA256 始终可信）
	storageKey := path.Join(repo.StoragePath, fmt.Sprintf("%s-%s-%s", in.Version, in.FileName, model.NewUUID()[:8]))

	// Save 恰好一次且在事务外：Reader 不保证可重复读（multipart 等），
	// 事务内重试重 Save 会消费已耗尽的 Reader 落空内容，size/SHA256 失真。
	// 元数据（size/sha）在此定版，后续事务/重试只复用不再触碰 Reader
	size, sha256Hex, err := s.storage.Save(ctx, storageKey, io.LimitReader(in.Reader, s.maxUploadBytes()+1))
	if err != nil {
		_ = s.deletePhysical(ctx, storageKey)
		return nil, errx.InternalDetail("制品写入存储失败", err)
	}
	if size > s.maxUploadBytes() {
		_ = s.deletePhysical(ctx, storageKey)
		return nil, errx.New(41301, fmt.Sprintf("制品超过大小上限（%d MB）", s.maxUploadBytes()>>20), 413)
	}
	if exists && in.Overwrite {
		return s.uploadOverwriteSaved(ctx, repo.ID, in, storageKey, size, sha256Hex, applicationID, operator)
	}

	// 非覆盖首传：查重只是快速路径，落库前在事务内以共享锁复核仓库活跃，
	// 与并发删除仓库互斥（删除先软删子制品再删仓库，锁后查不到仓库即 404，
	// 不会留下已删仓库下的可见制品）；同名并发窗口由部分唯一索引兜底
	artifact := &model.Artifact{
		RepositoryID:  repo.ID,
		ApplicationID: applicationID,
		FileName:      in.FileName,
		Version:       strings.TrimSpace(in.Version),
		Size:          size,
		SHA256:        sha256Hex,
		ContentType:   in.ContentType,
		StorageKey:    storageKey,
		UploadedBy:    operator,
	}
	if err := s.repos.CreateArtifactLocked(ctx, artifact); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			_ = s.deletePhysical(ctx, storageKey)
			return nil, errx.NotFound("制品仓库不存在")
		}
		if repository.IsDuplicateArtifact(err) {
			// 快速路径竞态：查重时同名记录尚未提交，落库时唯一索引兜底冲突。
			// 覆盖请求语义是「无论如何覆盖」，转入行锁路径整体重做
			//（行锁内重查会看到先提交方记录并按覆盖语义替换）；
			// 非覆盖请求维持 409
			if in.Overwrite {
				return s.uploadOverwriteSaved(ctx, repo.ID, in, storageKey, size, sha256Hex, applicationID, operator)
			}
			_ = s.deletePhysical(ctx, storageKey)
			return nil, errx.Conflict("同名制品已存在（同文件名与版本），如需覆盖请携带 overwrite=true")
		}
		_ = s.deletePhysical(ctx, storageKey)
		return nil, err
	}
	return artifact, nil
}

// uploadOverwriteSaved 覆盖上传（F-21 行锁路径）：物理对象已由调用方恰好写入一次
// （storageKey/size/sha256Hex 定版），本函数只在仓库行写锁内串行完成
// 「重查同名制品 → 软删旧记录 → 落库」。修复前该序列在事务内 Save 且每次重试
// 重消费非 seek Reader：第二次 Save 读到空内容，落库 size=0/SHA256 失真；
// 两个并发覆盖上传交错时后到者的重查/清理还会命中先到者刚提交的新记录——
// 误删他方制品文件。行锁使后到者在锁内见到最新已提交状态，串行化为
// 「覆盖前者的结果」，语义收敛为最后写入者胜。
// 每轮循环重建 artifact 行（防失败事务的脏字段污染下次重试），
// 仅提交成功事务发现的旧对象在提交后清理（清理失败仅告警，孤儿文件由仓库删除兜底）；
// 最终失败回滚只清理本次已写入的物理文件
func (s *ArtifactService) uploadOverwriteSaved(
	ctx context.Context,
	repositoryID string,
	in UploadArtifactInput,
	storageKey string,
	size int64,
	sha256Hex string,
	applicationID *string,
	operator string,
) (*model.Artifact, error) {
	// 行锁只覆盖走覆盖路径的并发；非覆盖首传仍是无锁插入，锁内「查无→插入」
	// 与其撞唯一索引的窗口通过有限次整体重试收敛（重试时锁内重查必见对方记录，
	// 按覆盖语义替换）。上限仅防极端活锁，实践中 1-2 轮内收敛
	const maxLockRetries = 3
	var committedOldKeys []string
	var artifact *model.Artifact
	var err error
	for attempt := 0; attempt < maxLockRetries; attempt++ {
		var attemptOldKeys []string
		err = s.repos.Transaction(ctx, func(tx *gorm.DB) error {
			// 行锁同时校验仓库存在（软删过滤），ErrRecordNotFound → 404
			if err := s.repos.LockRepositoryForWrite(tx, repositoryID); err != nil {
				return err
			}
			oldArtifacts, err := s.repos.FindArtifactsByNameTx(tx, repositoryID, in.FileName, in.Version)
			if err != nil {
				return err
			}
			for _, old := range oldArtifacts {
				// 旧记录的 StorageKey 每次上传独立，软删后不会被动覆盖，
				// 提交后须显式清理旧物理文件，否则成为存储孤儿
				attemptOldKeys = append(attemptOldKeys, old.StorageKey)
			}
			if _, err := s.repos.DeleteArtifactsByNameTx(tx, repositoryID, in.FileName, in.Version); err != nil {
				return err
			}
			row := &model.Artifact{
				RepositoryID:  repositoryID,
				ApplicationID: applicationID,
				FileName:      in.FileName,
				Version:       strings.TrimSpace(in.Version),
				Size:          size,
				SHA256:        sha256Hex,
				ContentType:   in.ContentType,
				StorageKey:    storageKey,
				UploadedBy:    operator,
			}
			if err := s.repos.CreateArtifactTx(tx, row); err != nil {
				return err
			}
			artifact = row
			return nil
		})
		if err == nil {
			committedOldKeys = attemptOldKeys
			break
		}
		if !repository.IsDuplicateArtifact(err) {
			break
		}
	}
	if err != nil {
		_ = s.deletePhysical(ctx, storageKey)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("制品仓库不存在")
		}
		return nil, err
	}
	for _, key := range committedOldKeys {
		if err := s.deletePhysical(ctx, key); err != nil {
			// 提交后清理失败不回滚事务（记录已软删，用户操作已成立）；
			// 孤儿文件告警留给仓库删除路径兜底
			logger.WithCtx(ctx).Warn("清理旧制品文件失败（孤儿文件，待仓库删除兜底）",
				zap.String("storage_key", key), zap.Error(err))
		}
	}
	return artifact, nil
}

// Download 打开制品流（元数据 + 内容）
func (s *ArtifactService) Download(ctx context.Context, id string) (*model.Artifact, io.ReadSeekCloser, error) {
	return s.DownloadForActor(ctx, id, ArtifactActor{IsAdmin: true})
}

// DownloadForActor 打开制品流（R01 应用成员隔离：非成员访问绑定应用的制品统一返回 404）
func (s *ArtifactService) DownloadForActor(ctx context.Context, id string, actor ArtifactActor) (*model.Artifact, io.ReadSeekCloser, error) {
	artifact, err := s.repos.FindArtifactByID(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, errx.NotFound("制品不存在")
		}
		return nil, nil, err
	}
	if artifact.ApplicationID != nil && *artifact.ApplicationID != "" {
		if err := s.requireAppVisible(ctx, *artifact.ApplicationID, actor); err != nil {
			return nil, nil, err
		}
	}
	reader, err := s.storage.Open(ctx, artifact.StorageKey)
	if err != nil {
		return nil, nil, errx.NotFound("制品文件不存在或已被清理")
	}
	return artifact, reader, nil
}

// Delete 删除制品（4.6：先软删记录后物理清理）——记录删除是用户意图与在途互斥的
// 载体，必须先达成；物理删除尽力而为，失败降级告警，残留对象由墓碑 GC 兜底
func (s *ArtifactService) Delete(ctx context.Context, id string) error {
	return s.DeleteForActor(ctx, id, ArtifactActor{IsAdmin: true})
}

// DeleteForActor 删除制品（R01 应用成员隔离：非成员访问绑定应用的制品统一返回 404）
func (s *ArtifactService) DeleteForActor(ctx context.Context, id string, actor ArtifactActor) error {
	artifact, err := s.repos.FindArtifactByID(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("制品不存在")
		}
		return err
	}
	if artifact.ApplicationID != nil && *artifact.ApplicationID != "" {
		if err := s.requireAppVisible(ctx, *artifact.ApplicationID, actor); err != nil {
			return err
		}
	}
	if err := s.repos.DeleteArtifact(ctx, id); err != nil {
		return err
	}
	if err := s.deletePhysical(ctx, artifact.StorageKey); err != nil {
		logger.WithCtx(ctx).Warn("制品物理删除失败（对象残留，等待墓碑 GC 重试）",
			zap.String("storage_key", artifact.StorageKey), zap.Error(err))
	}
	return nil
}
