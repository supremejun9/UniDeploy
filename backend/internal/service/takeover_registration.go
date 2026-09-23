package service

import (
	"context"
	"fmt"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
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
	if item.Status != model.TakeoverStatusSuccess || item.ArgoCDAppName == "" {
		return nil, errx.Conflict("仅成功接管的应用可以登记")
	}
	task, err := s.takeoverRepo.FindTaskByID(ctx, item.TaskID)
	if err != nil {
		return nil, err
	}
	env, err := s.envRepo.FindByID(ctx, task.EnvID)
	if err != nil {
		return nil, err
	}
	live, err := argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken).GetApplication(ctx, item.ArgoCDAppName)
	if err != nil {
		return nil, fmt.Errorf("验证现有 ArgoCD 应用失败: %w", err)
	}
	binding, err := takeoverBinding(live, item, task.EnvID)
	if err != nil {
		return nil, err
	}
	return s.takeoverRepo.RegisterApplication(ctx, item.ID, *binding)
}

func takeoverBinding(live map[string]any, item *model.TakeoverItem, envID string) (*model.TakeoverBinding, error) {
	meta, _ := live["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	spec, _ := live["spec"].(map[string]any)
	dest, _ := spec["destination"].(map[string]any)
	if meta["name"] != item.ArgoCDAppName || labels[takeover.LabelManagedBy] != takeover.LabelManagedByValue || labels[takeover.LabelTakeover] != "true" || labels[takeover.LabelSourceDeployment] != item.AppName || dest["namespace"] != item.Namespace || dest["server"] != "https://kubernetes.default.svc" {
		return nil, errx.Conflict("ArgoCD 应用与接管记录不匹配，未登记")
	}
	b := &model.TakeoverBinding{Status: "registered", EnvironmentID: envID, Namespace: item.Namespace, ArgoCDApplication: item.ArgoCDAppName}
	b.Project, _ = spec["project"].(string)
	sources, _ := spec["sources"].([]any)
	var valuesRepo, valuesRevision string
	for _, raw := range sources {
		source, _ := raw.(map[string]any)
		if source["path"] == "templates/"+item.Template {
			b.ChartPath, _ = source["path"].(string)
			b.RepoURL, _ = source["repoURL"].(string)
			b.Revision, _ = source["targetRevision"].(string)
			helm, _ := source["helm"].(map[string]any)
			files, _ := helm["valueFiles"].([]any)
			if len(files) == 1 && files[0] == "$values/apps/"+item.AppName+"/values.yaml" {
				b.ValuesPath = "apps/" + item.AppName + "/values.yaml"
			}
		}
		if source["ref"] == "values" {
			valuesRepo, _ = source["repoURL"].(string)
			valuesRevision, _ = source["targetRevision"].(string)
		}
	}
	if b.Project == "" || b.RepoURL == "" || b.Revision == "" || b.ChartPath == "" || b.ValuesPath == "" || valuesRepo != b.RepoURL || valuesRevision != b.Revision {
		return nil, errx.Conflict("ArgoCD 模板与 values 配置不完整或不匹配，未登记")
	}
	return b, nil
}
