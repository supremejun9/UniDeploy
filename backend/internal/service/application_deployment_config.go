package service

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/api/resource"
)

type UpdateDeploymentConfig struct {
	Replicas     *int                   `json:"replicas"`
	Containers   []UpdateContainerLimit `json:"containers"`
	LastCommitID string                 `json:"last_commit_id"`
}

type UpdateContainerLimit struct {
	Name        string  `json:"name"`
	CPULimit    *string `json:"cpu_limit"`
	MemoryLimit *string `json:"memory_limit"`
}

func readDeploymentConfig(content, name, namespace string) (*model.ApplicationDeploymentConfig, error) {
	values, err := validateValues(content, name, namespace)
	if err != nil {
		return nil, err
	}
	// 所有接管模板的 replicas 缺省值为 1；显式 0 必须保留。
	cfg := &model.ApplicationDeploymentConfig{Replicas: 1}
	if value, exists := values["replicas"]; exists {
		replicas, ok := value.(int)
		if !ok || replicas < 0 {
			return nil, errx.Validation("replicas 必须是非负整数")
		}
		cfg.Replicas = replicas
	}
	containers, ok := values["containers"].([]any)
	if !ok || len(containers) == 0 {
		return nil, errx.Validation("values 缺少有效的 containers 配置")
	}
	seen := map[string]bool{}
	for _, value := range containers {
		container, ok := value.(map[string]any)
		if !ok {
			return nil, errx.Validation("容器配置必须是 YAML 对象")
		}
		name, ok := container["name"].(string)
		if !ok || name == "" || seen[name] {
			return nil, errx.Validation("容器名称不能为空或重复")
		}
		seen[name] = true
		limits := model.ApplicationContainerLimit{Name: name}
		if value, exists := container["resources"]; exists && value != nil {
			resources, ok := value.(map[string]any)
			if !ok {
				return nil, errx.Validation("resources 必须是 YAML 对象")
			}
			if value, exists := resources["limits"]; exists && value != nil {
				limitMap, ok := value.(map[string]any)
				if !ok {
					return nil, errx.Validation("resources.limits 必须是 YAML 对象")
				}
				for key, dest := range map[string]*string{"cpu": &limits.CPULimit, "memory": &limits.MemoryLimit} {
					if value, exists := limitMap[key]; exists {
						*dest = fmt.Sprint(value)
						if err := validateResourceLimit(*dest); err != nil {
							return nil, err
						}
					}
				}
			}
		}
		cfg.Containers = append(cfg.Containers, limits)
	}
	return cfg, nil
}

func validateResourceLimit(value string) error {
	q, err := resource.ParseQuantity(value)
	if err != nil || q.Sign() < 0 {
		return errx.Validation("资源限制须为非负 Kubernetes 数量，例如 500m、1Gi；留空可移除限制")
	}
	return nil
}

// 使用 YAML 节点只改指定字段，保留注释、其他容器、requests 与额外资源。
func patchDeploymentConfig(content, name, namespace string, in UpdateDeploymentConfig) (string, error) {
	before, err := readDeploymentConfig(content, name, namespace)
	if err != nil {
		return "", err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return "", errx.Validation("values YAML 无效")
	}
	root := doc.Content[0]
	if in.Replicas != nil {
		if *in.Replicas < 0 {
			return "", errx.Validation("副本数必须大于等于 0")
		}
		if *in.Replicas != before.Replicas {
			if err := setYAMLScalar(root, "replicas", strconv.Itoa(*in.Replicas), "!!int"); err != nil {
				return "", err
			}
		}
	}
	containers := yamlField(root, "containers")
	if containers == nil || containers.Kind != yaml.SequenceNode {
		return "", errx.Validation("containers 使用了 YAML 别名，请在部署模板中编辑")
	}
	seen := map[string]bool{}
	for _, patch := range in.Containers {
		if seen[patch.Name] {
			return "", errx.Validation("不能重复修改同一个容器")
		}
		seen[patch.Name] = true
		var target *yaml.Node
		for _, node := range containers.Content {
			if field := yamlField(node, "name"); field != nil && field.Value == patch.Name {
				target = node
				break
			}
		}
		if target == nil {
			return "", errx.Validation("待修改的容器不存在: " + patch.Name)
		}
		for key, value := range map[string]*string{"cpu": patch.CPULimit, "memory": patch.MemoryLimit} {
			if value == nil {
				continue
			}
			limit := strings.TrimSpace(*value)
			if limit != "" {
				if err := validateResourceLimit(limit); err != nil {
					return "", err
				}
			}
			resources, err := yamlMap(target, "resources")
			if err != nil {
				return "", err
			}
			// 不允许限制低于已有 request，避免提交无法调度的 Pod。
			if requests := yamlField(resources, "requests"); requests != nil && limit != "" {
				if requests.Kind != yaml.MappingNode {
					return "", errx.Validation("resources.requests 使用了 YAML 别名，请在部署模板中编辑")
				}
				if request := yamlField(requests, key); request != nil {
					rq, err := resource.ParseQuantity(request.Value)
					lq, _ := resource.ParseQuantity(limit)
					if err != nil || rq.Sign() < 0 || lq.Cmp(rq) < 0 {
						return "", errx.Validation("容器 " + patch.Name + " 的 " + key + " 限制不能低于已有 requests")
					}
				}
			}
			limits, err := yamlMap(resources, "limits")
			if err != nil {
				return "", err
			}
			if limit == "" {
				deleteYAMLField(limits, key)
			} else if err := setYAMLScalar(limits, key, limit, "!!str"); err != nil {
				return "", err
			}
		}
	}
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(&doc); err != nil {
		return "", err
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	after, err := readDeploymentConfig(out.String(), name, namespace)
	if err != nil {
		return "", err
	}
	if reflect.DeepEqual(before, after) {
		return "", errx.Validation("副本数和资源限制没有变化，无需提交")
	}
	return out.String(), nil
}

func yamlField(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func yamlMap(parent *yaml.Node, key string) (*yaml.Node, error) {
	if parent.Anchor != "" || yamlField(parent, "<<") != nil {
		return nil, errx.Validation("配置使用了 YAML 合并键，请在部署模板中编辑")
	}
	field := yamlField(parent, key)
	if field == nil {
		field = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, field)
	} else if field.Kind == yaml.ScalarNode && field.Tag == "!!null" {
		field.Kind, field.Tag, field.Value = yaml.MappingNode, "!!map", ""
	}
	if field.Kind != yaml.MappingNode || field.Anchor != "" || yamlField(field, "<<") != nil {
		return nil, errx.Validation(key + " 使用了非对象或 YAML 别名，请在部署模板中编辑")
	}
	return field, nil
}

func setYAMLScalar(parent *yaml.Node, key, value, tag string) error {
	if parent.Anchor != "" {
		return errx.Validation("配置使用了 YAML 锚点，请在部署模板中编辑")
	}
	field := yamlField(parent, key)
	if field == nil {
		field = &yaml.Node{Kind: yaml.ScalarNode}
		parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, field)
	}
	if field.Kind != yaml.ScalarNode || field.Anchor != "" {
		return errx.Validation(key + " 使用了 YAML 别名，请在部署模板中编辑")
	}
	field.Tag, field.Value = tag, value
	return nil
}

