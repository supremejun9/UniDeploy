package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// notSyncedDeploymentConfigMessage 展示层部署配置未就绪的统一文案(快照缺失且同步失败)
const notSyncedDeploymentConfigMessage = "部署配置尚未同步(读取 GitOps 仓库失败,稍后自动重试)"

// deploymentConfigSnapshotTTL 快照新鲜度阈值(4.2 stale-while-revalidate):
// 超过该时长未刷新的快照仍然返回(展示字段),由请求路径与后台任务异步补齐。
// 平台内 values 变更(SaveValues)即时刷新快照,该阈值只约束 GitLab 平台外
// 直改的漂移上限;展示字段延迟上限 = TTL,换取消除列表对仓库可达性的依赖
const deploymentConfigSnapshotTTL = 24 * time.Hour

// 部署配置快照同步:展示层(列表/详情)只读库内快照,永不阻塞等 GitLab(4.2
// stale-while-revalidate)——快照缺失/过期时即时返回并触发 single-flight 异步
// 补齐;leader 后台周期任务只拉缺失/过期应用(此前全量无差别拉取,且请求路径
// 同步拉 Git 把不可达仓库的应用列表拖满 10s 超时)。
// 编辑入口(GetValues/SaveValues)仍实时读 GitLab 并依赖 last_commit_id 乐观锁,
// 快照仅用于展示回退,不作为提交基线。

// snapshotNeedsRefresh 快照缺失/过期判定(请求路径与后台任务共用)
func snapshotNeedsRefresh(app *model.Application) bool {
	return app.DeploymentConfigSnapshot == nil || app.DeploymentConfigSyncedAt == nil ||
		time.Since(*app.DeploymentConfigSyncedAt) > deploymentConfigSnapshotTTL
}

// scheduleSnapshotRefresh 异步补齐快照(single-flight 去重):脱离请求生命周期
// 在后台执行,并发重复触发只保留一个在跑;失败仅记日志,下次读取/后台周期重试
func (s *ApplicationService) scheduleSnapshotRefresh(appID string) {
	s.snapshotRefreshMu.Lock()
	if s.snapshotRefreshRunning == nil {
		s.snapshotRefreshRunning = make(map[string]struct{})
	}
	if _, busy := s.snapshotRefreshRunning[appID]; busy {
		s.snapshotRefreshMu.Unlock()
		return
	}
	s.snapshotRefreshRunning[appID] = struct{}{}
	s.snapshotRefreshMu.Unlock()
	go func() {
		defer func() {
			s.snapshotRefreshMu.Lock()
			delete(s.snapshotRefreshRunning, appID)
			s.snapshotRefreshMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		app, err := s.apps.FindByID(ctx, appID)
		if err != nil {
			return
		}
		if _, err := s.syncDeploymentConfigSnapshot(ctx, app); err != nil {
			logger.L.Warn("部署配置快照异步补齐失败", zap.String("application", app.Name), zap.Error(err))
		}
	}()
}

// syncDeploymentConfigSnapshot 遍历应用全部 GitOps 绑定目录：
//   - 从首个绑定目录更新展示用部署配置快照；
//   - 对每个绑定目录检测外部直改 GitLab 变更（trigger_source="external_git"）并更新 last_synced_commit_sha 游标。
func (s *ApplicationService) syncDeploymentConfigSnapshot(ctx context.Context, app *model.Application) (*model.ApplicationDeploymentConfig, error) {
	if s.gitopsBindings == nil {
		return nil, errNoGitOpsBinding
	}
	rows, err := s.gitopsBindings.ListByApp(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errNoGitOpsBinding
	}
	var primaryCfg *model.ApplicationDeploymentConfig
	var firstErr error
	for i := range rows {
		row := rows[i]
		t, terr := s.resolveEnvAppTarget(ctx, app.ID, row.EnvironmentID)
		if terr != nil {
			if i == 0 {
				firstErr = terr
			}
			continue
		}
		snap, rerr := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
		if rerr != nil {
			if i == 0 {
				firstErr = rerr
			}
			continue
		}
		sum, ierr := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(app.Name), t.binding.TargetContainer)
		if ierr != nil {
			if i == 0 {
				firstErr = ierr
			}
			continue
		}
		if i == 0 {
			cfg := deploymentConfigFromSummary(sum)
			if uerr := s.apps.UpdateDeploymentConfigSnapshot(ctx, app.ID, cfg); uerr != nil {
				return nil, uerr
			}
			primaryCfg = cfg
		}
		s.detectAndRecordExternalGitChange(ctx, t, snap, sum)
	}
	if primaryCfg == nil && firstErr != nil {
		return nil, firstErr
	}
	return primaryCfg, nil
}

