package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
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

// syncDeploymentConfigSnapshot 从首个（按环境排序）GitOps 绑定目录读取 Kustomize 清单渲染摘要并持久化快照,
// 返回解析出的配置供调用方直接装配。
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
	t, err := s.resolveEnvAppTarget(ctx, app.ID, rows[0].EnvironmentID)
	if err != nil {
		return nil, err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, err
	}
	sum, err := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(app.Name), t.binding.TargetContainer)
	if err != nil {
		return nil, err
	}
	cfg := deploymentConfigFromSummary(sum)
	if err := s.apps.UpdateDeploymentConfigSnapshot(ctx, app.ID, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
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

// SyncDeploymentConfigSnapshots 刷新缺失/过期应用的部署配置快照(leader 后台
// 任务入口):synced_at 过滤跳过新鲜快照(4.2),并发 4、单应用 30s 超时;
// 单应用失败保留旧快照仅记日志,不阻断其余应用。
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
			if _, err := s.syncDeploymentConfigSnapshot(syncCtx, app); err != nil {
				logger.L.Warn("部署配置快照刷新失败", zap.String("application", app.Name), zap.Error(err))
			}
		}(&apps[i])
	}
	wg.Wait()
}
