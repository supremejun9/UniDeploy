package service

import (
	"strings"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
)

// buildInitialHostDAGNodes 为非 K8s Docker 主机应用一步构建标准 3 节点 DAG（git_clone → buildkit → ssh_deploy）：
//   - 若提交了 host_ids，严格校验每台主机均归属 targetEnv.HostTags 范围；
//   - 若未提交 host_ids，自动选中当前主机环境标签匹配的全部主机作为默认目标；
//   - buildkit 节点回填编译基础镜像（base_image）与运行基础镜像（runtime_base_image）；
//   - ssh_deploy 节点默认使用 ${IMAGE_REF}，无缝消费上游 buildkit 产物。
func buildInitialHostDAGNodes(
	tx *gorm.DB,
	pipelineID string,
	app *model.Application,
	targetEnv *model.Environment,
	cfg *HostDeployInit,
) ([]model.PipelineNode, error) {
	if cfg == nil {
		cfg = &HostDeployInit{}
	}

	var allHosts []model.DeployHost
	if tx != nil && tx.Migrator().HasTable(&model.DeployHost{}) {
		if err := tx.Select("id", "name", "tags").Order("name ASC").Find(&allHosts).Error; err != nil {
			return nil, err
		}
	}
	allowedByID := make(map[string]model.DeployHost, len(allHosts))
	defaultHostIDs := make([]string, 0, len(allHosts))
	for _, h := range allHosts {
		if h.MatchesEnvTags(targetEnv.HostTags) {
			allowedByID[h.ID] = h
			defaultHostIDs = append(defaultHostIDs, h.ID)
		}
	}

	selectedHostIDs := make([]string, 0, len(cfg.HostIDs))
	if len(cfg.HostIDs) > 0 {
		seen := make(map[string]struct{}, len(cfg.HostIDs))
		for _, rawID := range cfg.HostIDs {
			id := strings.TrimSpace(rawID)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			if len(allHosts) > 0 {
				if _, ok := allowedByID[id]; !ok {
					return nil, errx.Validation("所选部署主机不在目标环境的允许标签范围内")
				}
			}
			selectedHostIDs = append(selectedHostIDs, id)
		}
	} else {
		selectedHostIDs = defaultHostIDs
	}

	buildkitCfg := model.JSONMap{
		"source":    "upstream",
		"image_tag": "",
	}
	if v := strings.TrimSpace(cfg.BaseImage); v != "" {
		buildkitCfg["base_image"] = v
	}
	if v := strings.TrimSpace(cfg.RuntimeBaseImage); v != "" {
		buildkitCfg["runtime_base_image"] = v
	}

	transport := strings.TrimSpace(cfg.Transport)
	if transport != "job" {
		transport = "direct"
	}
	deployMode := strings.TrimSpace(cfg.DeployMode)
	if deployMode != "docker_compose" {
		deployMode = "docker_run"
	}
	containerName := strings.TrimSpace(cfg.ContainerName)
	if containerName == "" {
		containerName = app.Name
	}
	restartPolicy := strings.TrimSpace(cfg.RestartPolicy)
	if restartPolicy == "" {
		restartPolicy = "unless-stopped"
	}

	sshCfg := model.JSONMap{
		"host_ids":       selectedHostIDs,
		"transport":      transport,
		"deploy_mode":    deployMode,
		"image":          "${IMAGE_REF}",
		"container_name": containerName,
		"ports":          strings.TrimSpace(cfg.Ports),
		"restart_policy": restartPolicy,
		"network":        strings.TrimSpace(cfg.Network),
		"volumes":        cfg.Volumes,
		"env_vars":       cfg.EnvVars,
	}
	if deployMode == "docker_compose" {
		sshCfg["project_name"] = strings.TrimSpace(cfg.ProjectName)
		sshCfg["service_name"] = strings.TrimSpace(cfg.ServiceName)
		composeSource := strings.TrimSpace(cfg.ComposeSource)
		if composeSource == "" {
			composeSource = "inline"
		}
		sshCfg["compose_source"] = composeSource
		sshCfg["compose_content"] = cfg.ComposeContent
		sshCfg["compose_path"] = strings.TrimSpace(cfg.ComposePath)
	}

	x1, y1 := 60, 140
	x2, y2 := 320, 140
	x3, y3 := 580, 140

	return []model.PipelineNode{
		{
			PipelineID: pipelineID,
			NodeName:   "clone-1",
			NodeType:   model.NodeTypeGitClone,
			Config:     model.JSONMap{"git_ref": "", "depth": "1"},
			DependsOn:  model.StringSlice{},
			PositionX:  &x1,
			PositionY:  &y1,
		},
		{
			PipelineID: pipelineID,
			NodeName:   "buildkit-1",
			NodeType:   model.NodeTypeBuildKit,
			Config:     buildkitCfg,
			DependsOn:  model.StringSlice{"clone-1"},
			PositionX:  &x2,
			PositionY:  &y2,
		},
		{
			PipelineID: pipelineID,
			NodeName:   "ssh-deploy-1",
			NodeType:   model.NodeTypeSSHDeploy,
			Config:     sshCfg,
			DependsOn:  model.StringSlice{"buildkit-1"},
			PositionX:  &x3,
			PositionY:  &y3,
		},
	}, nil
}

// buildInitialK8sDAGNodes 为新建 K8s 应用初始化标准 3 节点 DAG（git_clone → buildkit → argocd_deploy），
// 创建完成后研发无需手动拼画布即可在「发布」弹窗中一键从代码构建并发布。
func buildInitialK8sDAGNodes(
	pipelineID string,
	app *model.Application,
	targetEnv *model.Environment,
) []model.PipelineNode {
	x1, y1 := 60, 140
	x2, y2 := 320, 140
	x3, y3 := 580, 140
	return []model.PipelineNode{
		{
			PipelineID: pipelineID,
			NodeName:   "clone-1",
			NodeType:   model.NodeTypeGitClone,
			Config:     model.JSONMap{"git_ref": "", "depth": "1"},
			DependsOn:  model.StringSlice{},
			PositionX:  &x1,
			PositionY:  &y1,
		},
		{
			PipelineID: pipelineID,
			NodeName:   "buildkit-1",
			NodeType:   model.NodeTypeBuildKit,
			Config:     model.JSONMap{"source": "upstream", "image_tag": ""},
			DependsOn:  model.StringSlice{"clone-1"},
			PositionX:  &x2,
			PositionY:  &y2,
		},
		{
			PipelineID: pipelineID,
			NodeName:   "argocd-deploy-1",
			NodeType:   model.NodeTypeArgoCDDeploy,
			Config: model.JSONMap{
				"app_name": app.Name,
				"env_name": targetEnv.Name,
			},
			DependsOn: model.StringSlice{"buildkit-1"},
			PositionX: &x3,
			PositionY: &y3,
		},
	}
}