// latestDirCommitSHA 从目录文件快照提取用于游标对比的最新 Commit SHA。
func latestDirCommitSHA(ctx context.Context, t *envAppTarget, snap *envAppSnapshot) string {
	if snap == nil {
		return ""
	}
	unique := make(map[string]struct{}, len(snap.versions))
	for _, sha := range snap.versions {
		if sha = strings.TrimSpace(sha); sha != "" {
			unique[sha] = struct{}{}
		}
	}
	if len(unique) == 1 {
		for sha := range unique {
			return sha
		}
	}
	if len(unique) > 1 {
		if b, err := t.client.GetBranch(ctx, t.project, t.branch); err == nil && b != nil {
			if head := strings.TrimSpace(b.Commit.ID); head != "" {
				if _, ok := unique[head]; ok {
					return head
				}
			}
		}
		prev := strings.TrimSpace(t.binding.LastSyncedCommitSHA)
		for _, preferred := range []string{"kustomization.yaml", "deployment.yaml"} {
			if sha := strings.TrimSpace(snap.versions[preferred]); sha != "" && sha != prev {
				return sha
			}
		}
		for sha := range unique {
			if sha != prev {
				return sha
			}
		}
	}
	return strings.TrimSpace(snap.token)
}

type gitLabCommitMeta struct {
	AuthorName string `json:"author_name"`
	Title      string `json:"title"`
}

var externalGitCommitHTTPClient = netguard.NewClient(5 * time.Second)

// fetchGitLabCommitMeta 最佳努力读取 GitLab Commit 作者与标题；失败时静默降级为默认外部作者。
func (s *ApplicationService) fetchGitLabCommitMeta(ctx context.Context, repoURL, project, sha string) (author, title string) {
	if s.gitlabs == nil || strings.TrimSpace(sha) == "" {
		return "external-git", "外部 GitLab 直接修改配置"
	}
	repos, err := s.gitlabs.List(ctx, "")
	if err != nil {
		return "external-git", "外部 GitLab 直接修改配置"
	}
	var token, baseURL string
	target := canonicalRepoURL(repoURL)
	for _, r := range repos {
		if canonicalRepoURL(r.URL) == target {
			token = r.Token
			if u, uerr := url.Parse(strings.TrimSpace(r.URL)); uerr == nil && u.Scheme != "" && u.Host != "" {
				baseURL = u.Scheme + "://" + u.Host
			}
			break
		}
	}
	if baseURL == "" {
		return "external-git", "外部 GitLab 直接修改配置"
	}
	endpoint := baseURL + "/api/v4/projects/" + gitlab.ProjectIDPath(project) + "/repository/commits/" + url.PathEscape(sha)
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "external-git", "外部 GitLab 直接修改配置"
	}
	if token != "" {
		req.Header.Set("PRIVATE-TOKEN", token)
	}
	resp, err := externalGitCommitHTTPClient.Do(req)
	if err != nil {
		return "external-git", "外部 GitLab 直接修改配置"
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "external-git", "外部 GitLab 直接修改配置"
	}
	var meta gitLabCommitMeta
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		return "external-git", "外部 GitLab 直接修改配置"
	}
	author = strings.TrimSpace(meta.AuthorName)
	if author == "" {
		author = "external-git"
	}
	title = strings.TrimSpace(meta.Title)
	if title == "" {
		title = "外部 GitLab 直接修改配置"
	}
	return author, title
}

