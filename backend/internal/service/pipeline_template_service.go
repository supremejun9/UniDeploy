package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

type PipelineTemplateService struct {
	templates   *repository.PipelineTemplateRepository
	pipelines   *repository.PipelineRepository
	pipelineSvc *PipelineService
	apps        *repository.ApplicationRepository
	envs        *repository.EnvironmentRepository
	deployHosts *repository.DeployHostRepository
}

func NewPipelineTemplateService(
	templates *repository.PipelineTemplateRepository,
	pipelines *repository.PipelineRepository,
	pipelineSvc *PipelineService,
	apps *repository.ApplicationRepository,
	envs *repository.EnvironmentRepository,
	deployHosts *repository.DeployHostRepository,
) *PipelineTemplateService {
	return &PipelineTemplateService{
		templates:   templates,
		pipelines:   pipelines,
		pipelineSvc: pipelineSvc,
		apps:        apps,
		envs:        envs,
		deployHosts: deployHosts,
	}
}

type SavePipelineTemplateInput struct {
	Name          string
	Scene         string
	TargetEnvType string
	Description   string
	Nodes         []model.PipelineTemplateNode
	IsActive      *bool
}

type UpdatePipelineTemplateInput struct {
	Name          *string
	Scene         *string
	TargetEnvType *string
	Description   *string
	Nodes         *[]model.PipelineTemplateNode
	IsActive      *bool
}

type SaveAsTemplateInput struct {
	Name          string
	Scene         string
	TargetEnvType string
	Description   string
}

func intPtr(v int) *int { return &v }

