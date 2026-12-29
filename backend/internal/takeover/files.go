package takeover

import (
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/kustomize"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
)

// BrownfieldFileOptions 存量工作负载 Kustomize 清单生成选项
type BrownfieldFileOptions struct {
	AppID            string
	AppName          string // 平台应用名；为空时取 Deployment 名
	EnvName          string
	Operator         string
	GeneratedAt      time.Time
	TargetContainer  string
	IncludeServices  bool
	IncludeIngresses bool
}

// TakeoverFiles 存量导入写入 GitOps 仓的 envs/<env>/<app>/ Kustomize 多文件清单
type TakeoverFiles struct {
	KustomizePath     string // envs/<env>/<app>
	DeploymentPath    string // envs/<env>/<app>/deployment.yaml
	KustomizationPath string // envs/<env>/<app>/kustomization.yaml
	WorkloadName      string
	TargetContainer   string
	TargetImage       string
	HPAManaged        bool

	DeploymentYAML    string
	KustomizationYAML string
	RenderedYAML      string
	// Files 仓库根相对路径 ("envs/<env>/<app>/...") -> YAML 内容
	Files map[string]string
	// LocalFiles 目录内相对文件名 ("deployment.yaml", "kustomization.yaml", ...) -> YAML 内容
	LocalFiles map[string]string
}

// GenerateFiles 从 live Deployment 生成 envs/<env>/<app>/ Kustomize 清单并通过 krusty 零差异校验。
func GenerateFiles(d *DiscoveredDeployment, envName, operator string, now time.Time) (*TakeoverFiles, error) {
	return GenerateFilesWithOptions(d, BrownfieldFileOptions{
		AppName:     d.Info.Name,
		EnvName:     envName,
		Operator:    operator,
		GeneratedAt: now,
	})
}

// GenerateFilesWithOptions 按指定平台应用名、目标主容器与伴生 Service/Ingress 选项生成 Kustomize 清单。
func GenerateFilesWithOptions(d *DiscoveredDeployment, opts BrownfieldFileOptions) (*TakeoverFiles, error) {
	if d == nil || d.Deployment == nil {
		return nil, fmt.Errorf("待导入的 Deployment 不能为空")
	}
	appName := strings.TrimSpace(opts.AppName)
	if appName == "" {
		appName = d.Deployment.Name
	}
	envName := strings.TrimSpace(opts.EnvName)
	if envName == "" {
		return nil, fmt.Errorf("环境名称不能为空")
	}
	var svcs []*corev1.Service
	if opts.IncludeServices {
		svcs = d.Services
	}
	var ings []*networkingv1.Ingress
	if opts.IncludeIngresses {
		ings = d.Ingresses
	}
	hpaManaged := d.Info.HPAManaged || d.Info.HasHPA || d.Deployment.Spec.Replicas == nil
	brownfield, err := kustomize.BuildBrownfieldManifests(kustomize.BrownfieldInput{
		Header: kustomize.HeaderMeta{
			EnvName:      envName,
			Namespace:    d.Deployment.Namespace,
			AppName:      appName,
			WorkloadKind: "Deployment",
			WorkloadName: d.Deployment.Name,
		},
		LiveDeployment:  d.Deployment,
		Services:        svcs,
		Ingresses:       ings,
		TargetContainer: opts.TargetContainer,
		HPAManaged:      hpaManaged,
	})
	if err != nil {
		return nil, err
	}
	dir := kustomize.EnvAppDir(envName, appName)
	repoFiles := make(map[string]string, len(brownfield.Files))
	localFiles := make(map[string]string, len(brownfield.Files))
	for rel, content := range brownfield.Files {
		localFiles[rel] = content
		repoFiles[kustomize.EnvAppFilePath(envName, appName, rel)] = content
	}
	renderedYAML := ""
	if brownfield.Rendered != nil {
		renderedYAML = brownfield.Rendered.YAML
	}
	return &TakeoverFiles{
		KustomizePath:     dir,
		DeploymentPath:    kustomize.EnvAppFilePath(envName, appName, "deployment.yaml"),
		KustomizationPath: kustomize.EnvAppFilePath(envName, appName, "kustomization.yaml"),
		WorkloadName:      brownfield.WorkloadName,
		TargetContainer:   brownfield.TargetContainer,
		TargetImage:       brownfield.CurrentImage,
		HPAManaged:        hpaManaged,
		DeploymentYAML:    localFiles["deployment.yaml"],
		KustomizationYAML: localFiles["kustomization.yaml"],
		RenderedYAML:      renderedYAML,
		Files:             repoFiles,
		LocalFiles:        localFiles,
	}, nil
}

// PreviewItem 预览接口响应条目（v2.0 Kustomize 清单 + 向后兼容字段）
type PreviewItem struct {
	App                   string            `json:"app"`
	WorkloadName          string            `json:"workload_name"`
	Namespace             string            `json:"namespace"`
	KustomizePath         string            `json:"kustomize_path"`
	TargetContainer       string            `json:"target_container"`
	Containers            []string          `json:"containers,omitempty"`
	PlaintextSensitiveEnv []string          `json:"plaintext_sensitive_env,omitempty"`
	HPAManaged            bool              `json:"hpa_managed"`
	DeploymentYAML        string            `json:"deployment_yaml"`
	KustomizationYAML     string            `json:"kustomization_yaml"`
	Files                 map[string]string `json:"files"`
	RenderedYAML          string            `json:"rendered_yaml"`
	// 兼容旧版字段（ChartYAML/MetaYAML 置空，ValuesYAML 映射 kustomization.yaml）
	Template         string       `json:"template,omitempty"`
	Confidence       float64      `json:"confidence,omitempty"`
	ChartYAML        string       `json:"chart_yaml,omitempty"`
	ValuesYAML       string       `json:"values_yaml,omitempty"`
	MetaYAML         string       `json:"meta_yaml,omitempty"`
	RenderConsistent *bool        `json:"render_consistent"`
	Severity         string       `json:"severity"`
	Diff             string       `json:"diff"`
	DiffDetails      []DiffDetail `json:"diff_details"`
}

// StripGeneratedAtHeader 剥离平台注释头中的动态时间戳行（# Generated-At: ...），
// 确保重试导入对比已有 Kustomize 文件时不会因生成时间戳变化误报冲突。
func StripGeneratedAtHeader(content string) string {
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "# Generated-At:") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
