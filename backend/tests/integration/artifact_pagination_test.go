package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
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

// uploadArtifactWithAppRequest 带 application_id 的制品上传请求（批次 3.9 fixture）
func uploadArtifactWithAppRequest(t *testing.T, path string, version string, applicationID string, content string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("version", version)
	if applicationID != "" {
		_ = writer.WriteField("application_id", applicationID)
	}
	part, err := writer.CreateFormFile("file", "app.tar.gz")
	if err != nil {
		t.Fatalf("构造表单失败: %v", err)
	}
	_, _ = part.Write([]byte(content))
	_ = writer.Close()
	req, err := http.NewRequest(http.MethodPost, path, &body)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+adminTok)
	return req
}

// 批次 3.9：application_id 过滤参数——仅返回关联制品；与其他仓库制品隔离；
// 分页 total 为过滤后计数；不带该参数时行为不变（向后兼容）
func TestListArtifactsApplicationFilter(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)

	var repo1ID, repo2ID, appAID, appBID string
	t.Run("准备两个仓库、两个应用与制品", func(t *testing.T) {
		testDB.Exec(`TRUNCATE TABLE artifacts, artifact_repositories CASCADE`)

		appEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", adminTok, map[string]any{
			"name":     "artifact-filter-app-a",
			"git_repo": "https://git.example.com/team/artifact-filter-app-a.git",
		}), http.StatusCreated, 0)
		var appA struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(appEnv.Data, &appA); err != nil {
			t.Fatalf("解析应用 A 失败: %v", err)
		}
		appAID = appA.ID

		appBEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", adminTok, map[string]any{
			"name":     "artifact-filter-app-b",
			"git_repo": "https://git.example.com/team/artifact-filter-app-b.git",
		}), http.StatusCreated, 0)
		var appB struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(appBEnv.Data, &appB); err != nil {
			t.Fatalf("解析应用 B 失败: %v", err)
		}
		appBID = appB.ID

		createRepo := func(name string) string {
			t.Helper()
			env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/artifact-repositories", adminTok, map[string]any{
				"name": name,
			}), http.StatusCreated, 0)
			var repo struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(env.Data, &repo); err != nil {
				t.Fatalf("解析仓库响应失败: %v", err)
			}
			return repo.ID
		}
		repo1ID = createRepo("filter-repo-1")
		repo2ID = createRepo("filter-repo-2")

		// 每仓库同一构成：应用 A 关联 2 个、无关联 1 个、应用 B 1 个；
		// 版本带仓库前缀以便断言仓库隔离
		uploads := []struct {
			version string
			appID   string
		}{
			{version: "f1-a1", appID: appAID},
			{version: "f1-a2", appID: appAID},
			{version: "f1-orphan", appID: ""},
			{version: "f1-b1", appID: appBID},
		}
		uploads2 := []struct {
			version string
			appID   string
		}{
			{version: "f2-a1", appID: appAID},
			{version: "f2-a2", appID: appAID},
			{version: "f2-orphan", appID: ""},
			{version: "f2-b1", appID: appBID},
		}
		upload := func(repoID string, rows []struct {
			version string
			appID   string
		}) {
			t.Helper()
			path := "/api/v1/artifact-repositories/" + repoID + "/artifacts"
			for _, row := range rows {
				w := doRawRequest(t, server, uploadArtifactWithAppRequest(t, path, row.version, row.appID, "content-"+row.version))
				if w.Code != http.StatusCreated {
					t.Fatalf("上传制品 %s 应返回 201，实际 %d", row.version, w.Code)
				}
			}
		}
		upload(repo1ID, uploads)
		upload(repo2ID, uploads2)
	})

	fetch := func(repoID string, applicationID string, search string) (versions []string, appIDs []string, total int64) {
		t.Helper()
		params := url.Values{}
		if applicationID != "" {
			params.Set("application_id", applicationID)
		}
		if search != "" {
			params.Set("search", search)
		}
		query := ""
		if len(params) > 0 {
			query = "?" + params.Encode()
		}
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet,
			"/api/v1/artifact-repositories/"+repoID+"/artifacts"+query, adminTok, nil), http.StatusOK, 0)
		var page struct {
			Items []struct {
				Version       string  `json:"version"`
				ApplicationID *string `json:"application_id"`
			} `json:"items"`
			Total int64 `json:"total"`
		}
		if err := json.Unmarshal(env.Data, &page); err != nil {
			t.Fatalf("解析分页响应失败: %v", err)
		}
		for _, item := range page.Items {
			versions = append(versions, item.Version)
			if item.ApplicationID != nil {
				appIDs = append(appIDs, *item.ApplicationID)
			}
		}
		return versions, appIDs, page.Total
	}

	t.Run("应用 A 过滤仅返回关联制品", func(t *testing.T) {
		versions, appIDs, total := fetch(repo1ID, appAID, "")
		if len(versions) != 2 || total != 2 {
			t.Fatalf("repo1 过滤应用 A 应返回 2 条 + total=2，实际 %v + total=%d", versions, total)
		}
		for _, id := range appIDs {
			if id != appAID {
				t.Fatalf("过滤结果应全部 application_id==appA，实际含 %s", id)
			}
		}
	})
	t.Run("过滤后 total 为过滤计数而非仓库总数", func(t *testing.T) {
		_, _, total := fetch(repo1ID, appBID, "")
		if total != 1 {
			t.Fatalf("repo1 过滤应用 B 应 total=1，实际 %d", total)
		}
	})
	t.Run("与其他仓库制品隔离", func(t *testing.T) {
		versions, _, _ := fetch(repo1ID, appAID, "")
		for _, v := range versions {
			if len(v) >= 3 && v[:2] == "f2" {
				t.Fatalf("repo1 过滤结果不应包含 repo2 制品: %s", v)
			}
		}
	})
	t.Run("不带 application_id 时行为不变", func(t *testing.T) {
		versions, _, total := fetch(repo1ID, "", "")
		if len(versions) != 4 || total != 4 {
			t.Fatalf("不带过滤应返回全量 4 条 + total=4，实际 %v + total=%d", versions, total)
		}
	})
	t.Run("search 与 application_id 组合过滤", func(t *testing.T) {
		// search=f1-a 独立命中版本 f1-a1/f1-a2（文件名固定 app.tar.gz 不参与命中），
		// 组合应用 A 过滤后仍应为同两条，且 application_id 逐条为 appA
		versions, appIDs, total := fetch(repo1ID, appAID, "f1-a")
		if len(versions) != 2 || total != 2 {
			t.Fatalf("search=f1-a + 应用 A 过滤应返回 2 条 + total=2，实际 %v + total=%d", versions, total)
		}
		for _, id := range appIDs {
			if id != appAID {
				t.Fatalf("组合过滤结果应全部 application_id==appA，实际含 %s", id)
			}
		}
	})
}