// builtinPipelineTemplates 内置 4 套开箱即用 DAG 模板（覆盖 Host 与 K8s 标准及生产卡点场景）
func builtinPipelineTemplates() []model.PipelineTemplate {
	return []model.PipelineTemplate{
		{
			Name:          "主机标准发布（Docker）",
			Scene:         model.PipelineTemplateSceneSimpleHost,
			TargetEnvType: model.PipelineTemplateTargetHost,
			Description:   "源码克隆 → BuildKit 镜像构建 → SSH 直连主机发布（自动登录私有镜像仓库并滚动替换容器）",
			IsBuiltin:     true,
			IsActive:      true,
			Nodes: []model.PipelineTemplateNode{
				{
					NodeName:  "clone-1",
					NodeType:  model.NodeTypeGitClone,
					Config:    model.JSONMap{"git_ref": "", "depth": "1"},
					DependsOn: []string{},
					PositionX: intPtr(60),
					PositionY: intPtr(140),
				},
				{
					NodeName:  "buildkit-1",
					NodeType:  model.NodeTypeBuildKit,
					Config:    model.JSONMap{"source": "upstream", "image_tag": ""},
					DependsOn: []string{"clone-1"},
					PositionX: intPtr(320),
					PositionY: intPtr(140),
				},
				{
					NodeName: "ssh-deploy-1",
					NodeType: model.NodeTypeSSHDeploy,
					Config: model.JSONMap{
						"transport":      "direct",
						"deploy_mode":    "docker_run",
						"image":          "${IMAGE_REF}",
						"container_name": "${APP_NAME}",
						"ports":          "8080:80",
						"restart_policy": "unless-stopped",
					},
					DependsOn: []string{"buildkit-1"},
					PositionX: intPtr(580),
					PositionY: intPtr(140),
				},
			},
		},
		{
			Name:          "主机生产发布（含审批与通知）",
			Scene:         model.PipelineTemplateSceneProdApproval,
			TargetEnvType: model.PipelineTemplateTargetHost,
			Description:   "源码克隆 → BuildKit 构建 → 人工审批卡点 → SSH 主机发布 → 企微/钉钉/飞书群通知",
			IsBuiltin:     true,
			IsActive:      true,
			Nodes: []model.PipelineTemplateNode{
				{
					NodeName:  "clone-1",
					NodeType:  model.NodeTypeGitClone,
					Config:    model.JSONMap{"git_ref": "", "depth": "1"},
					DependsOn: []string{},
					PositionX: intPtr(40),
					PositionY: intPtr(140),
				},
				{
					NodeName:  "buildkit-1",
					NodeType:  model.NodeTypeBuildKit,
					Config:    model.JSONMap{"source": "upstream", "image_tag": ""},
					DependsOn: []string{"clone-1"},
					PositionX: intPtr(280),
					PositionY: intPtr(140),
				},
				{
					NodeName:  "approval-1",
					NodeType:  model.NodeTypeApproval,
					Config:    model.JSONMap{"approvers": "", "timeout_hours": "48"},
					DependsOn: []string{"buildkit-1"},
					PositionX: intPtr(520),
					PositionY: intPtr(140),
				},
				{
					NodeName: "ssh-deploy-1",
					NodeType: model.NodeTypeSSHDeploy,
					Config: model.JSONMap{
						"transport":      "direct",
						"deploy_mode":    "docker_run",
						"image":          "${IMAGE_REF}",
						"container_name": "${APP_NAME}",
						"ports":          "8080:80",
						"restart_policy": "unless-stopped",
					},
					DependsOn: []string{"approval-1"},
					PositionX: intPtr(760),
					PositionY: intPtr(140),
				},
				{
					NodeName: "notify-1",
					NodeType: model.NodeTypeNotify,
					Config: model.JSONMap{
						"format":      "wecom",
						"webhook_url": "",
						"message":     "应用 ${APP_NAME} 已成功发布到主机环境 ${ENV_NAME}，镜像：${IMAGE_REF}",
					},
					DependsOn: []string{"ssh-deploy-1"},
					PositionX: intPtr(1000),
					PositionY: intPtr(140),
				},
			},
		},
		{
			Name:          "K8s 标准发布（ArgoCD）",
			Scene:         model.PipelineTemplateSceneStandardK8s,
			TargetEnvType: model.PipelineTemplateTargetGitOps,
			Description:   "源码克隆 → BuildKit 镜像构建 → ArgoCD GitOps 自动同步部署",
			IsBuiltin:     true,
			IsActive:      true,
			Nodes: []model.PipelineTemplateNode{
				{
					NodeName:  "clone-1",
					NodeType:  model.NodeTypeGitClone,
					Config:    model.JSONMap{"git_ref": "", "depth": "1"},
					DependsOn: []string{},
					PositionX: intPtr(60),
					PositionY: intPtr(140),
				},
				{
					NodeName:  "buildkit-1",
					NodeType:  model.NodeTypeBuildKit,
					Config:    model.JSONMap{"source": "upstream", "image_tag": ""},
					DependsOn: []string{"clone-1"},
					PositionX: intPtr(320),
					PositionY: intPtr(140),
				},
				{
					NodeName: "argocd-deploy-1",
					NodeType: model.NodeTypeArgoCDDeploy,
					Config: model.JSONMap{
						"app_name": "${APP_NAME}",
						"env_name": "${ENV_NAME}",
					},
					DependsOn: []string{"buildkit-1"},
					PositionX: intPtr(580),
					PositionY: intPtr(140),
				},
			},
		},
		{
			Name:          "K8s 生产发布（含单测、审批与通知）",
			Scene:         model.PipelineTemplateSceneProdApproval,
			TargetEnvType: model.PipelineTemplateTargetGitOps,
			Description:   "源码克隆 → 单元测试 → BuildKit 构建 → 人工审批 → ArgoCD 部署 → 群消息通知",
			IsBuiltin:     true,
			IsActive:      true,
			Nodes: []model.PipelineTemplateNode{
				{
					NodeName:  "clone-1",
					NodeType:  model.NodeTypeGitClone,
					Config:    model.JSONMap{"git_ref": "", "depth": "1"},
					DependsOn: []string{},
					PositionX: intPtr(40),
					PositionY: intPtr(140),
				},
				{
					NodeName: "test-1",
					NodeType: model.NodeTypeShell,
					Config: model.JSONMap{
						"image":  "golang:1.25",
						"script": "echo '请替换为项目单元测试命令，例如 go test ./... 或 npm test'\n",
						"preset": "unit-test",
					},
					DependsOn: []string{"clone-1"},
					PositionX: intPtr(270),
					PositionY: intPtr(140),
				},
				{
					NodeName:  "buildkit-1",
					NodeType:  model.NodeTypeBuildKit,
					Config:    model.JSONMap{"source": "upstream", "image_tag": ""},
					DependsOn: []string{"test-1"},
					PositionX: intPtr(500),
					PositionY: intPtr(140),
				},
				{
					NodeName:  "approval-1",
					NodeType:  model.NodeTypeApproval,
					Config:    model.JSONMap{"approvers": "", "timeout_hours": "48"},
					DependsOn: []string{"buildkit-1"},
					PositionX: intPtr(730),
					PositionY: intPtr(140),
				},
				{
					NodeName: "argocd-deploy-1",
					NodeType: model.NodeTypeArgoCDDeploy,
					Config: model.JSONMap{
						"app_name": "${APP_NAME}",
						"env_name": "${ENV_NAME}",
					},
					DependsOn: []string{"approval-1"},
					PositionX: intPtr(960),
					PositionY: intPtr(140),
				},
				{
					NodeName: "notify-1",
					NodeType: model.NodeTypeNotify,
					Config: model.JSONMap{
						"format":      "wecom",
						"webhook_url": "",
						"message":     "应用 ${APP_NAME} 已成功发布到生产环境 ${ENV_NAME}，镜像：${IMAGE_REF}",
					},
					DependsOn: []string{"argocd-deploy-1"},
					PositionX: intPtr(1190),
					PositionY: intPtr(140),
				},
			},
		},
		{
			Name:          "K8s Java 标准发布 + 安全扫描",
			Scene:         model.PipelineTemplateSceneStandardK8s,
			TargetEnvType: model.PipelineTemplateTargetGitOps,
			Description:   "Java 全栈 DevSecOps 流水线：源码克隆 → Java 编译与无侵入 CodeQL 采集 → 并行执行「BuildKit 镜像构建 → ArgoCD 部署」与「墨菲安全 SCA + CodeQL 深度审计 → SonarQube 代码质量分析（自动导入 SARIF）」",
			IsBuiltin:     true,
			IsActive:      true,
			Nodes: []model.PipelineTemplateNode{
				{
					NodeName:  "clone-1",
					NodeType:  model.NodeTypeGitClone,
					Config:    model.JSONMap{"git_ref": "", "depth": "1"},
					DependsOn: []string{},
					PositionX: intPtr(40),
					PositionY: intPtr(180),
				},
				{
					NodeName: "java-compile-1",
					NodeType: model.NodeTypeJavaCompile,
					Config: model.JSONMap{
						"compile_cmd":          "mvn clean package -Dmaven.test.skip=true -B",
						"auto_enable_branches": "release/*,hotfix/*,master,main",
						"collect_codeql_db":    true,
						"policy":               "advisory",
					},
					DependsOn: []string{"clone-1"},
					PositionX: intPtr(280),
					PositionY: intPtr(180),
				},
				{
					NodeName:  "buildkit-1",
					NodeType:  model.NodeTypeBuildKit,
					Config:    model.JSONMap{"source": "upstream", "image_tag": ""},
					DependsOn: []string{"java-compile-1"},
					PositionX: intPtr(540),
					PositionY: intPtr(70),
				},
				{
					NodeName: "argocd-deploy-1",
					NodeType: model.NodeTypeArgoCDDeploy,
					Config: model.JSONMap{
						"app_name": "${APP_NAME}",
						"env_name": "${ENV_NAME}",
					},
					DependsOn: []string{"buildkit-1"},
					PositionX: intPtr(800),
					PositionY: intPtr(70),
				},
				{
					NodeName: "murphysec-1",
					NodeType: model.NodeTypeMurphySecScan,
					Config: model.JSONMap{
						"policy":          "advisory",
						"default_enabled": true,
					},
					DependsOn: []string{"java-compile-1"},
					PositionX: intPtr(540),
					PositionY: intPtr(220),
				},
				{
					NodeName: "codeql-1",
					NodeType: model.NodeTypeCodeQLScan,
					Config: model.JSONMap{
						"policy":               "advisory",
						"auto_enable_branches": "release/*,hotfix/*,master,main",
						"enable_monkeycode":    true,
					},
					DependsOn: []string{"java-compile-1"},
					PositionX: intPtr(540),
					PositionY: intPtr(350),
				},
				{
					NodeName: "sonarqube-1",
					NodeType: model.NodeTypeSonarQubeScan,
					Config: model.JSONMap{
						"project_type":      "java",
						"policy":            "advisory",
						"default_enabled":   true,
						"wait_quality_gate": false,
					},
					DependsOn: []string{"murphysec-1", "codeql-1"},
					PositionX: intPtr(820),
					PositionY: intPtr(285),
				},
			},
		},
		{
			Name:          "K8s 前端标准发布 + 安全扫描",
			Scene:         model.PipelineTemplateSceneStandardK8s,
			TargetEnvType: model.PipelineTemplateTargetGitOps,
			Description:   "前端 DevSecOps 流水线：源码克隆 → 并行执行「BuildKit 镜像构建 → ArgoCD 部署」与「墨菲安全 npm/pnpm 依赖漏洞扫描 + SonarQube 前端代码质量分析」",
			IsBuiltin:     true,
			IsActive:      true,
			Nodes: []model.PipelineTemplateNode{
				{
					NodeName:  "clone-1",
					NodeType:  model.NodeTypeGitClone,
					Config:    model.JSONMap{"git_ref": "", "depth": "1"},
					DependsOn: []string{},
					PositionX: intPtr(50),
					PositionY: intPtr(180),
				},
				{
					NodeName:  "buildkit-1",
					NodeType:  model.NodeTypeBuildKit,
					Config:    model.JSONMap{"source": "upstream", "image_tag": ""},
					DependsOn: []string{"clone-1"},
					PositionX: intPtr(330),
					PositionY: intPtr(80),
				},
				{
					NodeName: "argocd-deploy-1",
					NodeType: model.NodeTypeArgoCDDeploy,
					Config: model.JSONMap{
						"app_name": "${APP_NAME}",
						"env_name": "${ENV_NAME}",
					},
					DependsOn: []string{"buildkit-1"},
					PositionX: intPtr(610),
					PositionY: intPtr(80),
				},
				{
					NodeName: "murphysec-1",
					NodeType: model.NodeTypeMurphySecScan,
					Config: model.JSONMap{
						"policy":          "advisory",
						"default_enabled": true,
					},
					DependsOn: []string{"clone-1"},
					PositionX: intPtr(330),
					PositionY: intPtr(230),
				},
				{
					NodeName: "sonarqube-1",
					NodeType: model.NodeTypeSonarQubeScan,
					Config: model.JSONMap{
						"project_type":      "frontend",
						"policy":            "advisory",
						"default_enabled":   true,
						"wait_quality_gate": false,
					},
					DependsOn: []string{"clone-1"},
					PositionX: intPtr(330),
					PositionY: intPtr(360),
				},
			},
		},
	}
}

