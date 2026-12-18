package takeover

import (
	"fmt"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

// TemplateChartVersion 通用模板的 semver 约束（模板仓预置版本由平台维护）
const TemplateChartVersion = "1.x.x"

// AppChartVersion 应用 Chart 初始版本
const AppChartVersion = "1.0.0"

// TakeoverFiles 接管一个应用要写入模板仓的三个文件
type TakeoverFiles struct {
	// Paths 相对模板仓根目录
	ChartPath  string
	ValuesPath string
	MetaPath   string

	ChartYAML  string
	ValuesYAML string
	MetaYAML   string
}

// RenderChartYAML 生成应用 Chart.yaml（引用通用模板，file:// 相对路径）。
// GitLab 仓库内 apps/<env>/<name>/Chart.yaml（三层）相对 templates/<tpl>/ 需上跳三层
func RenderChartYAML(appName, templateName string) string {
	return fmt.Sprintf(`apiVersion: v2
name: %s
version: %s
dependencies:
  - name: %s
    version: "%s"
    repository: "file://../../../templates/%s"
`, appName, AppChartVersion, templateName, TemplateChartVersion, templateName)
}

// metaYAML 平台元数据（ArgoCD 不读取，仅平台审计与追溯用）
type metaYAML struct {
	CreatedBy        string `json:"createdBy"`
	CreatedAt        string `json:"createdAt"`
	Template         string `json:"template"`
	TemplateVersion  string `json:"templateVersion"`
	SourceDeployment string `json:"sourceDeployment"`
	SourceNamespace  string `json:"sourceNamespace"`
	Description      string `json:"description"`
}

// GenerateFiles 从 Deployment 反推并渲染三个文件内容（纯函数，幂等）。
// envName 决定落盘目录 apps/<env>/<appName>/（同应用多环境互不覆盖）；
// operator 为当前操作人，now 为生成时间（测试可注入固定值）。
func GenerateFiles(d *DiscoveredDeployment, envName, operator string, now time.Time) (*TakeoverFiles, error) {
	values, err := ReverseDeployment(d.Deployment)
	if err != nil {
		return nil, err
	}
	valuesBytes, err := yaml.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("序列化 values 失败: %w", err)
	}
	meta, err := yaml.Marshal(metaYAML{
		CreatedBy:        operator,
		CreatedAt:        now.UTC().Format(time.RFC3339),
		Template:         d.Info.MatchedTemplate,
		TemplateVersion:  TemplateChartVersion,
		SourceDeployment: d.Info.Name,
		SourceNamespace:  d.Info.Namespace,
	})
	if err != nil {
		return nil, fmt.Errorf("序列化 meta 失败: %w", err)
	}
	appName := d.Info.Name
	return &TakeoverFiles{
		ChartPath:  fmt.Sprintf("apps/%s/%s/Chart.yaml", envName, appName),
		ValuesPath: fmt.Sprintf("apps/%s/%s/values.yaml", envName, appName),
		MetaPath:   fmt.Sprintf("apps/%s/%s/meta.yaml", envName, appName),

		ChartYAML:  RenderChartYAML(appName, d.Info.MatchedTemplate),
		ValuesYAML: ensureTrailingNewline(string(valuesBytes)),
		MetaYAML:   ensureTrailingNewline(string(meta)),
	}, nil
}

// PreviewItem 预览接口响应条目
type PreviewItem struct {
	App        string  `json:"app"`
	Namespace  string  `json:"namespace"`
	Template   string  `json:"template"`
	Confidence float64 `json:"confidence"`
	ChartYAML  string  `json:"chart_yaml"`
	ValuesYAML string  `json:"values_yaml"`
	MetaYAML   string  `json:"meta_yaml"`
	// 渲染一致性验证结果（模板未配置/渲染失败时为 nil，由 error 通道报错）
	RenderConsistent *bool        `json:"render_consistent"`
	Severity         string       `json:"severity"`
	Diff             string       `json:"diff"`
	DiffDetails      []DiffDetail `json:"diff_details"`
}

func ensureTrailingNewline(s string) string {
	if strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}

// MetaYAMLSemanticEqual 判断两份 meta.yaml 除 createdAt 时间戳外是否完全一致：
// 重试接管时重新生成 meta.yaml 会带新时间戳，忽略 createdAt 差异可避免误报文件冲突。
func MetaYAMLSemanticEqual(existingYAML, candidateYAML string) bool {
	if existingYAML == candidateYAML {
		return true
	}
	var a, b metaYAML
	if err := yaml.Unmarshal([]byte(existingYAML), &a); err != nil {
		return false
	}
	if err := yaml.Unmarshal([]byte(candidateYAML), &b); err != nil {
		return false
	}
	// 须确认确实是有效的 meta.yaml（至少有 template 或 sourceDeployment），避免非结构化内容误判相等
	if a.Template == "" && a.SourceDeployment == "" {
		return false
	}
	a.CreatedAt = ""
	b.CreatedAt = ""
	return a == b
}
