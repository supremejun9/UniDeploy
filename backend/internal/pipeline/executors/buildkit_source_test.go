package executors

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestParseBuildSource(t *testing.T) {
	t.Run("缺省与 git 显式值均走原生克隆", func(t *testing.T) {
		for _, src := range []string{"", "git"} {
			cfg := model.JSONMap{}
			if src != "" {
				cfg["source"] = src
			}
			got, err := parseBuildSource(cfg, map[string]string{})
			if err != nil {
				t.Fatalf("source=%q 应合法: %v", src, err)
			}
			if got.mode != buildSourceGit || got.objectKey != "" {
				t.Errorf("source=%q 应为 git 模式, got %+v", src, got)
			}
		}
	})

	t.Run("upstream 缺 WORKSPACE_REF 立即报错", func(t *testing.T) {
		_, err := parseBuildSource(model.JSONMap{"source": "upstream"}, map[string]string{})
		if err == nil || !strings.Contains(err.Error(), "WORKSPACE_REF") {
			t.Errorf("缺上游产出应报错, got %v", err)
		}
	})

	t.Run("upstream 键非法拒绝", func(t *testing.T) {
		vars := map[string]string{"WORKSPACE_REF": "runs/../../etc/passwd"}
		_, err := parseBuildSource(model.JSONMap{"source": "upstream"}, vars)
		if err == nil || !strings.Contains(err.Error(), "非法") {
			t.Errorf("穿越键应拒绝, got %v", err)
		}
	})

	t.Run("upstream 合法键通过并保留对象键", func(t *testing.T) {
		vars := map[string]string{"WORKSPACE_REF": "runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz"}
		got, err := parseBuildSource(model.JSONMap{"source": "upstream"}, vars)
		if err != nil {
			t.Fatalf("合法键应通过: %v", err)
		}
		if got.mode != buildSourceUpstream || got.objectKey != vars["WORKSPACE_REF"] {
			t.Errorf("解析结果不符: %+v", got)
		}
	})

	t.Run("非法 source 取值拒绝（防笔误静默走 git）", func(t *testing.T) {
		_, err := parseBuildSource(model.JSONMap{"source": "gitlab"}, map[string]string{})
		if err == nil || !strings.Contains(err.Error(), "仅允许 git / upstream") {
			t.Errorf("非法取值应报错, got %v", err)
		}
	})
}