// SeedBuiltin 启动期幂等初始化内置 DAG 模板（按名称查找，已存在则跳过）
func (s *PipelineTemplateService) SeedBuiltin(ctx context.Context) error {
	for _, seed := range builtinPipelineTemplates() {
		_, err := s.templates.FindByNameIncludeDeleted(ctx, seed.Name)
		if err == nil {
			continue
		}
		if !errors.Is(err, model.ErrPipelineTemplateNotFound) {
			return err
		}
		t := seed
		t.CreatedBy = "system"
		if err := s.templates.Create(ctx, &t); err != nil {
			return err
		}
	}
	return nil
}

func (s *PipelineTemplateService) List(ctx context.Context) ([]model.PipelineTemplate, error) {
	return s.templates.List(ctx)
}

// ListOptions 返回已启用的模板列表；按目标环境类型 envType（host|gitops）将匹配模板排在前面推荐
func (s *PipelineTemplateService) ListOptions(ctx context.Context, envType string) ([]model.PipelineTemplate, error) {
	list, err := s.templates.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	et := strings.TrimSpace(envType)
	if et == "" {
		return list, nil
	}
	score := func(t model.PipelineTemplate) int {
		if t.TargetEnvType == et {
			return 0
		}
		if t.TargetEnvType == model.PipelineTemplateTargetAny {
			return 1
		}
		return 2
	}
	sort.SliceStable(list, func(i, j int) bool {
		si, sj := score(list[i]), score(list[j])
		if si != sj {
			return si < sj
		}
		return false
	})
	return list, nil
}

func (s *PipelineTemplateService) Create(ctx context.Context, in SavePipelineTemplateInput, createdBy string) (*model.PipelineTemplate, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errx.Validation("模板名称不能为空")
	}
	if len(name) > 128 {
		return nil, errx.Validation("模板名称不能超过 128 个字符")
	}
	scene := strings.TrimSpace(in.Scene)
	if scene == "" {
		scene = model.PipelineTemplateSceneCustom
	}
	if !model.IsValidPipelineTemplateScene(scene) {
		return nil, errx.Validation("模板场景非法（仅支持 simple_host / standard_k8s / prod_approval / custom）")
	}
	targetEnvType := strings.TrimSpace(in.TargetEnvType)
	if targetEnvType == "" {
		targetEnvType = model.PipelineTemplateTargetAny
	}
	if !model.IsValidPipelineTemplateTargetEnvType(targetEnvType) {
		return nil, errx.Validation("适用环境类型非法（仅支持 any / host / gitops）")
	}
	nodes, err := validateTemplateNodes(in.Nodes)
	if err != nil {
		return nil, err
	}
	exists, err := s.templates.ExistsByName(ctx, name, "")
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errx.Conflict("流水线模板名称已存在: " + name)
	}
	active := true
	if in.IsActive != nil {
		active = *in.IsActive
	}
	tmpl := &model.PipelineTemplate{
		Name:          name,
		Scene:         scene,
		TargetEnvType: targetEnvType,
		Description:   strings.TrimSpace(in.Description),
		Nodes:         nodes,
		Version:       1,
		IsBuiltin:     false,
		IsActive:      active,
		CreatedBy:     createdBy,
	}
	if err := s.templates.Create(ctx, tmpl); err != nil {
		return nil, err
	}
	return tmpl, nil
}

func (s *PipelineTemplateService) Update(ctx context.Context, id string, in UpdatePipelineTemplateInput) (*model.PipelineTemplate, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("流水线模板不存在")
	}
	tmpl, err := s.templates.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrPipelineTemplateNotFound) {
			return nil, errx.NotFound("流水线模板不存在")
		}
		return nil, err
	}
	// 内置模板仅允许启停，禁止直接修改节点/名称（引导使用克隆功能）
	if tmpl.IsBuiltin {
		if in.Name != nil || in.Scene != nil || in.TargetEnvType != nil || in.Description != nil || in.Nodes != nil {
			return nil, errx.Forbidden("内置模板为只读，如需修改请点击「复制为自定义模板」")
		}
		if in.IsActive != nil {
			tmpl.IsActive = *in.IsActive
		}
		if err := s.templates.Update(ctx, tmpl); err != nil {
			return nil, err
		}
		return tmpl, nil
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, errx.Validation("模板名称不能为空")
		}
		if len(name) > 128 {
			return nil, errx.Validation("模板名称不能超过 128 个字符")
		}
		if name != tmpl.Name {
			exists, eerr := s.templates.ExistsByName(ctx, name, id)
			if eerr != nil {
				return nil, eerr
			}
			if exists {
				return nil, errx.Conflict("流水线模板名称已存在: " + name)
			}
		}
		tmpl.Name = name
	}
	if in.Scene != nil {
		sc := strings.TrimSpace(*in.Scene)
		if !model.IsValidPipelineTemplateScene(sc) {
			return nil, errx.Validation("模板场景非法")
		}
		tmpl.Scene = sc
	}
	if in.TargetEnvType != nil {
		et := strings.TrimSpace(*in.TargetEnvType)
		if !model.IsValidPipelineTemplateTargetEnvType(et) {
			return nil, errx.Validation("适用环境类型非法")
		}
		tmpl.TargetEnvType = et
	}
	if in.Description != nil {
		tmpl.Description = strings.TrimSpace(*in.Description)
	}
	if in.IsActive != nil {
		tmpl.IsActive = *in.IsActive
	}
	if in.Nodes != nil {
		validated, verr := validateTemplateNodes(*in.Nodes)
		if verr != nil {
			return nil, verr
		}
		tmpl.Nodes = validated
		tmpl.Version++
	}
	if err := s.templates.Update(ctx, tmpl); err != nil {
		return nil, err
	}
	return tmpl, nil
}