func deleteYAMLField(parent *yaml.Node, key string) {
	for i := 0; i < len(parent.Content); i += 2 {
		if parent.Content[i].Value == key {
			parent.Content = append(parent.Content[:i], parent.Content[i+2:]...)
			return
		}
	}
}

func (s *ApplicationService) SaveDeploymentConfig(ctx context.Context, id string, in UpdateDeploymentConfig, operator string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	snapshot, err := s.GetValues(ctx, id)
	if err != nil {
		return "", err
	}
	if snapshot.ReadOnlyReason != "" {
		return "", errx.Forbidden(snapshot.ReadOnlyReason)
	}
	if in.LastCommitID == "" || snapshot.LastCommitID != in.LastCommitID {
		return "", errx.Conflict("配置已被更新，请重新加载后合并修改")
	}
	app, _, _, err := s.valuesTarget(ctx, id)
	if err != nil {
		return "", err
	}
	content, err := patchDeploymentConfig(snapshot.Content, app.Name, app.Takeover.Namespace, in)
	if err != nil {
		return "", err
	}
	return s.SaveValues(ctx, id, SaveApplicationValues{Content: content, LastCommitID: in.LastCommitID, Message: "Update " + app.Name + " replicas and resource limits"}, operator)
}

// loadDeploymentConfig 装配展示用部署配置:读库内快照,缺失时同步拉取一次。
// GitLab 抖动时快照命中即正常返回;仅快照缺失且同步失败才提示"尚未同步"。
// 编辑表单不走本函数——ApplicationEditor 打开时经 GetValues 实时读 GitLab。
// 快照与 DeploymentConfig 有意共享指针:model 无写回路径,不存在写穿风险。
func (s *ApplicationService) loadDeploymentConfig(ctx context.Context, app *model.Application) {
	if app.DeploymentConfigSnapshot != nil {
		app.DeploymentConfig = app.DeploymentConfigSnapshot
		return
	}
	if err := s.syncDeploymentConfigSnapshot(ctx, app); err != nil {
		app.DeploymentConfigError = notSyncedDeploymentConfigMessage
		return
	}
	fresh, err := s.apps.FindByID(ctx, app.ID)
	if err == nil && fresh.DeploymentConfigSnapshot != nil {
		app.DeploymentConfig = fresh.DeploymentConfigSnapshot
		app.DeploymentConfigSyncedAt = fresh.DeploymentConfigSyncedAt
		app.DefaultReplicas = fresh.DefaultReplicas
		app.CPULimit, app.MemoryLimit = fresh.CPULimit, fresh.MemoryLimit
		return
	}
	// 同步成功但回读失败或快照仍缺失:与同步失败同文案,不留中性无提示态
	app.DeploymentConfigError = notSyncedDeploymentConfigMessage
}

func (s *ApplicationService) loadDeploymentConfigs(ctx context.Context, apps []model.Application) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	// 限制并发与总读取时间，单个仓库失败不影响其他应用的显示。
	limit := make(chan struct{}, 4)
	for i := range apps {
		wg.Add(1)
		go func(app *model.Application) {
			defer wg.Done()
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
				s.loadDeploymentConfig(ctx, app)
			case <-ctx.Done():
				app.DeploymentConfigError = "读取 GitOps YAML 配置超时，请刷新重试"
			}
		}(&apps[i])
	}
	wg.Wait()
}
