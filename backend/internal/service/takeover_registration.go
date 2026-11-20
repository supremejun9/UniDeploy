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
	binding, err := takeoverBinding(live, item, task.EnvID, env.Name)
	if err != nil {
		return nil, err
	}
	return s.takeoverRepo.RegisterApplication(ctx, item.ID, *binding)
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

func takeoverBinding(live map[string]any, item *model.TakeoverItem, envID, envName string) (*model.TakeoverBinding, error) {
	meta, _ := live["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	spec, _ := live["spec"].(map[string]any)
	dest, _ := spec["destination"].(map[string]any)
	if meta["name"] != item.ArgoCDAppName || labels[takeover.LabelManagedBy] != takeover.LabelManagedByValue || labels[takeover.LabelTakeover] != "true" || labels[takeover.LabelSourceDeployment] != item.AppName || dest["namespace"] != item.Namespace || dest["server"] != "https://kubernetes.default.svc" {
		return nil, errx.Conflict("ArgoCD 应用与接管记录不匹配，未登记")
	}
	b := &model.TakeoverBinding{Status: model.TakeoverBindingStatusRegistered, EnvironmentID: envID, Namespace: item.Namespace, ArgoCDApplication: item.ArgoCDAppName}
	b.Project, _ = spec["project"].(string)
	// 兼容两种形态：单 source（统一后的标准形态）与双 source（存量 $values ref）
	sources, multi := spec["sources"].([]any)
	if !multi && spec["source"] != nil {
		sources = []any{spec["source"]}
	}
	var valuesRepo, valuesRevision string
	for _, raw := range sources {
		source, _ := raw.(map[string]any)
		if source["path"] == "templates/"+item.Template {
			b.ChartPath, _ = source["path"].(string)
			b.RepoURL, _ = source["repoURL"].(string)
			b.Revision, _ = source["targetRevision"].(string)
			helm, _ := source["helm"].(map[string]any)
			files, _ := helm["valueFiles"].([]any)
			want := "apps/" + envName + "/" + item.AppName + "/values.yaml"
			legacy := "apps/" + item.AppName + "/values.yaml"
			if len(files) == 1 {
				// 双 source 以 $values ref 引用；单 source 以 chart path（templates/<tpl>）
				// 相对路径 ../../ 引用。兼容存量无环境目录 apps/<name>/values.yaml
				file, _ := files[0].(string)
				switch file {
				case "../../" + want, "$values/" + want:
					b.ValuesPath = want
				case "../../" + legacy, "$values/" + legacy:
					b.ValuesPath = legacy
				}
			}
		}
		if source["ref"] == "values" {
			valuesRepo, _ = source["repoURL"].(string)
			valuesRevision, _ = source["targetRevision"].(string)
		}
	}
	// 双 source 存量要求 ref source 与 chart 同仓同版本；单 source 无 ref 不校验
	if b.Project == "" || b.RepoURL == "" || b.Revision == "" || b.ChartPath == "" || b.ValuesPath == "" ||
		(valuesRepo != "" && (valuesRepo != b.RepoURL || valuesRevision != b.Revision)) {
		return nil, errx.Conflict("ArgoCD 模板与 values 配置不完整或不匹配，未登记")
	}
	return b, nil
}

// ExitRegistration 单应用退出接管（registered 两段式删除第二段的资源清理）：
// 删绑定 ArgoCD Application 与模板仓 values 三件套（共享 chart 不删），
// 登记置 rolled_back、item 置 rolled_back 保留批次留痕。
// 任一外部清理失败即返回错误，调用方保持应用未删、用户处理后可重试
func (s *TakeoverService) ExitRegistration(ctx context.Context, app *model.Application) error {
	b := app.Takeover
	if b == nil || b.Status != model.TakeoverBindingStatusRegistered {
		return nil
	}
	mgr, writer, err := s.rollbackTargets(ctx, b.EnvironmentID)
	if err != nil {
		return errx.Conflict("读取接管资源所属环境/模板仓失败，应用未删除: " + err.Error())
	}
	envName, err := s.envNameByID(ctx, b.EnvironmentID)
	if err != nil {
		return errx.Conflict("解析接管绑定环境失败，应用未删除: " + err.Error())
	}
	if b.ArgoCDApplication != "" {
		if err := takeover.RollbackTakeoverApplication(ctx, mgr, b.ArgoCDApplication); err != nil {
			// ArgoCD 对不存在的应用可能返回隐藏存在性的 403 而非 404，
			// 用项目级存在性判定区分"已被外部清理"与"真正权限不足"
			project := b.Project
			if project == "" {
				project = envName
			}
			has, herr := mgr.Has(ctx, b.ArgoCDApplication, project)
			if herr != nil || has {
				return errx.Conflict("清理接管 ArgoCD Application 失败（" + b.ArgoCDApplication + "）: " + err.Error())
			}
		}
	}
	if _, err := writer.DeleteAppFiles(ctx, envName, app.Name); err != nil {
		return errx.Conflict("清理模板仓接管文件失败，应用未删除: " + err.Error())
	}
	if err := s.takeoverRepo.MarkRegistrationRolledBack(ctx, app.ID); err != nil {
		return errx.Conflict("接管资源已清理，但应用登记状态更新失败，请重试删除: " + err.Error())
	}
	if err := s.takeoverRepo.MarkItemsRolledBack(ctx, app.ID); err != nil {
		return errx.Conflict("接管资源已清理，但批次留痕更新失败: " + err.Error())
	}
	return nil
}