func (s *PipelineTemplateService) Delete(ctx context.Context, id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return errx.NotFound("流水线模板不存在")
	}
	tmpl, err := s.templates.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrPipelineTemplateNotFound) {
			return errx.NotFound("流水线模板不存在")
		}
		return err
	}
	if tmpl.IsBuiltin {
		return errx.Forbidden("内置模板不可删除，可通过停用隐藏")
	}
	return s.templates.Delete(ctx, id)
}

func (s *PipelineTemplateService) Clone(ctx context.Context, id string, customName string, createdBy string) (*model.PipelineTemplate, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("流水线模板不存在")
	}
	src, err := s.templates.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrPipelineTemplateNotFound) {
			return nil, errx.NotFound("流水线模板不存在")
		}
		return nil, err
	}
	name := strings.TrimSpace(customName)
	if name == "" {
		base := src.Name + "（副本）"
		name = base
		for i := 2; i <= 20; i++ {
			exists, eerr := s.templates.ExistsByName(ctx, name, "")
			if eerr != nil {
				return nil, eerr
			}
			if !exists {
				break
			}
			name = fmt.Sprintf("%s（副本 %d）", src.Name, i)
		}
	}
	active := true
	return s.Create(ctx, SavePipelineTemplateInput{
		Name:          name,
		Scene:         src.Scene,
		TargetEnvType: src.TargetEnvType,
		Description:   src.Description,
		Nodes:         cloneTemplateNodes(src.Nodes),
		IsActive:      &active,
	}, createdBy)
}

// ApplyTemplate 将模板快照复制到指定流水线：
// 1. 结合当前流水线的 Application 与 Environment 自动回填 ${APP_NAME} / ${ENV_NAME} 与单主机预选；
// 2. 复用 SavePipelineNodes 完成白名单、成环校验与旧节点软归档事务；
// 3. 记录 source_template_id / source_template_version 溯源信息。
func (s *PipelineTemplateService) ApplyTemplate(ctx context.Context, pipelineID, templateID string) (*SaveNodesResult, error) {
	if _, err := uuid.Parse(pipelineID); err != nil {
		return nil, errx.NotFound("流水线不存在")
	}
	if _, err := uuid.Parse(templateID); err != nil {
		return nil, errx.NotFound("流水线模板不存在")
	}
	dag, err := s.pipelines.FindByID(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineNotFound) {
			return nil, errx.NotFound("流水线不存在")
		}
		return nil, err
	}
	tmpl, err := s.templates.FindByID(ctx, templateID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineTemplateNotFound) {
			return nil, errx.NotFound("流水线模板不存在")
		}
		return nil, err
	}
	var appName, envName string
	if s.apps != nil && dag.ApplicationID != "" {
		if app, aerr := s.apps.FindByID(ctx, dag.ApplicationID); aerr == nil && app != nil {
			appName = app.Name
		}
	}
	var env *model.Environment
	if envID := dag.EnvID(); envID != "" && s.envs != nil {
		if found, eerr := s.envs.FindByID(ctx, envID); eerr == nil && found != nil {
			env = found
			envName = found.Name
		}
	}
	// Host 环境下若恰好只有 1 台匹配主机，自动帮用户预填 host_ids，做到开箱即用
	var defaultHostIDs []string
	if env != nil && env.IsHost() && s.deployHosts != nil {
		if allHosts, herr := s.deployHosts.ListSummary(ctx); herr == nil {
			matched := make([]string, 0)
			for _, h := range allHosts {
				if h.MatchesEnvTags(env.HostTags) {
					matched = append(matched, h.ID)
				}
			}
			if len(matched) == 1 {
				defaultHostIDs = matched
			}
		}
	}

	inputs := make([]SaveNodesInput, 0, len(tmpl.Nodes))
	for _, tn := range tmpl.Nodes {
		cfg := renderTemplateNodeConfig(tn.NodeType, tn.Config, appName, envName, defaultHostIDs)
		var px, py *float64
		if tn.PositionX != nil {
			v := float64(*tn.PositionX)
			px = &v
		}
		if tn.PositionY != nil {
			v := float64(*tn.PositionY)
			py = &v
		}
		inputs = append(inputs, SaveNodesInput{
			NodeName:       tn.NodeName,
			NodeType:       tn.NodeType,
			Config:         cfg,
			DependsOn:      append([]string(nil), tn.DependsOn...),
			TimeoutSeconds: tn.TimeoutSeconds,
			PositionX:      px,
			PositionY:      py,
		})
	}

	res, err := s.pipelineSvc.SavePipelineNodes(ctx, pipelineID, inputs, "")
	if err != nil {
		return nil, err
	}
	if err := s.pipelines.UpdateSourceTemplate(ctx, pipelineID, tmpl.ID, tmpl.Version); err != nil {
		return nil, err
	}
	return res, nil
}

const (
	BatchTargetStatusUnconfigured  = "unconfigured"
	BatchTargetStatusUpgradeable   = "upgradeable"
	BatchTargetStatusUpToDate      = "up_to_date"
	BatchTargetStatusOtherTemplate = "other_template"
	BatchTargetStatusCustom        = "custom"
)

// BatchTargetItem 模板批量下发预检中的单个目标应用状态
type BatchTargetItem struct {
	ApplicationID          string `json:"application_id"`
	ApplicationName        string `json:"application_name"`
	PipelineID             string `json:"pipeline_id,omitempty"`
	Status                 string `json:"status"`
	NodeCount              int    `json:"node_count"`
	CurrentTemplateID      string `json:"current_template_id,omitempty"`
	CurrentTemplateName    string `json:"current_template_name,omitempty"`
	CurrentTemplateVersion int    `json:"current_template_version,omitempty"`
	Recommended            bool   `json:"recommended"`
}

// BatchTargetsResult 模板批量下发目标预览结果
type BatchTargetsResult struct {
	TemplateID      string            `json:"template_id"`
	TemplateName    string            `json:"template_name"`
	TemplateVersion int               `json:"template_version"`
	EnvID           string            `json:"env_id"`
	EnvName         string            `json:"env_name"`
	EnvType         string            `json:"env_type"`
	Items           []BatchTargetItem `json:"items"`
}

