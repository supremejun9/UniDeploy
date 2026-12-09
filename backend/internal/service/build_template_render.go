package service

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
)

// 平台保留 build-arg 键：基础镜像注入专用（基础镜像库下拉快照），
// 模板参数不得占用
var reservedBuildArgs = map[string]bool{
	"BUILD_BASE_IMAGE":   true,
	"RUNTIME_BASE_IMAGE": true,
}

var buildArgNamePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// argDeclarationPattern 模板正文中的 `ARG KEY` 声明（含默认值形态 `ARG KEY=...`）；
// 参数必须先声明才能经 build-arg 生效（BuildKit 对未声明的 build-arg 仅告警不生效）
var argDeclarationPattern = regexp.MustCompile(`(?im)^\s*ARG\s+([A-Z][A-Z0-9_]*)`)

// ValidateTemplateContent 模板正文校验：非空、含 FROM、保留键不在参数中
func ValidateTemplateContent(content string, params []model.BuildTemplateParam) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("模板正文不能为空")
	}
	if !strings.Contains(content, "FROM") {
		return fmt.Errorf("模板正文缺少 FROM 指令")
	}
	for _, p := range params {
		if !buildArgNamePattern.MatchString(p.Name) {
			return fmt.Errorf("参数名非法（须为大写字母开头的 [A-Z0-9_]）: %s", p.Name)
		}
		if reservedBuildArgs[p.Name] {
			return fmt.Errorf("参数名 %s 为平台保留键（基础镜像注入专用）", p.Name)
		}
	}
	return nil
}

// declaredArgs 提取模板正文声明的 ARG 键集合
func declaredArgs(content string) map[string]bool {
	out := map[string]bool{}
	for _, m := range argDeclarationPattern.FindAllStringSubmatch(content, -1) {
		out[m[1]] = true
	}
	return out
}

// ResolveTemplateParams 校验并补齐参数：
//   - 未知键拒绝（与 schema 不符即拦截，防止误传永不生效的参数）
//   - 必填缺失拒绝；缺失的非必填项回填 schema 默认值（表单预填一致）
//
// 返回注入 build-arg 的最终键值（不含基础镜像保留键）
func ResolveTemplateParams(tmpl *model.BuildTemplate, params map[string]string) (map[string]string, error) {
	declared := declaredArgs(tmpl.Content)
	resolved := make(map[string]string, len(tmpl.ParamsSchema))
	allowed := map[string]bool{}
	for _, p := range tmpl.ParamsSchema {
		allowed[p.Name] = true
		if !declared[p.Name] {
			return nil, fmt.Errorf("参数 %s 未在模板正文声明 ARG，请先修正模板", p.Name)
		}
		v := strings.TrimSpace(params[p.Name])
		if v == "" {
			if p.Required {
				return nil, fmt.Errorf("缺少必填参数: %s", p.Name)
			}
			v = p.Default
		}
		if strings.ContainsAny(v, "\n\"'") {
			return nil, fmt.Errorf("参数 %s 值非法（不允许换行或引号）", p.Name)
		}
		resolved[p.Name] = v
	}
	for k := range params {
		if !allowed[k] {
			return nil, fmt.Errorf("未知参数: %s", k)
		}
	}
	return resolved, nil
}

// ResolveInlineParams inline Dockerfile 参数解析：正文 ARG 声明即参数清单，
// 与模板参数同机制（build-arg 注入，不做文本替换）。差异点：
//   - 无 schema，仅注入非空值——空值=未提供，ARG 自带默认值生效；
//     注入空串会覆盖掉 Dockerfile 默认值，故显式跳过
//   - 保留键拒绝（基础镜像由流水线基础镜像配置注入，参数不得旁路）
//   - 未声明的键拒绝（BuildKit 对未声明 build-arg 仅告警不生效，防误配静默失效）
func ResolveInlineParams(content string, params map[string]string) (map[string]string, error) {
	declared := declaredArgs(content)
	resolved := make(map[string]string, len(params))
	for k, v := range params {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if !buildArgNamePattern.MatchString(k) {
			return nil, fmt.Errorf("参数名非法（须为大写字母开头的 [A-Z0-9_]）: %s", k)
		}
		if reservedBuildArgs[k] {
			return nil, fmt.Errorf("参数 %s 为平台保留键（基础镜像注入专用，由流水线基础镜像配置提供）", k)
		}
		if !declared[k] {
			return nil, fmt.Errorf("参数 %s 未在 Dockerfile 声明 ARG，请先在内容中添加 ARG %s", k, k)
		}
		if strings.ContainsAny(v, "\n\"'") {
			return nil, fmt.Errorf("参数 %s 值非法（不允许换行或引号）", k)
		}
		resolved[k] = v
	}
	return resolved, nil
}
