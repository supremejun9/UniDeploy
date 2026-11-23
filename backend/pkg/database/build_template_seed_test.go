package database

import (
	"testing"

	"github.com/unideploy/unideploy/internal/service"
)

// 内置 seed 模板一致性：正文过校验、schema 参数均有 ARG 声明、
// 必填参数提供后 ResolveTemplateParams 可通过（防止 seed 文案与 schema 脱节）
func TestBuiltinBuildTemplatesConsistent(t *testing.T) {
	seeds := builtinBuildTemplates()
	if len(seeds) == 0 {
		t.Fatal("内置模板清单为空")
	}
	for _, tmpl := range seeds {
		t.Run(tmpl.Name, func(t *testing.T) {
			if !tmpl.IsBuiltin {
				t.Fatal("seed 模板须标记 IsBuiltin")
			}
			if err := service.ValidateTemplateContent(tmpl.Content, tmpl.ParamsSchema); err != nil {
				t.Fatalf("正文校验失败: %v", err)
			}
			params := map[string]string{}
			for _, p := range tmpl.ParamsSchema {
				if p.Required {
					params[p.Name] = "ut-placeholder"
				}
			}
			if _, err := service.ResolveTemplateParams(&tmpl, params); err != nil {
				t.Fatalf("参数解析失败: %v", err)
			}
		})
	}
}
