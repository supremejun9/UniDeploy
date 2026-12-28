package docs

import (
	"strings"
	"testing"
)

func TestSwaggerSpecRegistered(t *testing.T) {
	if SwaggerInfo == nil || SwaggerInfo.Title == "" {
		t.Fatal("SwaggerInfo 未初始化")
	}
	rendered := SwaggerInfo.ReadDoc()
	if !strings.Contains(rendered, `"swagger": "2.0"`) {
		t.Fatal("Swagger 模板渲染结果异常")
	}
}
