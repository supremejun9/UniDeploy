package argocd

import (
	"bytes"
	"embed"
	"fmt"
	"text/template"

	"gopkg.in/yaml.v3"
)

//go:embed templates/application.yaml
var templateFS embed.FS

func RenderApplicationManifest(spec ApplicationSpec) ([]byte, error) {
	if spec.Replicas <= 0 {
		spec.Replicas = MinReplicas
	}
	if spec.Project == "" {
		return nil, fmt.Errorf("Application 的 project 不能为空（按环境名派生）")
	}
	if spec.SystemNamespace == "" {
		spec.SystemNamespace = "argocd"
	}
	if spec.DestinationServer == "" {
		spec.DestinationServer = "https://kubernetes.default.svc"
	}
	tmpl, err := template.ParseFS(templateFS, "templates/application.yaml")
	if err != nil {
		return nil, fmt.Errorf("加载 Application 模板失败: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, spec); err != nil {
		return nil, fmt.Errorf("渲染 Application 模板失败: %w", err)
	}
	return buf.Bytes(), nil
}

func RenderApplicationMap(spec ApplicationSpec) (map[string]any, error) {
	manifest, err := RenderApplicationManifest(spec)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := yaml.Unmarshal(manifest, &out); err != nil {
		return nil, fmt.Errorf("解析渲染后的 Application 失败: %w", err)
	}
	if specMap, ok := out["spec"].(map[string]any); ok {
		if !spec.Kustomize && !spec.PureGitOps && !spec.Takeover && spec.ImageTag != "" {
			specMap["info"] = []any{map[string]any{"name": "image.tag", "value": spec.ImageTag}}
		}
		// 差异免管规则（含 HPA /spec/replicas 自动追加）程序化注入
		if ig := spec.MergedIgnoreDifferences(); len(ig) > 0 {
			specMap["ignoreDifferences"] = ig
		}
	}
	return out, nil
}
