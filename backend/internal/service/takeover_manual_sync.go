package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// SyncItem 手动触发接管应用的 ArgoCD 同步。
// role/extraRoles 与 Execute/RetryTask 同口径：生产或需审批环境仅 admin/ops 可触发
// （路由层仅要求 deployments:create，缺此门禁时普通 developer 可直接 Sync 生产接管项）
func (s *TakeoverService) SyncItem(ctx context.Context, id, role string, extraRoles ...string) (*model.TakeoverItem, error) {
	item, err := s.takeoverRepo.FindItemByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if item.GraduatedAt != nil || item.Status != model.TakeoverStatusSuccess || item.ApplicationID == "" || item.CleanupTarget != nil ||
		(item.SyncStatus != model.TakeoverSyncPending && item.SyncStatus != model.TakeoverSyncFailed) {
		return nil, errx.Conflict("仅已登记且未在清理的接管应用可以手动同步；结果未知时不得重发")
	}
	env, client, err := s.takeoverOperationEnvironment(ctx, item)
	if err != nil {
		return nil, err
	}
	if !takeoverRoleAllowed(env, role, extraRoles...) {
		return nil, errx.Forbidden("生产/需审批环境的接管同步仅 admin/ops 可执行")
	}
	if _, err := takeoverSyncPreflight(ctx, client, item, env); err != nil {
		return nil, err
	}
	binding := repository.TakeoverItemBinding(item)
	git, project, err := s.takeoverGitClient(ctx, binding.RepoURL)
	if err != nil {
		return nil, err
	}
	boundPath := strings.TrimSpace(binding.ValuesPath)
	if boundPath == "" {
		boundPath = strings.TrimSpace(binding.ChartPath)
	}
	paths, err := takeover.RequiredBoundAppFilePaths(env.Name, item.AppName, boundPath)
	if err != nil {
		return nil, errx.Conflict("接管 GitOps 目录路径与登记不一致，未同步")
	}
	for _, path := range paths {
		if _, err := git.GetFile(ctx, project, path, binding.Revision); err != nil {
			return nil, fmt.Errorf("确认 GitOps 清单 %s 失败: %w", path, err)
		}
	}
	requestID := model.NewUUID()
	if err := s.takeoverRepo.ClaimItemSync(ctx, item, binding, requestID); err != nil {
		return nil, err
	}
	item.SyncStatus, item.SyncError, item.SyncRequestID = model.TakeoverSyncRunning, "", requestID
	go s.runItemSync(context.WithoutCancel(ctx), *item)
	return item, nil
}

func takeoverSyncPreflight(ctx context.Context, client *argocd.Client, item *model.TakeoverItem, env *model.Environment) (map[string]any, error) {
	if env.RequireApproval {
		return nil, errx.Forbidden("该环境要求部署审批，不能直接执行同步；请通过部署流程发起变更并审批，由统一部署链路完成同步")
	}
	live, err := readBoundTakeoverApp(ctx, client, item, env)
	if err != nil {
		return nil, err
	}
	spec, _ := live["spec"].(map[string]any)
	policy, _ := spec["syncPolicy"].(map[string]any)
	if _, enabled := policy["automated"]; enabled || takeoverArgoOperationActive(live) {
		return nil, errx.Conflict("Application 已开启自动同步或另有操作进行中，未同步")
	}
	return live, nil
}

