package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// R14 制品分页验收：105 条数据下 page=6&page_size=20 返回 5 条 + total=105；
// 越界页、超上限 page_size 与非法 page 的收敛行为
func TestArtifactListPagination(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)

	repoID := ""
	t.Run("准备仓库与 105 条制品", func(t *testing.T) {
		testDB.Exec(`TRUNCATE TABLE artifacts, artifact_repositories CASCADE`)
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/artifact-repositories", adminTok, map[string]any{
			"name": "pagination-repo",
		}), http.StatusCreated, 0)
		var repo struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(env.Data, &repo); err != nil {
			t.Fatalf("解析仓库响应失败: %v", err)
		}
		repoID = repo.ID

		uploadPath := "/api/v1/artifact-repositories/" + repoID + "/artifacts"
		for i := 1; i <= 105; i++ {
			version := fmt.Sprintf("v%04d", i)
			w := doRawRequest(t, server, uploadArtifactRequest(t, uploadPath, version, "", "content-"+version))
			if w.Code != http.StatusCreated {
				t.Fatalf("上传制品 %s 应返回 201，实际 %d", version, w.Code)
			}
		}
	})

	fetch := func(query string) (items int, total int64, code int) {
		t.Helper()
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet,
			"/api/v1/artifact-repositories/"+repoID+"/artifacts"+query, adminTok, nil), http.StatusOK, 0)
		var page struct {
			Items []json.RawMessage `json:"items"`
			Total int64             `json:"total"`
		}
		if err := json.Unmarshal(env.Data, &page); err != nil {
			t.Fatalf("解析分页响应失败: %v", err)
		}
		return len(page.Items), page.Total, http.StatusOK
	}

	t.Run("105 条数据第 6 页返回 5 条", func(t *testing.T) {
		items, total, _ := fetch("?page=6&page_size=20")
		if items != 5 || total != 105 {
			t.Fatalf("page=6&page_size=20 应返回 5 条 + total=105，实际 %d 条 + total=%d", items, total)
		}
	})
	t.Run("默认分页 20 条", func(t *testing.T) {
		items, total, _ := fetch("")
		if items != 20 || total != 105 {
			t.Fatalf("默认分页应返回 20 条 + total=105，实际 %d 条 + total=%d", items, total)
		}
	})
	t.Run("page_size 超上限回落默认值", func(t *testing.T) {
		// 与各 repository 既有语义一致：超上限不截断而是回落默认 20
		items, total, _ := fetch("?page=1&page_size=1000")
		if items != 20 || total != 105 {
			t.Fatalf("page_size 超上限应回落默认 20 条 + total=105，实际 %d 条 + total=%d", items, total)
		}
		t.Run("page_size=100 为上限", func(t *testing.T) {
			items, total, _ := fetch("?page=1&page_size=100")
			if items != 100 || total != 105 {
				t.Fatalf("page_size=100 应返回 100 条 + total=105，实际 %d 条 + total=%d", items, total)
			}
		})
	})
	t.Run("越界页返回空集", func(t *testing.T) {
		items, total, _ := fetch("?page=99&page_size=20")
		if items != 0 || total != 105 {
			t.Fatalf("越界页应返回 0 条 + total=105，实际 %d 条 + total=%d", items, total)
		}
	})
	t.Run("非法 page 归位第 1 页", func(t *testing.T) {
		items, total, _ := fetch("?page=-1&page_size=20")
		if items != 20 || total != 105 {
			t.Fatalf("page=-1 应归位第 1 页（20 条 + total=105），实际 %d 条 + total=%d", items, total)
		}
	})
	t.Run("非法 page 参数返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet,
			"/api/v1/artifact-repositories/"+repoID+"/artifacts?page=abc", adminTok, nil),
			http.StatusBadRequest, 40001)
	})
}
