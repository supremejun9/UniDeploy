package seedcharts

import (
	"os"
	"path/filepath"
	"testing"
)

// TestEmbeddedMatchesTemplatesSeed 确保后端内置 embed 模板与仓库顶层 templates-seed 逐字节一致，
// 避免改了 templates-seed/_base 却忘跑 scripts/gen-templates.sh 导致不同源。
func TestEmbeddedMatchesTemplatesSeed(t *testing.T) {
	files, names, err := RenderAll()
	if err != nil {
		t.Fatalf("RenderAll 失败: %v", err)
	}
	if len(names) != 4 {
		t.Fatalf("应包含 4 套模板，实际 %d", len(names))
	}
	seedRoot := filepath.Join("..", "..", "..", "..", "templates-seed")
	for _, name := range names {
		for _, rel := range append([]string{"Chart.yaml"}, staticFiles...) {
			wantPath := filepath.Join(seedRoot, name, filepath.FromSlash(rel))
			wantBytes, err := os.ReadFile(wantPath)
			if err != nil {
				t.Fatalf("读取 %s 失败: %v", wantPath, err)
			}
			got := files["templates/"+name+"/"+rel]
			if got != string(wantBytes) {
				t.Errorf("内置模板 templates/%s/%s 与 templates-seed 不同步，请重新运行 ./scripts/gen-templates.sh", name, rel)
			}
		}
	}
}