// BatchApplyTemplateInput 模板批量下发请求参数
type BatchApplyTemplateInput struct {
	EnvID               string
	ApplicationIDs      []string
	OverwriteCustomized bool
	PreserveAppConfig   *bool
}

// BatchApplySkippedItem 批量下发中被护栏跳过的应用明细
type BatchApplySkippedItem struct {
	ApplicationID   string `json:"application_id"`
	ApplicationName string `json:"application_name"`
	Reason          string `json:"reason"`
}

// BatchApplyFailureItem 批量下发中单项失败明细
type BatchApplyFailureItem struct {
	ApplicationID   string `json:"application_id"`
	ApplicationName string `json:"application_name"`
	Reason          string `json:"reason"`
}

// BatchApplyTemplateResult 模板批量下发执行回执
type BatchApplyTemplateResult struct {
	Applied  int                     `json:"applied"`
	Created  int                     `json:"created"`
	Skipped  []BatchApplySkippedItem `json:"skipped"`
	Failures []BatchApplyFailureItem `json:"failures"`
}

func validateTemplateEnvCompatibility(tmpl *model.PipelineTemplate, env *model.Environment) error {
	if tmpl == nil || env == nil {
		return errx.Validation("模板或环境不能为空")
	}
	if !env.IsActive {
		return errx.Conflict("目标环境已停用，无法批量下发模板")
	}
	switch tmpl.TargetEnvType {
	case model.PipelineTemplateTargetHost:
		if !env.IsHost() {
			return errx.Validation("主机发布模板仅适用于 Docker 主机环境")
		}
	case model.PipelineTemplateTargetGitOps:
		if env.IsHost() {
			return errx.Validation("K8s / GitOps 发布模板仅适用于 K8s 环境")
		}
	}
	return nil
}

func classifyBatchTargetStatus(p *model.Pipeline, nodeCount int, tmpl *model.PipelineTemplate) (string, bool) {
	if p == nil || nodeCount == 0 {
		return BatchTargetStatusUnconfigured, true
	}
	if p.SourceTemplateID != nil && strings.TrimSpace(*p.SourceTemplateID) != "" {
		srcID := strings.TrimSpace(*p.SourceTemplateID)
		srcVer := 0
		if p.SourceTemplateVersion != nil {
			srcVer = *p.SourceTemplateVersion
		}
		if srcID == tmpl.ID {
			if srcVer < tmpl.Version {
				return BatchTargetStatusUpgradeable, true
			}
			return BatchTargetStatusUpToDate, false
		}
		return BatchTargetStatusOtherTemplate, false
	}
	return BatchTargetStatusCustom, false
}

func batchTargetSortRank(status string) int {
	switch status {
	case BatchTargetStatusUnconfigured:
		return 0
	case BatchTargetStatusUpgradeable:
		return 1
	case BatchTargetStatusCustom:
		return 2
	case BatchTargetStatusOtherTemplate:
		return 3
	case BatchTargetStatusUpToDate:
		return 4
	default:
		return 5
	}
}

func (s *PipelineTemplateService) resolveBatchCandidateApps(ctx context.Context, env *model.Environment) ([]model.Application, error) {
	if s.apps == nil {
		return nil, nil
	}
	if !env.IsHost() {
		return s.apps.FindGitOpsByEnvironment(ctx, env.ID)
	}
	return s.apps.ListAllApplications(ctx)
}

func (s *PipelineTemplateService) defaultSingleHostIDs(ctx context.Context, env *model.Environment) []string {
	if env == nil || !env.IsHost() || s.deployHosts == nil {
		return nil
	}
	allHosts, herr := s.deployHosts.ListSummary(ctx)
	if herr != nil {
		return nil
	}
	matched := make([]string, 0)
	for _, h := range allHosts {
		if h.MatchesEnvTags(env.HostTags) {
			matched = append(matched, h.ID)
		}
	}
	if len(matched) == 1 {
		return matched
	}
	return nil
}

// BatchTargets 预览指定模板在目标环境下的可下发应用清单与当前流水线状态（零写操作）。
func (s *PipelineTemplateService) BatchTargets(ctx context.Context, templateID, envID string) (*BatchTargetsResult, error) {
	if _, err := uuid.Parse(templateID); err != nil {
		return nil, errx.NotFound("流水线模板不存在")
	}
	if _, err := uuid.Parse(envID); err != nil {
		return nil, errx.Validation("请选择有效的目标环境")
	}
	tmpl, err := s.templates.FindByID(ctx, templateID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineTemplateNotFound) {
			return nil, errx.NotFound("流水线模板不存在")
		}
		return nil, err
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		return nil, err
	}
	if err := validateTemplateEnvCompatibility(tmpl, env); err != nil {
		return nil, err
	}
	apps, err := s.resolveBatchCandidateApps(ctx, env)
	if err != nil {
		return nil, err
	}
	envPipelines, err := s.pipelines.ListByEnvironment(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	pipeByApp := make(map[string]*model.Pipeline, len(envPipelines))
	pipeIDs := make([]string, 0, len(envPipelines))
	for i := range envPipelines {
		p := &envPipelines[i]
		pipeByApp[p.ApplicationID] = p
		pipeIDs = append(pipeIDs, p.ID)
	}
	nodeCounts, err := s.pipelines.CountNodesByPipelineIDs(ctx, pipeIDs)
	if err != nil {
		return nil, err
	}
	tmplNameByID := make(map[string]string)
	if allTmpls, terr := s.templates.List(ctx); terr == nil {
		for _, t := range allTmpls {
			tmplNameByID[t.ID] = t.Name
		}
	}

	items := make([]BatchTargetItem, 0, len(apps))
	for _, app := range apps {
		p := pipeByApp[app.ID]
		cnt := 0
		if p != nil {
			cnt = nodeCounts[p.ID]
		}
		status, recommended := classifyBatchTargetStatus(p, cnt, tmpl)
		row := BatchTargetItem{
			ApplicationID:   app.ID,
			ApplicationName: app.Name,
			Status:          status,
			NodeCount:       cnt,
			Recommended:     recommended,
		}
		if p != nil {
			row.PipelineID = p.ID
			if p.SourceTemplateID != nil {
				row.CurrentTemplateID = strings.TrimSpace(*p.SourceTemplateID)
				row.CurrentTemplateName = tmplNameByID[row.CurrentTemplateID]
			}
			if p.SourceTemplateVersion != nil {
				row.CurrentTemplateVersion = *p.SourceTemplateVersion
			}
		}
		items = append(items, row)
	}
	sort.Slice(items, func(i, j int) bool {
		ri, rj := batchTargetSortRank(items[i].Status), batchTargetSortRank(items[j].Status)
		if ri != rj {
			return ri < rj
		}
		return items[i].ApplicationName < items[j].ApplicationName
	})

	envType := env.EnvType
	if strings.TrimSpace(envType) == "" {
		envType = model.EnvTypeGitOps
	}
	return &BatchTargetsResult{
		TemplateID:      tmpl.ID,
		TemplateName:    tmpl.Name,
		TemplateVersion: tmpl.Version,
		EnvID:           env.ID,
		EnvName:         env.Name,
		EnvType:         envType,
		Items:           items,
	}, nil
}

