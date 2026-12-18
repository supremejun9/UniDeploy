package service

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/pkg/errx"
	"gopkg.in/yaml.v3"
	"gorm.io/gorm"
)

// initializeGitOps creates only the application's values; the shared Chart is never overwritten.
// A valid pre-existing values file can be reused after an ambiguous Git/DB result, without modifying it.
func (s *ApplicationService) initializeGitOps(ctx context.Context, app *model.Application, environmentID, namespace string) error {
	return s.initializeGitOpsTx(ctx, nil, app, environmentID, namespace)
}

func (s *ApplicationService) initializeGitOpsTx(ctx context.Context, tx *gorm.DB, app *model.Application, environmentID, namespace string) error {
	var env *model.Environment
	if environmentID != "" {
		found, err := s.envs.FindByID(ctx, environmentID)
		if err != nil {
			return err
		}
		env = found
	}
	created, err := s.initializeEnvGitOps(ctx, app, env, environmentID, namespace, app.CreatedBy)
	if err != nil {
		return err
	}
	app.GitOps = created
	// 在同一创建事务内登记主绑定行到 application_gitops_bindings：
	// 若后续 tx.Save(app) 或事务提交失败，绑定行随主记录一起回滚，不留孤儿绑定阻塞模板仓删除。
	if environmentID != "" && s.gitopsBindings != nil {
		row := &model.ApplicationGitOpsBinding{
			ApplicationID: app.ID, EnvironmentID: environmentID, Namespace: created.Namespace,
			RepoURL: created.RepoURL, Revision: created.Revision, ChartPath: created.ChartPath, ValuesPath: created.ValuesPath,
		}
		if tx != nil {
			if err := s.gitopsBindings.UpsertTx(ctx, tx, row); err != nil {
				return err
			}
		} else if err := s.gitopsBindings.Save(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

// initializeEnvGitOps 在部署配置仓初始化指定环境的 values.yaml（不改写 app.GitOps，
// 供新建应用与「接入环境」绑定新环境共用）。
func (s *ApplicationService) initializeEnvGitOps(ctx context.Context, app *model.Application, env *model.Environment, environmentID, namespace, operator string) (*model.GitOpsBinding, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	binding, err := s.defaultValuesBinding(ctx, app)
	if err != nil {
		return nil, err
	}
	if namespace != "" {
		binding.Namespace = namespace
	}
	binding.EnvironmentID = environmentID
	// 新建普通应用与新增环境接入的 values 落位 apps/<env>/<app>/，与接管三件套同目录规范，
	// 避免同名应用跨环境共用一个 values 文件互相覆盖；
	// 存量应用走已持久化的 GitOps.ValuesPath（旧路径），不在此改写
	if env != nil && strings.TrimSpace(env.Name) != "" {
		binding.ValuesPath = "apps/" + env.Name + "/" + app.Name + "/values.yaml"
	}
	copy := *app
	copy.Takeover = binding
	client, project, err := s.valuesClient(ctx, &copy)
	if err != nil {
		return nil, err
	}
	// 初始化写入纳入仓库锁：探测与 create 提交串行化，与部署 patch、接管写入互斥
	lockCtx, release, lockErr := lockGitOpsRepo(ctx, s.gitOpsLocker, binding.RepoURL)
	if lockErr != nil {
		return nil, lockErr
	}
	defer release()
	// A missing branch or shared Chart must fail before trying to create values.
	// 锁内操作限时（与 saveValuesTarget/CommitImageTag 同款）：Redis 锁走自动续租，
	// 续租丢失 lockCtx 立即取消；预算兜底防 GitLab 半挂起时无互斥提交
	opCtx, cancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancel()
	if _, err = client.GetBranch(opCtx, project, binding.Revision); err != nil {
		return nil, valuesGitError(err)
	}
	if _, err = client.GetFile(opCtx, project, binding.ChartPath+"/Chart.yaml", binding.Revision); err != nil {
		return nil, valuesGitError(err)
	}
	file, err := client.GetFile(opCtx, project, binding.ValuesPath, binding.Revision)
	if err == nil {
		if err := validateBootstrapFile(file, app.Name, binding.Namespace); err != nil {
			return nil, err
		}
	} else if errors.Is(err, gitlab.ErrNotFound) {
		defaults, err := client.GetFile(opCtx, project, binding.ChartPath+"/values.yaml", binding.Revision)
		if err != nil {
			return nil, valuesGitError(err)
		}
		content, err := defaults.DecodedContent()
		if err != nil {
			return nil, errx.Validation("基础模板 values 无法解码")
		}
		// 镜像仓库按目标环境的构建配置解析（回退应用级初始值），各环境可用不同仓库
		cfg, err := s.effectiveBuildConfig(ctx, app, environmentID)
		if err != nil {
			return nil, err
		}
		imageURL := cfg.RegistryURL
		if imageURL == "" && cfg.RegistryCredentialID != "" && s.creds != nil {
			cred, err := s.creds.FindByID(ctx, cfg.RegistryCredentialID)
			if err != nil {
				return nil, err
			}
			imageURL = cred.RegistryURL
		}
		content, err = bootstrapValues(content, app, cfg.RegistryType, imageURL, binding.Namespace)
		if err != nil {
			return nil, err
		}
		commitMsg := "feat: initialize " + app.Name + " deployment values"
		if op := strings.TrimSpace(operator); op != "" {
			commitMsg += " by " + op
		}
		_, err = client.CommitFiles(opCtx, project, binding.Revision, commitMsg, []gitlab.CommitAction{{Action: "create", FilePath: binding.ValuesPath, Content: content}})
		if err != nil {
			// The request may have succeeded before a transport timeout; never overwrite or delete a file to retry.
			existing, readErr := client.GetFile(opCtx, project, binding.ValuesPath, binding.Revision)
			if readErr != nil {
				return nil, valuesGitError(err)
			}
			if err := validateBootstrapFile(existing, app.Name, binding.Namespace); err != nil {
				return nil, err
			}
		}
	} else {
		return nil, valuesGitError(err)
	}
	return &model.GitOpsBinding{
		EnvironmentID: environmentID,
		Namespace:     binding.Namespace,
		RepoURL:       binding.RepoURL,
		Revision:      binding.Revision,
		ChartPath:     binding.ChartPath,
		ValuesPath:    binding.ValuesPath,
	}, nil
}

func validateBootstrapFile(file *gitlab.File, name, namespace string) error {
	content, err := file.DecodedContent()
	if err != nil {
		return errx.Validation("已有部署模板无法解码，未覆盖")
	}
	if _, err := readDeploymentConfig(content, name, namespace); err != nil {
		return errx.Conflict("已有 values 文件与此应用或所选名称空间不兼容，请核对模板；未覆盖原文件")
	}
	return nil
}

func bootstrapValues(defaults string, app *model.Application, registryType, imageURL, namespace string) (string, error) {
	var values map[string]any
	if err := yaml.Unmarshal([]byte(defaults), &values); err != nil || values == nil {
		return "", errx.Validation("基础模板 values YAML 无效")
	}
	values["app"] = map[string]any{"name": app.Name, "namespace": namespace}
	imageRepo := app.Name
	if imageURL != "" {
		raw := imageURL
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", errx.Validation("镜像仓库地址无效")
		}
		prefix := strings.Trim(parsed.Path, "/")
		if registryType == "dockerhub" {
			imageRepo = registry.JoinRepo(prefix, app.Name)
		} else {
			imageRepo = parsed.Host + "/" + registry.JoinRepo(prefix, app.Name)
		}
	}
	values["image"] = map[string]any{"repository": imageRepo, "tag": "latest", "pullPolicy": "IfNotPresent"}
	replicas := app.DefaultReplicas
	if replicas < 0 {
		replicas = 1
	}
	values["replicas"] = replicas
	container := map[string]any{"name": app.Name}
	limits := map[string]any{}
	if cpu := strings.TrimSpace(app.CPULimit); cpu != "" {
		limits["cpu"] = cpu
	}
	if mem := strings.TrimSpace(app.MemoryLimit); mem != "" {
		limits["memory"] = mem
	}
	if len(limits) > 0 {
		container["resources"] = map[string]any{"limits": limits}
	}
	values["containers"] = []any{container}
	content, err := yaml.Marshal(values)
	if err != nil {
		return "", err
	}
	if _, err := readDeploymentConfig(string(content), app.Name, namespace); err != nil {
		return "", err
	}
	return "# UniDeploy 自动初始化；部署时使用所选镜像 Tag。\n" + string(content), nil
}
