package service

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

const renderTestContent = `ARG BUILD_BASE_IMAGE
ARG RUNTIME_BASE_IMAGE
ARG SERVER_PORT
ARG JAVA_OPTS
FROM ${BUILD_BASE_IMAGE} AS build
RUN echo build
FROM ${RUNTIME_BASE_IMAGE}
ARG SERVER_PORT=8080
ARG JAVA_OPTS=""
ENV SERVER_PORT=${SERVER_PORT}`

func renderTestTemplate() *model.BuildTemplate {
	return &model.BuildTemplate{
		Content: renderTestContent,
		ParamsSchema: []model.BuildTemplateParam{
			{Name: "SERVER_PORT", Default: "8080"},
			{Name: "JAVA_OPTS"},
			{Name: "BUILD_COMMAND", Required: true},
		},
	}
}

func TestValidateTemplateContent(t *testing.T) {
	params := []model.BuildTemplateParam{{Name: "SERVER_PORT"}}
	if err := ValidateTemplateContent("", params); err == nil {
		t.Fatal("空正文应拒绝")
	}
	if err := ValidateTemplateContent("RUN echo hi", params); err == nil {
		t.Fatal("缺少 FROM 应拒绝")
	}
	if err := ValidateTemplateContent(renderTestContent, []model.BuildTemplateParam{{Name: "lower_case"}}); err == nil {
		t.Fatal("小写参数名应拒绝")
	}
	if err := ValidateTemplateContent(renderTestContent, []model.BuildTemplateParam{{Name: "BUILD_BASE_IMAGE"}}); err == nil {
		t.Fatal("保留键应拒绝")
	}
	if err := ValidateTemplateContent(renderTestContent, params); err != nil {
		t.Fatalf("合法模板被拒绝: %v", err)
	}
}

func TestDeclaredArgs(t *testing.T) {
	declared := declaredArgs(renderTestContent)
	for _, key := range []string{"BUILD_BASE_IMAGE", "RUNTIME_BASE_IMAGE", "SERVER_PORT", "JAVA_OPTS"} {
		if !declared[key] {
			t.Fatalf("应识别 ARG 声明 %s", key)
		}
	}
	if declared["NOT_DECLARED"] {
		t.Fatal("不应识别未声明的键")
	}
}

func TestResolveTemplateParams(t *testing.T) {
	tmpl := renderTestTemplate()
	// BUILD_COMMAND 未在正文声明：schema 与正文脱节即拒绝
	if _, err := ResolveTemplateParams(tmpl, map[string]string{"BUILD_COMMAND": "mvn package"}); err == nil {
		t.Fatal("schema 参数未声明 ARG 应拒绝")
	}

	tmpl.ParamsSchema = tmpl.ParamsSchema[:2]
	t.Run("默认值补齐", func(t *testing.T) {
		resolved, err := ResolveTemplateParams(tmpl, map[string]string{})
		if err != nil {
			t.Fatalf("合法参数被拒绝: %v", err)
		}
		if resolved["SERVER_PORT"] != "8080" || resolved["JAVA_OPTS"] != "" {
			t.Fatalf("默认值补齐不符: %+v", resolved)
		}
	})
	t.Run("显式值覆盖默认", func(t *testing.T) {
		resolved, err := ResolveTemplateParams(tmpl, map[string]string{"SERVER_PORT": "9090", "JAVA_OPTS": "-Xms512m -Xmx2g"})
		if err != nil {
			t.Fatal(err)
		}
		if resolved["SERVER_PORT"] != "9090" || resolved["JAVA_OPTS"] != "-Xms512m -Xmx2g" {
			t.Fatalf("显式值未生效: %+v", resolved)
		}
	})
	t.Run("未知参数拒绝", func(t *testing.T) {
		if _, err := ResolveTemplateParams(tmpl, map[string]string{"UNKNOWN": "x"}); err == nil {
			t.Fatal("未知参数应拒绝")
		}
	})
	t.Run("值禁换行引号", func(t *testing.T) {
		for _, v := range []string{"a\nb", `a"b`, "a'b"} {
			if _, err := ResolveTemplateParams(tmpl, map[string]string{"JAVA_OPTS": v}); err == nil {
				t.Fatalf("非法值应拒绝: %q", v)
			}
		}
	})
	t.Run("必填缺失拒绝", func(t *testing.T) {
		req := &model.BuildTemplate{
			Content:      "ARG BUILD_COMMAND\nFROM alpine\nRUN sh -c \"${BUILD_COMMAND}\"",
			ParamsSchema: []model.BuildTemplateParam{{Name: "BUILD_COMMAND", Required: true}},
		}
		if _, err := ResolveTemplateParams(req, map[string]string{}); err == nil || !strings.Contains(err.Error(), "必填") {
			t.Fatalf("必填缺失应拒绝: %v", err)
		}
		if _, err := ResolveTemplateParams(req, map[string]string{"BUILD_COMMAND": "mvn package"}); err != nil {
			t.Fatalf("必填提供后应通过: %v", err)
		}
	})
}