// BatchApply 将指定流水线模板受控批量下发到目标环境中的选定应用：
//  1. 校验环境类型兼容性（防 Host/K8s 错配）；
//  2. 默认保护已手工自定义或绑定其他模板的流水线（除非显式开启 OverwriteCustomized）；
//  3. 默认智能保留各应用已配置的私有构建/部署参数（git_ref、dockerfile、build_args、host_ids、env_vars 等）；
//  4. 单项失败不阻断其余应用，返回完整成功/跳过/失败回执。
func (s *PipelineTemplateService) BatchApply(ctx context.Context, templateID string, in BatchApplyTemplateInput) (*BatchApplyTemplateResult, error) {
	if _, err := uuid.Parse(templateID); err != nil {
		return nil, errx.NotFound("流水线模板不存在")
	}
	if _, err := uuid.Parse(in.EnvID); err != nil {
		return nil, errx.Validation("请选择有效的目标环境")
	}
	if len(in.ApplicationIDs) == 0 {
		return nil, errx.Validation("请至少选择一个目标应用")
	}
	tmpl, err := s.templates.FindByID(ctx, templateID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineTemplateNotFound) {
			return nil, errx.NotFound("流水线模板不存在")
		}
		return nil, err
	}
	env, err := s.envs.FindByID(ctx, in.EnvID)
	if err != nil {
		return nil, err
	}
	if err := validateTemplateEnvCompatibility(tmpl, env); err != nil {
		return nil, err
	}
	preserveConfig := true
	if in.PreserveAppConfig != nil {
		preserveConfig = *in.PreserveAppConfig
	}

	candidates, err := s.resolveBatchCandidateApps(ctx, env)
	if err != nil {
		return nil, err
	}
	appByID := make(map[string]model.Application, len(candidates))
	for _, a := range candidates {
		appByID[a.ID] = a
	}

	envPipelines, err := s.pipelines.ListByEnvironment(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	pipeByApp := make(map[string]*model.Pipeline, len(envPipelines))
	pipeIDs := make([]string, 0, len(envPipelines))
	for i := range envPipelines {
		p := &envPipelines[i]
		pipeByApp[p.ApplicationID] = p
		pipeIDs = append(pipeIDs, p.ID)
	}
	nodeCounts, err := s.pipelines.CountNodesByPipelineIDs(ctx, pipeIDs)
	if err != nil {
		return nil, err
	}
	defaultHostIDs := s.defaultSingleHostIDs(ctx, env)

	result := &BatchApplyTemplateResult{
		Skipped:  make([]BatchApplySkippedItem, 0),
		Failures: make([]BatchApplyFailureItem, 0),
	}
	seen := make(map[string]struct{}, len(in.ApplicationIDs))
	for _, rawAppID := range in.ApplicationIDs {
		appID := strings.TrimSpace(rawAppID)
		if appID == "" {
			continue
		}
		if _, dup := seen[appID]; dup {
			continue
		}
		seen[appID] = struct{}{}

		app, ok := appByID[appID]
		if !ok {
			result.Failures = append(result.Failures, BatchApplyFailureItem{
				ApplicationID: appID,
				Reason:        "应用不存在或未接入当前目标环境",
			})
			continue
		}

		existingPipe := pipeByApp[app.ID]
		cnt := 0
		if existingPipe != nil {
			cnt = nodeCounts[existingPipe.ID]
		}
		status, _ := classifyBatchTargetStatus(existingPipe, cnt, tmpl)
		if (status == BatchTargetStatusCustom || status == BatchTargetStatusOtherTemplate) && !in.OverwriteCustomized {
			reason := "已存在手工自定义流水线（未勾选允许覆盖）"
			if status == BatchTargetStatusOtherTemplate {
				reason = "已绑定其他发布模板（未勾选允许覆盖）"
			}
			result.Skipped = append(result.Skipped, BatchApplySkippedItem{
				ApplicationID:   app.ID,
				ApplicationName: app.Name,
				Reason:          reason,
			})
			continue
		}

		var oldNodes []*model.PipelineNode
		if existingPipe != nil && preserveConfig && cnt > 0 {
			if olds, nerr := s.pipelines.FindNodesByPipeline(ctx, existingPipe.ID); nerr == nil {
				oldNodes = olds
			}
		}

		var pipelineID string
		if existingPipe == nil {
			envIDCopy := env.ID
			newPipe := &model.Pipeline{
				ApplicationID: app.ID,
				EnvironmentID: &envIDCopy,
				Provider:      model.PipelineProviderDAG,
				JenkinsJob:    "",
				JenkinsParams: model.ParamMap{},
				NativeConfig:  model.ParamMap{},
				Variables:     model.JSONMap{},
			}
			created, uerr := s.pipelines.Upsert(ctx, newPipe)
			if uerr != nil {
				result.Failures = append(result.Failures, BatchApplyFailureItem{
					ApplicationID:   app.ID,
					ApplicationName: app.Name,
					Reason:          "初始化环境流水线失败: " + uerr.Error(),
				})
				continue
			}
			if created {
				result.Created++
			}
			if newPipe.ID != "" {
				pipelineID = newPipe.ID
			} else if refetched, ferr := s.pipelines.FindByApplicationAndEnv(ctx, app.ID, env.ID); ferr == nil && refetched != nil {
				pipelineID = refetched.ID
			}
		} else {
			pipelineID = existingPipe.ID
			if existingPipe.Provider != model.PipelineProviderDAG {
				existingPipe.Provider = model.PipelineProviderDAG
				if _, uerr := s.pipelines.Upsert(ctx, existingPipe); uerr != nil {
					result.Failures = append(result.Failures, BatchApplyFailureItem{
						ApplicationID:   app.ID,
						ApplicationName: app.Name,
						Reason:          "切换流水线为 DAG 编排模式失败: " + uerr.Error(),
					})
					continue
				}
			}
		}
		if pipelineID == "" {
			result.Failures = append(result.Failures, BatchApplyFailureItem{
				ApplicationID:   app.ID,
				ApplicationName: app.Name,
				Reason:          "未能定位应用流水线 ID",
			})
			continue
		}

		inputs := buildTemplateApplyNodes(tmpl.Nodes, app.Name, env.Name, defaultHostIDs, oldNodes, preserveConfig)
		if _, serr := s.pipelineSvc.SavePipelineNodes(ctx, pipelineID, inputs, ""); serr != nil {
			result.Failures = append(result.Failures, BatchApplyFailureItem{
				ApplicationID:   app.ID,
				ApplicationName: app.Name,
				Reason:          serr.Error(),
			})
			continue
		}
		if uerr := s.pipelines.UpdateSourceTemplate(ctx, pipelineID, tmpl.ID, tmpl.Version); uerr != nil {
			result.Failures = append(result.Failures, BatchApplyFailureItem{
				ApplicationID:   app.ID,
				ApplicationName: app.Name,
				Reason:          "更新模板溯源版本失败: " + uerr.Error(),
			})
			continue
		}
		result.Applied++
	}
	return result, nil
}

