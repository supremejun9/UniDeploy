package seedcharts

import (
	"embed"
	"fmt"
	"strings"
)

//go:embed base/Chart.yaml.tpl base/values.yaml base/templates/_helpers.tpl base/templates/deployment.yaml base/templates/service.yaml base/templates/ingress.yaml
var baseFS embed.FS

type TemplateMeta struct {
	Name        string
	Description string
}

// BuiltinTemplates 平台内置的 4 套通用 Helm 模板（与 scripts/gen-templates.sh 同源）
var BuiltinTemplates = []TemplateMeta{
	{Name: "java-springboot", Description: "Java / Spring Boot 应用通用 Helm 模板"},
	{Name: "go-generic", Description: "Go 应用通用 Helm 模板"},
	{Name: "node-generic", Description: "Node.js 应用通用 Helm 模板"},
	{Name: "generic", Description: "通用兜底 Helm 模板（任意应用）"},
}

var staticFiles = []string{
	"values.yaml",
	"templates/_helpers.tpl",
	"templates/deployment.yaml",
	"templates/service.yaml",
	"templates/ingress.yaml",
}

// RenderAll 生成全部 4 套通用模板对应的 GitLab 模板仓文件路径与内容（templates/<name>/...）。
func RenderAll() (map[string]string, []string, error) {
	chartTplBytes, err := baseFS.ReadFile("base/Chart.yaml.tpl")
	if err != nil {
		return nil, nil, fmt.Errorf("读取内置 Chart.yaml.tpl 失败: %w", err)
	}
	chartTpl := string(chartTplBytes)

	staticContents := make(map[string]string, len(staticFiles))
	for _, rel := range staticFiles {
		b, err := baseFS.ReadFile("base/" + rel)
		if err != nil {
			return nil, nil, fmt.Errorf("读取内置模板文件 %s 失败: %w", rel, err)
		}
		staticContents[rel] = string(b)
	}

	files := make(map[string]string, len(BuiltinTemplates)*(len(staticFiles)+1))
	names := make([]string, 0, len(BuiltinTemplates))
	for _, tpl := range BuiltinTemplates {
		names = append(names, tpl.Name)
		prefix := "templates/" + tpl.Name + "/"
		chart := strings.ReplaceAll(chartTpl, "@NAME@", tpl.Name)
		chart = strings.ReplaceAll(chart, "@DESCRIPTION@", tpl.Description)
		files[prefix+"Chart.yaml"] = chart
		for _, rel := range staticFiles {
			files[prefix+rel] = staticContents[rel]
		}
	}
	return files, names, nil
}
