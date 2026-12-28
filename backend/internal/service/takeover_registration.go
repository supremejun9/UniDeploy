package service

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
)

// RegisterApplication performs only an ArgoCD GET and local database writes.
// It deliberately does not create a deployment record or infer a source-code repo.
func (s *TakeoverService) RegisterApplication(ctx context.Context, itemID string) (*model.Application, error) {
	item, err := s.takeoverRepo.FindItemByID(ctx, itemID)
	if err != nil {
		return nil, err
	}
	if item.Status != model.TakeoverStatusSuccess || item.ArgoCDAppName == "" || item.GraduatedAt != nil {
		return nil, errx.Conflict("仅成功接管且未归属的应用可以登记")
	}
	task, err := s.takeoverRepo.FindTaskByID(ctx, item.TaskID)
	if err != nil {
		return nil, err
	}
	env, err := s.envRepo.FindByID(ctx, task.EnvID)
	if err != nil {
		return nil, err
	}
	argoURL := takeoverArgoURL(env.ArgoCDURL)
	if !env.IsActive || argoURL == "" || (item.ArgoURL != "" && item.ArgoURL != argoURL) ||
		(item.EnvironmentID != "" && item.EnvironmentID != env.ID) {
		return nil, errx.Conflict("原接管环境不可用或已变化，未登记")
	}
	client := argocd.NewClient(argoURL, env.ArgoCDToken)
	var live map[string]any
	if item.ArgoProject != "" {
		live, err = client.GetApplicationInProject(ctx, item.ArgoCDAppName, item.ArgoProject)
	} else {
		live, err = client.GetApplication(ctx, item.ArgoCDAppName)
	}
	if err != nil {
		return nil, fmt.Errorf("验证现有 ArgoCD 应用失败: %w", err)
	}
	binding, uid, err := verifyTakeoverApp(live, item, env)
	if err != nil {
		return nil, err
	}
	meta, _ := live["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	if (item.ArgoUID == "" || item.ArgoURL == "") && labels[takeover.LabelTakeoverItem] != item.ID {
		return nil, errx.Conflict("缺少原 ArgoCD 实例和对象标识或原接管明细标记，未登记")
	}
	if item.RegistrationReviewRequired && (strings.TrimSpace(item.RepoURL) == "" || strings.TrimSpace(item.Revision) == "" || (strings.TrimSpace(item.KustomizePath) == "" && strings.TrimSpace(item.ChartPath) == "") || item.EnvironmentID != env.ID) {
		return nil, errx.Conflict("缺少可核对的原接管来源快照，未登记")
	}
	return s.takeoverRepo.ConfirmRegistration(ctx, item, task, env, *binding, uid)
}

// RegisterFailure 批量补登记的单项失败
type RegisterFailure struct {
	ItemID  string `json:"item_id"`
	AppName string `json:"app_name"`
	Reason  string `json:"reason"`
}

// RegisterTaskFailedRegistrations 对任务内 status=success 且 application_id 为空的明细逐个补登记,
// 单项失败不阻断其他项;待补登记状态经 item.ApplicationID 为空保持可见,失败原因随本次响应返回,可重入重试
func (s *TakeoverService) RegisterTaskFailedRegistrations(ctx context.Context, taskID string) (int, []RegisterFailure, error) {
	items, err := s.takeoverRepo.ListItemsByTask(ctx, taskID)
	if err != nil {
		return 0, nil, err
	}
	registered, failures := 0, make([]RegisterFailure, 0)
	for i := range items {
		it := items[i]
		if it.Status != model.TakeoverStatusSuccess || it.ApplicationID != "" {
			continue
		}
		if _, err := s.RegisterApplication(ctx, it.ID); err != nil {
			failures = append(failures, RegisterFailure{ItemID: it.ID, AppName: it.AppName, Reason: err.Error()})
			continue
		}
		registered++
	}
	return registered, failures, nil
}

func takeoverBinding(live map[string]any, item *model.TakeoverItem, env *model.Environment) (*model.TakeoverBinding, error) {
	envID, envName := "", ""
	destServer := model.DefaultArgoCDDestinationServer
	if env != nil {
		envID, envName, destServer = env.ID, env.Name, env.EffectiveArgoCDDestinationServer()
	}
	meta, _ := live["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	spec, _ := live["spec"].(map[string]any)
	dest, _ := spec["destination"].(map[string]any)
	sourceWorkload := item.WorkloadName
	if sourceWorkload == "" {
		sourceWorkload = item.AppName
	}
	if meta["deletionTimestamp"] != nil || meta["name"] != item.ArgoCDAppName || labels[takeover.LabelManagedBy] != takeover.LabelManagedByValue || labels[takeover.LabelTakeover] != "true" ||
		(labels[takeover.LabelSourceDeployment] != sourceWorkload && labels[takeover.LabelSourceDeployment] != item.AppName) ||
		dest["namespace"] != item.Namespace || (dest["server"] != destServer && dest["server"] != model.DefaultArgoCDDestinationServer) ||
		(labels[takeover.LabelTakeoverItem] != nil && labels[takeover.LabelTakeoverItem] != item.ID) {
		return nil, errx.Conflict("ArgoCD 应用与接管记录不匹配，未登记")
	}
	b := &model.TakeoverBinding{Status: model.TakeoverBindingStatusRegistered, EnvironmentID: envID, Namespace: item.Namespace, ArgoCDApplication: item.ArgoCDAppName}
	b.Project, _ = spec["project"].(string)
	invalid := errx.Conflict("ArgoCD Kustomize 目录配置不完整或不匹配")
	if sources, _ := spec["sources"].([]any); len(sources) != 0 {
		return nil, invalid
	}
	source, _ := spec["source"].(map[string]any)
	if source == nil || source["helm"] != nil || source["chart"] != nil || source["ref"] != nil {
		return nil, invalid
	}
	b.ChartPath, _ = source["path"].(string)
	b.RepoURL, _ = source["repoURL"].(string)
	b.Revision, _ = source["targetRevision"].(string)
	if b.Project == "" || b.RepoURL == "" || b.Revision == "" || b.ChartPath == "" {
		return nil, invalid
	}
	if !kustomize.IsManagedEnvAppDir(b.ChartPath, envName, item.AppName) {
		return nil, invalid
	}
	if item != nil && (strings.TrimSpace(item.ValuesPath) != "" || strings.TrimSpace(item.KustomizePath) != "") {
		b.ValuesPath = path.Join(b.ChartPath, "kustomization.yaml")
	}
	return b, nil
}

func takeoverArgoURL(url string) string { return strings.TrimRight(strings.TrimSpace(url), "/") }

func verifyTakeoverApp(live map[string]any, item *model.TakeoverItem, env *model.Environment) (*model.TakeoverBinding, string, error) {
	binding, err := takeoverBinding(live, item, env)
	if err != nil {
		return nil, "", err
	}
	meta, _ := live["metadata"].(map[string]any)
	uid, _ := meta["uid"].(string)
	if uid == "" || (item.ArgoUID != "" && item.ArgoUID != uid) || !repository.TakeoverBindingMatchesItem(*binding, item) {
		return nil, "", errx.Conflict("ArgoCD 应用标识或原接管绑定已变化")
	}
	return binding, uid, nil
}
