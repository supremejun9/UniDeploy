package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// SyncItem accepts one explicitly confirmed sync. The claim is atomic so two
// clicks, processes, or retries cannot start parallel ArgoCD operations.
func (s *TakeoverService) SyncItem(ctx context.Context, id string) (*model.TakeoverItem, error) {
	item, err := s.takeoverRepo.FindItemByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if item.Status != model.TakeoverStatusSuccess || item.ArgoCDAppName == "" || (item.SyncStatus != "pending" && item.SyncStatus != "failed") {
		return nil, errx.Conflict("仅已接管且未同步的应用可以手动同步")
	}
	task, err := s.takeoverRepo.FindTaskByID(ctx, item.TaskID)
	if err != nil {
		return nil, err
	}
	env, err := s.envRepo.FindByID(ctx, task.EnvID)
	if err != nil {
		return nil, err
	}
	if env.RequireApproval {
		return nil, errx.Forbidden("该环境要求部署审批，不能直接执行同步")
	}
	argo := argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken)
	live, err := argo.GetApplication(ctx, item.ArgoCDAppName)
	if err != nil {
		return nil, fmt.Errorf("读取 ArgoCD Application 失败: %w", err)
	}
	binding, err := takeoverBinding(live, item, task.EnvID, env.Name)
	if err != nil {
		return nil, err
	}
	if binding.Project != "zh" && binding.Project != env.Name {
		// zh 为存量接管应用的历史项目；平台与接管应用统一按环境名派生 project
		return nil, errx.Conflict("Application 项目与接管配置不一致，未同步")
	}
	spec, _ := live["spec"].(map[string]any)
	policy, _ := spec["syncPolicy"].(map[string]any)
	if _, enabled := policy["automated"]; enabled {
		return nil, errx.Conflict("Application 已开启自动同步，请先核对同步策略")
	}
	repo, err := s.gitlabRepoRepo.FindFirstByPurpose(ctx, model.GitLabRepoPurposeTemplate)
	if err != nil {
		return nil, err
	}
	if repo.URL != binding.RepoURL || repo.DefaultBranch != binding.Revision {
		return nil, errx.Conflict("当前模板仓库与 Application 来源不一致，未同步")
	}
	project, err := gitlab.ParseProjectID(repo.URL)
	if err != nil {
		return nil, err
	}
	git := gitlab.NewClient(repo.URL, repo.Token)
	// 按绑定实际 values 目录检查三件套（存量 apps/<app>/ 与新 apps/<env>/<app>/ 均兼容）
	dir := strings.TrimSuffix(binding.ValuesPath, "values.yaml")
	for _, name := range []string{"Chart.yaml", "values.yaml", "meta.yaml"} {
		path := dir + name
		if _, err := git.GetFile(ctx, project, path, binding.Revision); err != nil {
			return nil, fmt.Errorf("确认 GitOps 清单 %s 失败: %w", path, err)
		}
	}
	claimed, err := s.takeoverRepo.ClaimItemSync(ctx, id)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, errx.Conflict("同步已由其他请求启动，请刷新页面")
	}
	item.SyncStatus = "syncing"
	item.SyncError = ""
	go s.runItemSync(id, env.ArgoCDURL, env.ArgoCDToken, item.ArgoCDAppName)
	return item, nil
}

func (s *TakeoverService) runItemSync(id, url, token, appName string) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	client := argocd.NewClient(url, token)
	finish := func(status, message string, at *time.Time) {
		persistCtx, persistCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer persistCancel()
		if err := s.takeoverRepo.FinishItemSync(persistCtx, id, status, message, at); err != nil {
			logger.L.Error("保存接管同步状态失败", zap.String("item_id", id), zap.Error(err))
		}
	}
	before, err := client.GetApplication(ctx, appName)
	if err != nil {
		finish("failed", "同步前读取 ArgoCD 状态失败: "+err.Error(), nil)
		return
	}
	previousOperation := applicationOperationStart(before)
	if err := client.SyncApplication(ctx, appName); err != nil {
		finish("failed", "ArgoCD Sync 请求失败: "+err.Error(), nil)
		return
	}
	for {
		live, err := client.GetApplication(ctx, appName)
		if err != nil {
			finish("failed", "查询 ArgoCD 同步状态失败: "+err.Error(), nil)
			return
		}
		state, _ := live["status"].(map[string]any)
		operation, _ := state["operationState"].(map[string]any)
		phase, _ := operation["phase"].(string)
		sync, _ := state["sync"].(map[string]any)
		syncStatus, _ := sync["status"].(string)
		// ArgoCD retains the preceding operationState. A retry must not take
		// the preceding success/failure as the result of this click.
		currentOperation := applicationOperationStart(live)
		freshOperation := currentOperation != "" && currentOperation != previousOperation
		if freshOperation && phase == "Succeeded" && syncStatus == "Synced" {
			now := time.Now()
			finish("synced", "", &now)
			return
		}
		if freshOperation && (phase == "Failed" || phase == "Error") {
			finish("failed", "ArgoCD 同步失败，请在 ArgoCD 中查看操作详情", nil)
			return
		}
		if ctx.Err() != nil {
			finish("failed", "同步状态等待超时，请在 ArgoCD 中核对后重试", nil)
			return
		}
		select {
		case <-ctx.Done():
			finish("failed", "同步状态等待超时，请在 ArgoCD 中核对后重试", nil)
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func applicationOperationStart(app map[string]any) string {
	state, _ := app["status"].(map[string]any)
	operation, _ := state["operationState"].(map[string]any)
	startedAt, _ := operation["startedAt"].(string)
	return startedAt
}