// preservedAppConfigKeys 批量下发模板时各节点类型默认保留的应用私有配置键，
// 确保统一更新拓扑/审批/通知规范时不清空各应用个性化构建与主机参数。
var preservedAppConfigKeys = map[string][]string{
	model.NodeTypeGitClone: {
		"repo_url", "git_ref", "branch", "depth", "submodules", "credential_id",
	},
	model.NodeTypeBuildKit: {
		"dockerfile", "context", "build_args", "target", "platform",
		"base_image", "runtime_base_image", "image_repo", "image_tag",
		"build_credential_ids", "registry_credential_id",
		"resource_profile", "disable_cache", "node_selector",
	},
	model.NodeTypeSSHDeploy: {
		"host_ids", "host", "port", "username", "password", "private_key", "known_hosts",
		"env_vars", "ports", "volumes", "extra_args", "container_name", "deploy_path", "health_check_url",
	},
	model.NodeTypeNotify: {
		"webhook_url",
	},
}

func isNonEmptyConfigValue(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) != ""
	case []string:
		return len(x) > 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func mergePreservedNodeConfig(nodeType string, rendered, existing model.JSONMap) model.JSONMap {
	if len(existing) == 0 {
		return rendered
	}
	keys := preservedAppConfigKeys[nodeType]
	if len(keys) == 0 {
		return rendered
	}
	out := model.JSONMap{}
	maps.Copy(out, rendered)
	for _, k := range keys {
		oldVal, ok := existing[k]
		if !ok || !isNonEmptyConfigValue(oldVal) {
			continue
		}
		// notify 节点：若新模板已显式配置了统一 webhook_url 则采用模板值；仅模板留空时继承应用原有 webhook
		if nodeType == model.NodeTypeNotify && k == "webhook_url" && isNonEmptyConfigValue(out[k]) {
			continue
		}
		out[k] = oldVal
	}
	return out
}

func buildTemplateApplyNodes(
	tmplNodes []model.PipelineTemplateNode,
	appName, envName string,
	defaultHostIDs []string,
	oldNodes []*model.PipelineNode,
	preserveAppConfig bool,
) []SaveNodesInput {
	oldByName := make(map[string]*model.PipelineNode, len(oldNodes))
	oldByType := make(map[string]*model.PipelineNode, len(oldNodes))
	for _, n := range oldNodes {
		oldByName[n.NodeName] = n
		if _, exists := oldByType[n.NodeType]; !exists {
			oldByType[n.NodeType] = n
		}
	}
	inputs := make([]SaveNodesInput, 0, len(tmplNodes))
	for _, tn := range tmplNodes {
		cfg := renderTemplateNodeConfig(tn.NodeType, tn.Config, appName, envName, defaultHostIDs)
		if preserveAppConfig && len(oldNodes) > 0 {
			matched := oldByName[tn.NodeName]
			if matched == nil || matched.NodeType != tn.NodeType {
				matched = oldByType[tn.NodeType]
			}
			if matched != nil {
				cfg = mergePreservedNodeConfig(tn.NodeType, cfg, matched.Config)
			}
		}
		var px, py *float64
		if tn.PositionX != nil {
			v := float64(*tn.PositionX)
			px = &v
		}
		if tn.PositionY != nil {
			v := float64(*tn.PositionY)
			py = &v
		}
		inputs = append(inputs, SaveNodesInput{
			NodeName:       tn.NodeName,
			NodeType:       tn.NodeType,
			Config:         cfg,
			DependsOn:      append([]string(nil), tn.DependsOn...),
			TimeoutSeconds: tn.TimeoutSeconds,
			PositionX:      px,
			PositionY:      py,
		})
	}
	return inputs
}

// SaveAsTemplate 将指定流水线当前画布另存为团队自定义模板：
// 自动剥离敏感凭证（password / private_key / webhook_url）与专属主机 ID，
// 并将当前应用名/环境名替换为 ${APP_NAME} / ${ENV_NAME} 占位符，确保跨应用复用安全。
func (s *PipelineTemplateService) SaveAsTemplate(ctx context.Context, pipelineID string, in SaveAsTemplateInput, createdBy string) (*model.PipelineTemplate, error) {
	if _, err := uuid.Parse(pipelineID); err != nil {
		return nil, errx.NotFound("流水线不存在")
	}
	dag, err := s.pipelines.FindByID(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineNotFound) {
			return nil, errx.NotFound("流水线不存在")
		}
		return nil, err
	}
	nodes, err := s.pipelines.FindNodesByPipeline(ctx, pipelineID)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, errx.Validation("当前画布为空，无法另存为模板")
	}

	var appName, envName, inferredEnvType string
	if s.apps != nil && dag.ApplicationID != "" {
		if app, aerr := s.apps.FindByID(ctx, dag.ApplicationID); aerr == nil && app != nil {
			appName = app.Name
		}
	}
	if envID := dag.EnvID(); envID != "" && s.envs != nil {
		if env, eerr := s.envs.FindByID(ctx, envID); eerr == nil && env != nil {
			envName = env.Name
			inferredEnvType = env.EnvType
		}
	}
	targetEnvType := strings.TrimSpace(in.TargetEnvType)
	if targetEnvType == "" {
		if inferredEnvType != "" {
			targetEnvType = inferredEnvType
		} else {
			targetEnvType = model.PipelineTemplateTargetAny
		}
	}

	tmplNodes := make([]model.PipelineTemplateNode, 0, len(nodes))
	for _, n := range nodes {
		sanitizedCfg := sanitizeNodeConfigForTemplate(n.NodeType, n.Config, appName, envName)
		tmplNodes = append(tmplNodes, model.PipelineTemplateNode{
			NodeName:       n.NodeName,
			NodeType:       n.NodeType,
			Config:         sanitizedCfg,
			DependsOn:      append([]string(nil), n.DependsOn...),
			TimeoutSeconds: n.TimeoutSeconds,
			PositionX:      n.PositionX,
			PositionY:      n.PositionY,
		})
	}
	active := true
	return s.Create(ctx, SavePipelineTemplateInput{
		Name:          in.Name,
		Scene:         in.Scene,
		TargetEnvType: targetEnvType,
		Description:   in.Description,
		Nodes:         tmplNodes,
		IsActive:      &active,
	}, createdBy)
}