func (s *TakeoverService) runItemSync(ctx context.Context, item model.TakeoverItem) {
	// panic 兜底：同步状态置 failed，不留悬挂 running（回查 ArgoCD live 对象畸形字段可致 panic）
	defer func() {
		if r := recover(); r != nil {
			logger.L.Error("接管同步 goroutine panic", zap.String("item_id", item.ID), zap.Any("panic", r), zap.Stack("stack"))
			persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer persistCancel()
			if err := s.takeoverRepo.FinishItemSync(persistCtx, item.ID, item.SyncRequestID, model.TakeoverSyncRunning, model.TakeoverSyncFailed, fmt.Sprintf("同步过程异常终止: %v", r), nil); err != nil {
				logger.L.Error("保存接管同步状态失败", zap.String("item_id", item.ID), zap.Error(err))
			}
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	finish := func(status, message string, at *time.Time) {
		persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer persistCancel()
		if err := s.takeoverRepo.FinishItemSync(persistCtx, item.ID, item.SyncRequestID, model.TakeoverSyncRunning, status, message, at); err != nil {
			logger.L.Error("保存接管同步状态失败", zap.String("item_id", item.ID), zap.Error(err))
			return
		}
		if status == model.TakeoverSyncDone {
			s.notifyTakeoverChanged(item.ApplicationID, item.EnvironmentID)
		}
	}
	env, client, err := s.takeoverOperationEnvironment(ctx, &item)
	if err == nil {
		_, err = takeoverSyncPreflight(ctx, client, &item, env)
	}
	if err != nil {
		finish(model.TakeoverSyncFailed, "同步未发送："+err.Error(), nil)
		return
	}
	if err := s.takeoverRepo.MarkItemSyncDispatched(ctx, item.ID, item.SyncRequestID); err != nil {
		logger.L.Error("保存接管同步发送标记失败", zap.String("item_id", item.ID), zap.Error(err))
		return
	}
	// 手动同步前先触发硬刷新，确保 ArgoCD 读到最新接管提交的 values.yaml
	refreshCtx, refreshCancel := context.WithTimeout(ctx, 5*time.Second)
	if rerr := client.RefreshApplicationInProject(refreshCtx, item.ArgoCDAppName, item.ArgoProject); rerr != nil {
		logger.L.Warn("接管同步前触发 ArgoCD 刷新失败（继续同步）", zap.String("item_id", item.ID), zap.Error(rerr))
	}
	refreshCancel()
	sendErr := client.SyncApplicationTracked(ctx, item.ArgoCDAppName, item.ArgoProject, item.SyncRequestID)
	if sendErr != nil {
		logger.L.Warn("接管同步发送结果未确认", zap.String("item_id", item.ID), zap.Error(sendErr))
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	// sendErr != nil 时不因首次瞬时未见 operationState 立刻落入 unknown，
	// 最多做 3 次短间隔回查（覆盖 ArgoCD 已受理但状态写入延迟的窗口）
	sendErrProbeLimit := 3
	sendErrProbes := 0
	for {
		if live, err := readBoundTakeoverApp(ctx, client, &item, env); err == nil {
			if status, message, at := takeoverSyncResult(live, item.SyncRequestID); status != "" {
				finish(status, message, at)
				return
			}
			// 若已观测到本次 SyncRequestID 在运行，说明 ArgoCD 已受理，清除 sendErr 正常等待终态
			if argocd.ApplicationHasSyncRequest(live, item.SyncRequestID) {
				sendErr = nil
			}
		}
		if sendErr != nil {
			sendErrProbes++
			if sendErrProbes >= sendErrProbeLimit {
				break
			}
			select {
			case <-ctx.Done():
				finish(model.TakeoverSyncUnknown, "未确认本次 ArgoCD 同步结果，平台仅回查，不会重发", nil)
				return
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}
		select {
		case <-ctx.Done():
			finish(model.TakeoverSyncUnknown, "未确认本次 ArgoCD 同步结果，平台仅回查，不会重发", nil)
			return
		case <-ticker.C:
		}
	}
	finish(model.TakeoverSyncUnknown, "未确认 ArgoCD 是否受理本次同步，平台仅回查，不会重发", nil)
}

func takeoverSyncResult(app map[string]any, requestID string) (string, string, *time.Time) {
	if requestID == "" {
		return "", "", nil
	}
	status, _ := app["status"].(map[string]any)
	state, _ := status["operationState"].(map[string]any)
	operation, _ := state["operation"].(map[string]any)
	infos, _ := operation["info"].([]any)
	matches := 0
	for _, raw := range infos {
		info, _ := raw.(map[string]any)
		if info["name"] == argocd.SyncRequestInfo {
			if info["value"] != requestID {
				return "", "", nil
			}
			matches++
		}
	}
	if matches != 1 {
		return "", "", nil
	}
	sync, _ := status["sync"].(map[string]any)
	switch state["phase"] {
	case "Succeeded":
		if sync["status"] == "Synced" {
			now := time.Now()
			return model.TakeoverSyncDone, "", &now
		}
	case "Failed", "Error":
		return model.TakeoverSyncFailed, "本次 ArgoCD 同步失败，请查看 ArgoCD 操作详情", nil
	}
	return "", "", nil
}

func takeoverArgoOperationActive(app map[string]any) bool {
	meta, _ := app["metadata"].(map[string]any)
	status, _ := app["status"].(map[string]any)
	state, _ := status["operationState"].(map[string]any)
	return meta["deletionTimestamp"] != nil || app["operation"] != nil || state["phase"] == "Running" || state["phase"] == "Terminating"
}

func (s *TakeoverService) RecoverStaleItemSync(ctx context.Context) error {
	if err := s.takeoverRepo.RecoverStaleItemSync(ctx); err != nil {
		return err
	}
	items, err := s.takeoverRepo.UnresolvedItemSyncs(ctx)
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		claimed, err := s.takeoverRepo.ClaimSyncProbe(ctx, item)
		if err != nil {
			return err
		}
		if !claimed {
			continue
		}
		s.probeItemSync(ctx, &item)
	}
	return nil
}

func (s *TakeoverService) probeItemSync(ctx context.Context, item *model.TakeoverItem) {
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	env, client, err := s.takeoverOperationEnvironment(probeCtx, item)
	if err != nil {
		return
	}
	live, err := readBoundTakeoverApp(probeCtx, client, item, env)
	if err != nil {
		return
	}
	if status, message, at := takeoverSyncResult(live, item.SyncRequestID); status != "" {
		if err := s.takeoverRepo.FinishItemSync(ctx, item.ID, item.SyncRequestID, model.TakeoverSyncUnknown, status, message, at); err != nil {
			logger.L.Error("保存接管同步回查结果失败", zap.String("item_id", item.ID), zap.Error(err))
			return
		}
		if status == model.TakeoverSyncDone {
			s.notifyTakeoverChanged(item.ApplicationID, item.EnvironmentID)
		}
	}
}