// detectAndRecordExternalGitChange 对比目录最新 Commit SHA 与 binding.LastSyncedCommitSHA：
// 若游标非空且发生变化，且 deployment_records 无 (app_id, env_id, git_commit_sha)，
// 自动补写一条 trigger_source="external_git" 变更溯源记录并推进游标。
func (s *ApplicationService) detectAndRecordExternalGitChange(ctx context.Context, t *envAppTarget, snap *envAppSnapshot, sum *kustomize.ManifestSummary) {
	if t == nil || t.binding == nil || t.binding.ID == "" || s.gitopsBindings == nil {
		return
	}
	latestSHA := latestDirCommitSHA(ctx, t, snap)
	if latestSHA == "" {
		return
	}
	prevSHA := strings.TrimSpace(t.binding.LastSyncedCommitSHA)
	if prevSHA == "" {
		if err := s.gitopsBindings.UpdateLastSyncedCommitSHA(ctx, t.binding.ID, latestSHA); err != nil {
			logger.WithCtx(ctx).Warn("初始化外部 Git 游标失败", zap.String("binding_id", t.binding.ID), zap.Error(err))
		}
		t.binding.LastSyncedCommitSHA = latestSHA
		return
	}
	if latestSHA == prevSHA {
		return
	}
	if s.deploys != nil {
		exists, err := s.deploys.ExistsByAppEnvCommitSHA(ctx, t.app.ID, t.env.ID, latestSHA)
		if err != nil {
			logger.WithCtx(ctx).Warn("查询外部 Git 变更去重失败", zap.String("application", t.app.Name), zap.Error(err))
			return
		}
		if !exists {
			author, title := s.fetchGitLabCommitMeta(ctx, t.repoURL, t.project, latestSHA)
			imageTag := ""
			if sum != nil && sum.Image != "" {
				img := sum.Image
				if at := strings.Index(img, "@"); at > 0 {
					img = img[:at]
				}
				if colon := strings.LastIndex(img, ":"); colon > strings.LastIndex(img, "/") {
					imageTag = img[colon+1:]
				}
			}
			argoName := strings.TrimSpace(t.binding.ArgoCDApplication)
			if argoName == "" {
				argoName = ArgoCDApplicationName(t.app.Name, t.env.Name)
			}
			now := time.Now()
			zero := 0
			rev := t.branch
			dirPath := t.dir
			rec := &model.DeploymentRecord{
				ApplicationID:         t.app.ID,
				EnvironmentID:         t.env.ID,
				ImageTag:              imageTag,
				GitCommitSHA:          latestSHA,
				TriggerSource:         model.DeploymentTriggerExternalGit,
				ChangeType:            model.DeploymentChangeTypeConfig,
				Status:                model.DeploymentStatusSuccess,
				Operator:              author,
				Description:           "[外部 Git 变更] " + title,
				Namespace:             t.binding.Namespace,
				ArgoCDApplicationName: argoName,
				TargetRevision:        &rev,
				Path:                  &dirPath,
				StartedAt:             &now,
				FinishedAt:            &now,
				AppliedAt:             &now,
				DurationSeconds:       &zero,
			}
			if cerr := s.deploys.Create(ctx, rec); cerr != nil {
				errText := strings.ToLower(cerr.Error())
				if !strings.Contains(errText, "duplicate key") && !strings.Contains(errText, "23505") && !strings.Contains(errText, "unique constraint") {
					logger.WithCtx(ctx).Warn("补写外部 Git 变更溯源记录失败",
						zap.String("application", t.app.Name),
						zap.String("environment", t.env.Name),
						zap.String("commit_sha", latestSHA),
						zap.Error(cerr))
					return
				}
			}
		}
	}
	if err := s.gitopsBindings.UpdateLastSyncedCommitSHA(ctx, t.binding.ID, latestSHA); err != nil {
		logger.WithCtx(ctx).Warn("更新外部 Git 游标失败", zap.String("binding_id", t.binding.ID), zap.Error(err))
		return
	}
	t.binding.LastSyncedCommitSHA = latestSHA
}

var errNoGitOpsBinding = errors.New("应用尚未接入任何 GitOps 环境")

// storeDeploymentConfigSnapshotCfg 以已知配置直接落快照(提交后调用,免二次 GitLab 往返)。
func (s *ApplicationService) storeDeploymentConfigSnapshotCfg(ctx context.Context, app *model.Application, cfg *model.ApplicationDeploymentConfig) {
	if cfg == nil {
		return
	}
	if err := s.apps.UpdateDeploymentConfigSnapshot(ctx, app.ID, cfg); err != nil {
		logger.L.Warn("部署配置快照写入失败", zap.String("application", app.Name), zap.Error(err))
	}
}

// SyncDeploymentConfigSnapshots 刷新缺失/过期应用的部署配置快照与外部 GitLab 变更游标(leader 后台任务入口):
// synced_at 过滤跳过新鲜快照(4.2),并发 4、单应用 30s 超时；单应用失败保留旧快照仅记日志,不阻断其余应用。
func (s *ApplicationService) SyncDeploymentConfigSnapshots(ctx context.Context) {
	apps, err := s.apps.ListAllApplications(ctx)
	if err != nil {
		logger.L.Warn("读取应用列表失败,跳过配置快照刷新", zap.Error(err))
		return
	}
	limit := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := range apps {
		if !snapshotNeedsRefresh(&apps[i]) {
			continue
		}
		wg.Add(1)
		go func(app *model.Application) {
			defer wg.Done()
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
			case <-ctx.Done():
				return
			}
			syncCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if _, err := s.syncDeploymentConfigSnapshot(syncCtx, app); err != nil && !errors.Is(err, errNoGitOpsBinding) {
				logger.L.Warn("部署配置快照刷新失败", zap.String("application", app.Name), zap.Error(err))
			}
		}(&apps[i])
	}
	wg.Wait()
}
