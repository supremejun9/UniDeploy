package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGitLabRepoCRUD(t *testing.T) {
	server := newTestServer(t)

	createBody := func(name, url string) map[string]any {
		return map[string]any{
			"name": name, "url": url, "token": "glpat-secret-token",
			"default_branch": "main", "purpose": "template",
		}
	}

	t.Run("developer 无权访问仓库配置", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/settings/gitlab/repos", developerTok, nil), http.StatusForbidden, 40301)
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos", developerTok, createBody("x", "team/repo")), http.StatusForbidden, 40301)
	})

	var createdID string

	t.Run("创建仓库且 Token 不回显", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos", adminTok,
			createBody("deploy-templates", "https://gitlab.example.com/devops/deploy-templates.git")), http.StatusCreated, 0)
		var repo map[string]any
		if err := json.Unmarshal(env.Data, &repo); err != nil {
			t.Fatalf("解析响应失败: %v", err)
		}
		if _, ok := repo["token"]; ok {
			t.Fatalf("响应不应包含 token 字段: %v", repo)
		}
		if repo["name"] != "deploy-templates" || repo["purpose"] != "template" || repo["default_branch"] != "main" {
			t.Fatalf("创建结果不正确: %v", repo)
		}
		createdID, _ = repo["id"].(string)
		if createdID == "" {
			t.Fatalf("创建结果缺少 id: %v", repo)
		}
	})

	t.Run("重名创建返回 409", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos", adminTok,
			createBody("deploy-templates", "team/other")), http.StatusConflict, 40901)
	})

	t.Run("非法地址与用途返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos", adminTok,
			createBody("bad-url", "https://gitlab.example.com")), http.StatusBadRequest, 40001)
		body := createBody("bad-purpose", "team/repo")
		body["purpose"] = "unknown"
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos", adminTok, body), http.StatusBadRequest, 40001)
	})

	t.Run("列表不含 Token 字段", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/settings/gitlab/repos", adminTok, nil), http.StatusOK, 0)
		var repos []map[string]any
		if err := json.Unmarshal(env.Data, &repos); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		if len(repos) != 1 {
			t.Fatalf("应恰好 1 条仓库，实际 %d", len(repos))
		}
		if _, ok := repos[0]["token"]; ok {
			t.Fatalf("列表不应包含 token 字段")
		}
	})

	t.Run("更新留空 Token 沿用已保存值", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/gitlab/repos/"+createdID, adminTok,
			map[string]any{
				"name": "deploy-templates", "url": "https://gitlab.example.com/devops/deploy-templates.git",
				"default_branch": "master", "purpose": "template",
			}), http.StatusOK, 0)
		var repo map[string]any
		if err := json.Unmarshal(env.Data, &repo); err != nil {
			t.Fatalf("解析响应失败: %v", err)
		}
		if _, ok := repo["token"]; ok {
			t.Fatalf("更新响应不应包含 token 字段")
		}
		if repo["default_branch"] != "master" {
			t.Fatalf("default_branch 应更新为 master: %v", repo)
		}
	})

	t.Run("test 使用已保存配置验证连接", func(t *testing.T) {
		// 假 GitLab：/api/v4/user 返回 200 即连接成功
		gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v4/user" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":1,"username":"bot"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer gl.Close()
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/gitlab/repos/"+createdID, adminTok,
			map[string]any{"name": "deploy-templates", "url": gl.URL + "/devops/deploy-templates.git", "purpose": "template"}), http.StatusOK, 0)
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos/"+createdID+"/test", adminTok, nil), http.StatusOK, 0)
		var out map[string]any
		if err := json.Unmarshal(env.Data, &out); err != nil {
			t.Fatalf("解析响应失败: %v", err)
		}
		if out["ok"] != true {
			t.Fatalf("test 应成功: %v", out)
		}

		// 不可达地址：test 失败返回 400
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/gitlab/repos/"+createdID, adminTok,
			map[string]any{"name": "deploy-templates", "url": "http://127.0.0.1:1/team/repo.git", "purpose": "template"}), http.StatusOK, 0)
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos/"+createdID+"/test", adminTok, nil), http.StatusBadRequest, 40001)
	})

	t.Run("clone 用途 test 按 git 协议验证克隆权限", func(t *testing.T) {
		// 只读克隆 Token 场景：GET /user 403，但 info/refs 协商 200 → test 应成功；
		// 换到 Token 不可见的仓库（info/refs 403）→ test 应失败
		gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/devops/deploy-templates/info/refs" && r.URL.Query().Get("service") == "git-upload-pack" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("# service=git-upload-pack\n"))
				return
			}
			w.WriteHeader(http.StatusForbidden)
		}))
		defer gl.Close()
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/gitlab/repos/"+createdID, adminTok,
			map[string]any{"name": "deploy-templates", "url": gl.URL + "/devops/deploy-templates.git", "purpose": "clone"}), http.StatusOK, 0)
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos/"+createdID+"/test", adminTok, nil), http.StatusOK, 0)
		var out map[string]any
		if err := json.Unmarshal(env.Data, &out); err != nil {
			t.Fatalf("解析响应失败: %v", err)
		}
		if out["ok"] != true {
			t.Fatalf("clone 凭证 info/refs 200 时 test 应成功: %v", out)
		}

		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/gitlab/repos/"+createdID, adminTok,
			map[string]any{"name": "deploy-templates", "url": gl.URL + "/devops/other-repo.git", "purpose": "clone"}), http.StatusOK, 0)
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos/"+createdID+"/test", adminTok, nil), http.StatusBadRequest, 40001)
	})

	t.Run("删除后不可再查", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/settings/gitlab/repos/"+createdID, adminTok, nil), http.StatusOK, 0)
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/settings/gitlab/repos", adminTok, nil), http.StatusOK, 0)
		var repos []map[string]any
		if err := json.Unmarshal(env.Data, &repos); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		if len(repos) != 0 {
			t.Fatalf("删除后列表应为空，实际 %d 条", len(repos))
		}
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/settings/gitlab/repos/"+createdID, adminTok, nil), http.StatusNotFound, 40401)
	})

	t.Run("创建代码克隆凭证用途", func(t *testing.T) {
		body := createBody("code-clone", "https://gitlab.example.com/team/code-clone.git")
		body["purpose"] = "clone"
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos", adminTok, body), http.StatusCreated, 0)
		var repo map[string]any
		if err := json.Unmarshal(env.Data, &repo); err != nil {
			t.Fatalf("解析响应失败: %v", err)
		}
		if repo["purpose"] != "clone" {
			t.Fatalf("purpose 应为 clone: %v", repo)
		}
		id, _ := repo["id"].(string)
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/settings/gitlab/repos/"+id, adminTok, nil), http.StatusOK, 0)
	})
}