func renderTemplateNodeConfig(nodeType string, raw model.JSONMap, appName, envName string, defaultHostIDs []string) model.JSONMap {
	cfg := model.JSONMap{}
	maps.Copy(cfg, raw)
	replacer := strings.NewReplacer("${APP_NAME}", appName, "${ENV_NAME}", envName)
	for k, v := range cfg {
		if s, ok := v.(string); ok {
			cfg[k] = replacer.Replace(s)
		}
	}
	switch nodeType {
	case model.NodeTypeArgoCDDeploy:
		if appName != "" && strings.TrimSpace(asString(cfg["app_name"])) == "" {
			cfg["app_name"] = appName
		}
		if envName != "" && strings.TrimSpace(asString(cfg["env_name"])) == "" {
			cfg["env_name"] = envName
		}
	case model.NodeTypeSSHDeploy:
		if appName != "" && strings.TrimSpace(asString(cfg["container_name"])) == "" {
			cfg["container_name"] = appName
		}
		if len(defaultHostIDs) > 0 {
			if existing, ok := cfg["host_ids"]; !ok || existing == nil {
				cfg["host_ids"] = defaultHostIDs
			}
		}
	}
	return cfg
}

func sanitizeNodeConfigForTemplate(nodeType string, raw model.JSONMap, appName, envName string) model.JSONMap {
	cfg := model.JSONMap{}
	for k, v := range raw {
		if isSensitiveNodeConfigKey(k) {
			cfg[k] = ""
			continue
		}
		// 另存为全员可读共享模板时，剥离特定环境/凭据绑定与主机指纹，避免敏感信息横向泄露
		if k == "build_credential_ids" || k == "known_hosts" {
			continue
		}
		if nodeType == model.NodeTypeSSHDeploy && (k == "host_ids" || k == "host") {
			continue
		}
		// env_vars 常含数据库/API 密钥：保留 KEY= 结构作为模板占位，清空全部 VALUE
		if k == "env_vars" {
			if s, ok := v.(string); ok {
				cfg[k] = sanitizeEnvVarsForTemplate(s)
				continue
			}
		}
		if s, ok := v.(string); ok {
			if appName != "" && (k == "app_name" || k == "container_name") && strings.TrimSpace(s) == appName {
				cfg[k] = "${APP_NAME}"
				continue
			}
			if envName != "" && k == "env_name" && strings.TrimSpace(s) == envName {
				cfg[k] = "${ENV_NAME}"
				continue
			}
		}
		cfg[k] = v
	}
	return cfg
}

// sanitizeEnvVarsForTemplate 将多行 KEY=VALUE 脱敏为 KEY= 占位，保留变量键名结构同时不泄露密钥值
func sanitizeEnvVarsForTemplate(raw string) string {
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if key, _, found := strings.Cut(trimmed, "="); found {
			key = strings.TrimSpace(key)
			if key != "" {
				out = append(out, key+"=")
			}
		}
	}
	return strings.Join(out, "\n")
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func validateTemplateNodes(nodes []model.PipelineTemplateNode) ([]model.PipelineTemplateNode, error) {
	if len(nodes) == 0 {
		return nil, errx.Validation("模板至少需要包含一个节点")
	}
	if len(nodes) > 100 {
		return nil, errx.Validation("模板节点数量不能超过 100")
	}
	seen := make(map[string]struct{}, len(nodes))
	out := make([]model.PipelineTemplateNode, 0, len(nodes))
	defs := make([]*model.PipelineNode, 0, len(nodes))
	for i, n := range nodes {
		name := strings.TrimSpace(n.NodeName)
		if name == "" {
			return nil, errx.Validation(fmt.Sprintf("第 %d 个节点缺少 node_name", i+1))
		}
		if !nodeNamePattern.MatchString(name) {
			return nil, errx.Validation(fmt.Sprintf("节点名 %q 非法", name))
		}
		if _, dup := seen[name]; dup {
			return nil, errx.Validation(fmt.Sprintf("模板中节点名 %q 重复", name))
		}
		seen[name] = struct{}{}
		if !model.IsValidNodeType(n.NodeType) {
			return nil, errx.Validation(fmt.Sprintf("节点 %q 的类型 %q 非法", name, n.NodeType))
		}
		cfg := model.JSONMap{}
		for k, v := range n.Config {
			if isSensitiveNodeConfigKey(k) {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" && s != sensitiveMask {
					return nil, errx.Validation(fmt.Sprintf("模板节点 %q 禁止包含敏感凭证字段 %q，请留空后在应用侧填写", name, k))
				}
				cfg[k] = ""
				continue
			}
			cfg[k] = v
		}
		deps := make([]string, 0, len(n.DependsOn))
		depSeen := map[string]struct{}{}
		for _, d := range n.DependsOn {
			d = strings.TrimSpace(d)
			if d == "" {
				continue
			}
			if _, ok := depSeen[d]; ok {
				continue
			}
			depSeen[d] = struct{}{}
			deps = append(deps, d)
		}
		out = append(out, model.PipelineTemplateNode{
			NodeName:       name,
			NodeType:       n.NodeType,
			Config:         cfg,
			DependsOn:      deps,
			TimeoutSeconds: n.TimeoutSeconds,
			PositionX:      n.PositionX,
			PositionY:      n.PositionY,
		})
		defs = append(defs, &model.PipelineNode{
			NodeName:  name,
			NodeType:  n.NodeType,
			DependsOn: model.StringSlice(deps),
		})
	}
	if _, err := pipeline.BuildGraph(defs); err != nil {
		return nil, errx.Validation("模板 DAG 拓扑非法: " + err.Error())
	}
	return out, nil
}

func cloneTemplateNodes(src []model.PipelineTemplateNode) []model.PipelineTemplateNode {
	out := make([]model.PipelineTemplateNode, 0, len(src))
	for _, n := range src {
		cfg := model.JSONMap{}
		maps.Copy(cfg, n.Config)
		var ts, px, py *int
		if n.TimeoutSeconds != nil {
			v := *n.TimeoutSeconds
			ts = &v
		}
		if n.PositionX != nil {
			v := *n.PositionX
			px = &v
		}
		if n.PositionY != nil {
			v := *n.PositionY
			py = &v
		}
		out = append(out, model.PipelineTemplateNode{
			NodeName:       n.NodeName,
			NodeType:       n.NodeType,
			Config:         cfg,
			DependsOn:      append([]string(nil), n.DependsOn...),
			TimeoutSeconds: ts,
			PositionX:      px,
			PositionY:      py,
		})
	}
	return out
}
