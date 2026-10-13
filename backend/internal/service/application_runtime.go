package service

import (
	"context"
	"errors"
	"sync"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// ApplicationRuntimeConfig 应用在单个部署位置的实际运行配置(集群读取,只读运维视角,
// 与 GitOps 期望配置 deployment_config 并排展示、互不替代)
type ApplicationRuntimeConfig struct {
	EnvironmentID   string                            `json:"environment_id"`
	EnvironmentName string                            `json:"environment_name"`
	Namespace       string                            `json:"namespace"`
	DesiredReplicas int32                             `json:"desired_replicas"`
	ReadyReplicas   int32                             `json:"ready_replicas"`
	Containers      []model.ApplicationContainerLimit `json:"containers"`
	// NotFound 集群中无此应用的 Deployment(尚未部署或已清理)
	NotFound bool `json:"not_found"`
	// Error 该位置读取失败原因(单位置失败不阻断其他位置)
	Error string `json:"error,omitempty"`
}

// RuntimeConfigs 逐部署位置读取集群 Deployment 的实际副本数与资源限制。
// 位置口径与列表一致:接管应用取 registered binding,普通应用取部署记录去重位置;
// Deployment 名即应用名(与 Pod 面板 ListDeploymentPods 同口径)。
func (s *ApplicationService) RuntimeConfigs(ctx context.Context, id string) ([]ApplicationRuntimeConfig, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if err := s.apps.AttachDeploymentLocationsByID(ctx, app); err != nil {
		return nil, err
	}
	// 各位置并行读取：环境不可达时单次 GET 最长等满超时,串行时延迟随位置数叠加;
	// 并发上限 4 与快照同步侧一致;results 按 index 回填,输出顺序与串行版一致
	results := make([]ApplicationRuntimeConfig, len(app.DeploymentLocations))
	var wg sync.WaitGroup
	limit := make(chan struct{}, 4)
	for i := range app.DeploymentLocations {
		wg.Add(1)
		go func(i int, loc model.DeploymentLocation) {
			defer wg.Done()
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
			case <-ctx.Done():
				results[i] = ApplicationRuntimeConfig{
					EnvironmentID:   loc.EnvironmentID,
					EnvironmentName: loc.EnvironmentName,
					Namespace:       loc.Namespace,
					Error:           "读取集群 Deployment 超时，请刷新重试",
				}
				return
			}
			item := ApplicationRuntimeConfig{
				EnvironmentID:   loc.EnvironmentID,
				EnvironmentName: loc.EnvironmentName,
				Namespace:       loc.Namespace,
			}
			env, envErr := s.envs.FindByID(ctx, loc.EnvironmentID)
			if envErr != nil {
				item.Error = "环境不存在或已删除"
				results[i] = item
				return
			}
			summary, getErr := k8s.GetDeploymentSummary(ctx, []byte(env.K8sKubeconfig), loc.Namespace, app.Name)
			switch {
			case getErr == nil:
				item.DesiredReplicas = summary.Desired
				item.ReadyReplicas = summary.Ready
				for _, c := range summary.Containers {
					item.Containers = append(item.Containers, model.ApplicationContainerLimit{
						Name: c.Name, CPULimit: c.CPULimit, MemoryLimit: c.MemoryLimit,
					})
				}
			case apierrors.IsNotFound(getErr):
				item.NotFound = true
			default:
				item.Error = "读取集群 Deployment 失败，请检查环境连接"
			}
			results[i] = item
		}(i, app.DeploymentLocations[i])
	}
	wg.Wait()
	return results, nil
}
