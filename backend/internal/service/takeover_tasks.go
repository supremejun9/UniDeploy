package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
)

func (s *TakeoverService) GetTask(ctx context.Context, taskID string) (*model.TakeoverTask, []model.TakeoverItem, error) {
	task, err := s.takeoverRepo.FindTaskByID(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	items, err := s.takeoverRepo.ListItemsByTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	task.SyncStatus = takeoverTaskSyncStatus(items)
	s.markSubsequentChanges(ctx, task.EnvID, items)
	return task, items, nil
}

// markSubsequentChanges 批量对比应用当前 GitOps 绑定最新提交与接管快照提交，
// 标记接管后已发生过发布或运行配置修改的条目，供同步确认弹窗给出风险提示。
func (s *TakeoverService) markSubsequentChanges(ctx context.Context, envID string, items []model.TakeoverItem) {
	if s.gitopsBindings == nil || envID == "" || len(items) == 0 {
		return
	}
	seen := make(map[string]struct{}, len(items))
	appIDs := make([]string, 0, len(items))
	for i := range items {
		it := &items[i]
		if it.Status != model.TakeoverStatusSuccess || it.GraduatedAt != nil || it.ApplicationID == "" || it.GitCommitSHA == "" {
			continue
		}
		if _, ok := seen[it.ApplicationID]; ok {
			continue
		}
		seen[it.ApplicationID] = struct{}{}
		appIDs = append(appIDs, it.ApplicationID)
	}
	if len(appIDs) == 0 {
		return
	}
	bindings, err := s.gitopsBindings.ListByAppIDs(ctx, appIDs)
	if err != nil {
		logger.L.Warn("查询接管条目后续变更状态失败（忽略，不影响任务展示）", zap.Error(err))
		return
	}
	applySubsequentChangeFlags(envID, items, bindings)
}

func applySubsequentChangeFlags(envID string, items []model.TakeoverItem, bindings []model.ApplicationGitOpsBinding) {
	latestSHA := make(map[string]string, len(bindings))
	for i := range bindings {
		b := &bindings[i]
		if b.EnvironmentID == envID && strings.TrimSpace(b.LastSyncedCommitSHA) != "" {
			latestSHA[b.ApplicationID] = strings.TrimSpace(b.LastSyncedCommitSHA)
		}
	}
	for i := range items {
		it := &items[i]
		if it.Status != model.TakeoverStatusSuccess || it.GraduatedAt != nil || it.ApplicationID == "" || it.GitCommitSHA == "" {
			continue
		}
		if cur, ok := latestSHA[it.ApplicationID]; ok && cur != strings.TrimSpace(it.GitCommitSHA) {
			it.HasSubsequentChanges = true
		}
	}
}

// ListTasks 任务列表。
// 读接口不再隐式写：stale syncing 明细恢复收敛到 leader 周期扫描
// RecoverStaleItemSync（多副本下非 leader 读也触发写的旧行为消除）
func (s *TakeoverService) ListTasks(ctx context.Context, limit, offset int) ([]model.TakeoverTask, int64, error) {
	tasks, total, err := s.takeoverRepo.ListTasks(ctx, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	ids := make([]string, len(tasks))
	for i := range tasks {
		ids[i] = tasks[i].ID
	}
	rows, err := s.takeoverRepo.ItemSyncSummaries(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	grouped := map[string][]model.TakeoverItem{}
	for _, row := range rows {
		grouped[row.TaskID] = append(grouped[row.TaskID], model.TakeoverItem{Status: row.Status, SyncStatus: row.SyncStatus, GraduatedAt: row.GraduatedAt})
	}
	for i := range tasks {
		tasks[i].SyncStatus = takeoverTaskSyncStatus(grouped[tasks[i].ID])
	}
	return tasks, total, nil
}

func takeoverTaskSyncStatus(items []model.TakeoverItem) string {
	var successes, waiting, syncing, synced int
	for _, item := range items {
		if item.Status != model.TakeoverStatusSuccess || item.GraduatedAt != nil {
			continue
		}
		successes++
		switch item.SyncStatus {
		case model.TakeoverSyncUnknown:
			return model.TakeoverSyncUnknown
		case model.TakeoverSyncPending, model.TakeoverSyncFailed:
			waiting++
		case model.TakeoverSyncRunning:
			syncing++
		case model.TakeoverSyncDone:
			synced++
		}
	}
	if syncing > 0 {
		return model.TakeoverSyncRunning
	}
	if waiting > 0 {
		return model.TakeoverSyncPending
	}
	if successes > 0 && successes == synced {
		return model.TakeoverSyncDone
	}
	return ""
}

// retryableItems 筛选可重试明细：failed 恒可重试；overwrite 冲突的 skipped 仅在显式开关下纳入
func retryableItems(items []model.TakeoverItem, includeOverwriteSkipped bool) []model.TakeoverItem {
	out := make([]model.TakeoverItem, 0)
	for _, it := range items {
		if it.ApplicationID != "" || it.GraduatedAt != nil || it.CleanupTarget != nil {
			continue
		}
		if it.Status == model.TakeoverStatusFailed {
			out = append(out, it)
			continue
		}
		if includeOverwriteSkipped && it.Status == model.TakeoverStatusSkipped &&
			strings.HasPrefix(it.Error, takeover.ErrFileConflict.Error()) {
			out = append(out, it)
		}
	}
	return out
}

// RetryTask 重试任务中可重试的项（failed 恒可重试；overwrite 冲突的 skipped 需显式开关）。
// 重置后后台重跑完整流水线；重试次数上限 MaxTakeoverRetry，Completed 以现有成功数为基数累计。
// 重试等同重新执行接管写入，生产/需审批环境与 Execute 同口径仅 admin/ops 可操作。
func (s *TakeoverService) RetryTask(ctx context.Context, taskID, operator, role string, includeOverwriteSkipped bool, extraRoles ...string) (*model.TakeoverTask, error) {
	task, err := s.takeoverRepo.FindTaskByID(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task.Status != model.TakeoverStatusSuccess && task.Status != model.TakeoverStatusFailed {
		return nil, errx.Conflict("任务尚未结束，无法重试")
	}
	if task.RetryCount >= model.MaxTakeoverRetry {
		return nil, errx.Conflict(fmt.Sprintf("已重试 %d 次，请核对环境后重新发起接管", model.MaxTakeoverRetry))
	}
	env, err := s.envRepo.FindByID(ctx, task.EnvID)
	if err != nil {
		return nil, err
	}
	if !takeoverRoleAllowed(env, role, extraRoles...) {
		return nil, errx.Forbidden("生产/需审批环境的存量接管仅 admin/ops 可执行；developer 可使用预览确认影响面")
	}
	items, err := s.takeoverRepo.ListItemsByTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	retryItems := retryableItems(items, includeOverwriteSkipped)
	if len(retryItems) == 0 {
		if includeOverwriteSkipped {
			return nil, errx.Validation("无可重试项，无需重试")
		}
		return nil, errx.Validation("任务无失败项，无需重试")
	}
	opts := task.Options
	opts.Overwrite = opts.Overwrite || includeOverwriteSkipped
	task.Status = model.TakeoverStatusRunning
	task.FinishedAt = nil
	task.RetryCount++
	if err := s.takeoverRepo.PrepareTaskRetry(ctx, task, retryItems); err != nil {
		return nil, err
	}
	for i := range retryItems {
		retryItems[i].Status = model.TakeoverStatusPending
		retryItems[i].Error = ""
		retryItems[i].FinishedAt = nil
	}
	// 计数基数：非重试项中已成功的数量，避免重试后 Completed 归零
	base := 0
	retryIDs := make(map[string]bool, len(retryItems))
	for _, it := range retryItems {
		retryIDs[it.ID] = true
	}
	for _, it := range items {
		if !retryIDs[it.ID] && (it.Status == model.TakeoverStatusSuccess || it.ApplicationID != "") {
			base++
		}
	}
	go s.runItems(runSpec{task: task, items: retryItems, operator: operator, baseCompleted: base, options: opts, discovered: nil})
	return task, nil
}

// runSpec 一次接管执行的运行参数(items 内含待执行明细;discovered 为预扫结果,nil 则进入时扫描一次)
type runSpec struct {
	task          *model.TakeoverTask
	items         []model.TakeoverItem
	operator      string
	baseCompleted int
	options       model.TakeoverTaskOptions
	discovered    []takeover.DiscoveredDeployment
}

// runItems 后台执行给定明细并维护任务计数与终态；completed 以 baseCompleted 为基数累计
func (s *TakeoverService) runItems(spec runSpec) {
	task, items, operator, options := spec.task, spec.items, spec.operator, spec.options
	// panic 兜底：运行中明细与任务置 failed，不留悬挂 running（重试入口 go s.runItems 同样覆盖）
	defer func() {
		if r := recover(); r != nil {
			logger.L.Error("接管执行 goroutine panic", zap.String("task_id", task.ID), zap.Any("panic", r), zap.Stack("stack"))
			persistCtx, persistCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer persistCancel()
			if err := s.takeoverRepo.FailTaskAndInFlightItems(persistCtx, task.ID, fmt.Sprintf("接管执行异常终止: %v", r)); err != nil {
				logger.L.Error("接管任务收尾更新失败", zap.String("task_id", task.ID), zap.Error(err))
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), takeoverRunTimeout)
	defer cancel()

	if spec.discovered == nil {
		var err error
		// 与 Scan 同口径：标注 + 自家产物放宽，避免执行阶段对 AlreadyManaged 判定不一致
		spec.discovered, err = s.scanAnnotated(ctx, task.EnvID)
		if err != nil {
			persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer persistCancel()
			now := time.Now()
			for i := range items {
				item := &items[i]
				item.Status = model.TakeoverStatusFailed
				item.Error = "扫描失败: " + err.Error()
				item.FinishedAt = &now
				if err := s.takeoverRepo.SaveExecutionItem(persistCtx, item, model.TakeoverStatusPending); err != nil {
					logger.L.Error("接管明细收尾更新失败", zap.String("item_id", item.ID), zap.Error(err))
				}
			}
			task.Status = model.TakeoverStatusFailed
			task.Failed = len(items)
			task.FinishedAt = &now
			if err := s.takeoverRepo.SaveTask(persistCtx, task); err != nil {
				logger.L.Error("接管任务收尾更新失败", zap.String("task_id", task.ID), zap.Error(err))
			}
			return
		}
	}

	completed, failed := spec.baseCompleted, 0
	for i := range items {
		item := &items[i]
		s.executeItem(ctx, item, task.EnvID, operator, options, spec.discovered)
		switch item.Status {
		case model.TakeoverStatusSuccess:
			completed++
		case model.TakeoverStatusFailed:
			failed++
		}
		task.Completed = completed
		task.Failed = failed
		_ = s.takeoverRepo.SaveTask(ctx, task)
	}
	if failed > 0 {
		task.Status = model.TakeoverStatusFailed
	} else {
		task.Status = model.TakeoverStatusSuccess
	}
	now := time.Now()
	task.FinishedAt = &now
	if err := s.takeoverRepo.SaveTask(ctx, task); err != nil {
		logger.L.Error("接管任务收尾更新失败", zap.String("task_id", task.ID), zap.Error(err))
	}
}

// Preview 预览反推结果：生成三个文件内容并渲染验证一致性，不写入任何系统。
// operator 为当前操作人（写入 meta.yaml 审计字段）
