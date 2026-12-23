package integration

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestRoleManagement(t *testing.T) {
	server := newTestServer(t)

	t.Run("内置角色已 seed 且不可修改删除", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/roles", adminTok, nil), http.StatusOK, 0)
		var roles []struct {
			Name        string   `json:"name"`
			IsSystem    bool     `json:"is_system"`
			Permissions []string `json:"permissions"`
		}
		if err := json.Unmarshal(env.Data, &roles); err != nil {
			t.Fatalf("解析角色列表失败: %v", err)
		}
		var adminRole *struct {
			Name        string   `json:"name"`
			IsSystem    bool     `json:"is_system"`
			Permissions []string `json:"permissions"`
		}
		count := 0
		for i := range roles {
			if roles[i].IsSystem {
				count++
			}
			if roles[i].Name == "admin" {
				adminRole = &roles[i]
			}
		}
		if count < 3 || adminRole == nil {
			t.Fatalf("应有 3 个内置角色: %+v", roles)
		}
		if len(adminRole.Permissions) < 10 {
			t.Fatalf("admin 角色应有全部权限: %v", adminRole.Permissions)
		}
		// 找 admin 角色 ID
		envAll := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/roles", adminTok, nil), http.StatusOK, 0)
		var all []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		_ = json.Unmarshal(envAll.Data, &all)
		for _, r := range all {
			if r.Name == "admin" {
				requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/roles/"+r.ID, adminTok, nil), http.StatusBadRequest, 40001)
			}
		}
	})

	var roleID string

	t.Run("创建自定义角色", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/roles", adminTok, map[string]any{
			"name":        "release-manager",
			"description": "发布经理",
			"permissions": []string{
				"applications:view", "applications:create", "applications:edit",
				"deployments:view", "deployments:create", "deployments:rollback",
				"approvals:view", "approvals:approve",
			},
		}), http.StatusCreated, 0)
		var role struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(env.Data, &role); err != nil {
			t.Fatalf("解析角色失败: %v", err)
		}
		roleID = role.ID
	})

	t.Run("非法权限标识返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/roles", adminTok, map[string]any{
			"name": "bad-role", "permissions": []string{"not:a:perm"},
		}), http.StatusBadRequest, 40001)
	})

	t.Run("分配角色后权限立即生效", func(t *testing.T) {
		// 邀请用户并分配自定义角色
		invite := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/users", adminTok, map[string]any{
			"username": "rm-user", "role": "developer",
		}), http.StatusCreated, 0)
		var invited struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
			InitialPassword string `json:"initial_password"`
		}
		_ = json.Unmarshal(invite.Data, &invited)

		// 分配角色（含 users:view）
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/roles", adminTok, map[string]any{
			"name":        "user-viewer",
			"permissions": []string{"users:view"},
		}), http.StatusCreated, 0)
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/users/"+invited.User.ID+"/roles", adminTok, map[string]any{
			"roles": []string{"user-viewer"},
		}), http.StatusOK, 0)

		// 用该用户登录并访问 /users（需要 users:view；token 经 Set-Cookie 下发）
		w := doRequest(t, server, http.MethodPost, "/api/v1/login", "", map[string]any{
			"username": "rm-user", "password": invited.InitialPassword,
		})
		requireEnvelope(t, w, http.StatusOK, 0)
		loginToken := sessionTokenOf(t, w)
		if loginToken == "" {
			t.Fatal("登录未下发会话 Cookie")
		}
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/users", loginToken, nil), http.StatusOK, 0)
		// 无 users:manage → 邀请用户仍 403
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/users", loginToken, map[string]any{
			"username": "another", "role": "developer",
		}), http.StatusForbidden, 40301)
	})

	t.Run("删除无引用的自定义角色", func(t *testing.T) {
		// user-viewer 已被分配 → 删除应 409；release-manager 未分配 → 成功
		envAll := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/roles", adminTok, nil), http.StatusOK, 0)
		var all []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		_ = json.Unmarshal(envAll.Data, &all)
		for _, r := range all {
			if r.Name == "user-viewer" {
				requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/roles/"+r.ID, adminTok, nil), http.StatusConflict, 40901)
			}
			if r.ID == roleID {
				requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/roles/"+r.ID, adminTok, nil), http.StatusOK, 0)
			}
		}
	})
}

func TestRoleChangesVisibleAcrossReplicas(t *testing.T) {
	first := newTestServer(t)
	second := newTestServer(t)
	user := model.User{Username: "role-replica-user", Role: model.RoleDeveloper}
	if err := testDB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	token, err := testJWT.Generate(user.ID, user.Username, user.Role, 0)
	if err != nil {
		t.Fatal(err)
	}
	role := model.Role{Name: "role-replica-viewer", Permissions: model.StringList{model.PermUsersView}}
	if err := testDB.Create(&role).Error; err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/users/" + user.ID
	requireEnvelope(t, doRequest(t, first, http.MethodGet, "/api/v1/users", token, nil), http.StatusForbidden, 40301)
	requireEnvelope(t, doRequest(t, second, http.MethodGet, "/api/v1/users", token, nil), http.StatusForbidden, 40301)
	requireEnvelope(t, doRequest(t, first, http.MethodPut, path+"/roles", adminTok, map[string]any{
		"roles": []string{role.Name, model.RoleDeveloper},
	}), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, second, http.MethodGet, "/api/v1/users", token, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, first, http.MethodPut, "/api/v1/roles/"+role.ID, adminTok, map[string]any{
		"name":        role.Name,
		"permissions": []string{model.PermApplicationsView},
	}), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, second, http.MethodGet, "/api/v1/users", token, nil), http.StatusForbidden, 40301)
	requireEnvelope(t, doRequest(t, first, http.MethodPut, path+"/roles", adminTok, map[string]any{
		"roles": []string{model.RoleDeveloper},
	}), http.StatusOK, 0)
	var links []model.UserRole
	if err := testDB.Preload("Role").Find(&links, "user_id = ?", user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].Role == nil || links[0].Role.Name != model.RoleDeveloper {
		t.Fatalf("单角色更新必须替换显式分配，实际 %+v", links)
	}
	requireEnvelope(t, doRequest(t, first, http.MethodDelete, "/api/v1/roles/"+role.ID, adminTok, nil), http.StatusOK, 0)
}

func TestArtifactRepository(t *testing.T) {
	server := newTestServer(t)

	var repoID string

	t.Run("创建制品仓库", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/artifact-repositories", adminTok, map[string]any{
			"name":        "release-packages",
			"description": "发布制品",
		}), http.StatusCreated, 0)
		var repo struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(env.Data, &repo); err != nil {
			t.Fatalf("解析仓库失败: %v", err)
		}
		repoID = repo.ID
		// 重复名称 409
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/artifact-repositories", adminTok, map[string]any{
			"name": "release-packages",
		}), http.StatusConflict, 40901)
	})

	t.Run("上传制品", func(t *testing.T) {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		_ = writer.WriteField("version", "v1.0.0")
		part, err := writer.CreateFormFile("file", "app-v1.0.0.tar.gz")
		if err != nil {
			t.Fatalf("构造表单失败: %v", err)
		}
		_, _ = part.Write([]byte(strings.Repeat("artifact-bytes-", 100)))
		_ = writer.Close()

		req, err := http.NewRequest(http.MethodPost, "/api/v1/artifact-repositories/"+repoID+"/artifacts", &body)
		if err != nil {
			t.Fatalf("构造请求失败: %v", err)
		}
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+adminTok)
		w := doRawRequest(t, server, req)
		env := requireEnvelope(t, w, http.StatusCreated, 0)
		var artifact struct {
			ID       string `json:"id"`
			FileName string `json:"file_name"`
			Size     int64  `json:"size"`
			SHA256   string `json:"sha256"`
		}
		if err := json.Unmarshal(env.Data, &artifact); err != nil {
			t.Fatalf("解析制品失败: %v", err)
		}
		if artifact.FileName != "app-v1.0.0.tar.gz" || artifact.Size <= 0 || len(artifact.SHA256) != 64 {
			t.Fatalf("制品元数据不正确: %+v", artifact)
		}
	})

	t.Run("制品列表与搜索", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/artifact-repositories/"+repoID+"/artifacts?search=v1.0.0", developerTok, nil), http.StatusOK, 0)
		var page struct {
			Items []struct {
				FileName string `json:"file_name"`
				Version  string `json:"version"`
			} `json:"items"`
			Total int64 `json:"total"`
		}
		if err := json.Unmarshal(env.Data, &page); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		if len(page.Items) != 1 || page.Items[0].Version != "v1.0.0" {
			t.Fatalf("搜索结果不正确: %+v", page)
		}
	})

	t.Run("下载制品内容一致", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/artifact-repositories/"+repoID+"/artifacts", developerTok, nil), http.StatusOK, 0)
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(env.Data, &page); err != nil || len(page.Items) == 0 {
			t.Fatalf("列表为空")
		}
		raw := doRawRequest(t, server, mustAuthedRequest(t, http.MethodGet, "/api/v1/artifacts/"+page.Items[0].ID+"/download", developerTok))
		if raw.Code != http.StatusOK {
			t.Fatalf("下载应返回 200，实际 %d", raw.Code)
		}
		if !strings.Contains(raw.Body.String(), "artifact-bytes-") {
			t.Fatalf("下载内容不正确")
		}
	})

	t.Run("删除制品与仓库", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/artifact-repositories/"+repoID+"/artifacts", developerTok, nil), http.StatusOK, 0)
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		_ = json.Unmarshal(env.Data, &page)
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/artifacts/"+page.Items[0].ID, adminTok, nil), http.StatusOK, 0)
		// 再下载 → 404
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/artifacts/"+page.Items[0].ID+"/download", developerTok, nil), http.StatusNotFound, 40401)
		// 删除仓库
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/artifact-repositories/"+repoID, adminTok, nil), http.StatusOK, 0)
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/artifact-repositories/"+repoID+"/artifacts", developerTok, nil), http.StatusNotFound, 40401)
	})
}

func TestLDAPConfigSettings(t *testing.T) {
	server := newTestServer(t)

	t.Run("保存未启用的 LDAP 配置（不做连接校验）", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/ldap", adminTok, map[string]any{
			"enabled": false,
			"host":    "ldap.example.com",
			"port":    389,
			"base_dn": "dc=example,dc=com",
		}), http.StatusOK, 0)
		var cfg struct {
			Enabled bool   `json:"enabled"`
			Host    string `json:"host"`
			Port    int    `json:"port"`
		}
		if err := json.Unmarshal(env.Data, &cfg); err != nil {
			t.Fatalf("解析配置失败: %v", err)
		}
		if cfg.Host != "ldap.example.com" || cfg.Port != 389 {
			t.Fatalf("配置不正确: %+v", cfg)
		}
	})

	t.Run("未启用时同步与列表返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/ldap/sync", adminTok, nil), http.StatusBadRequest, 40001)
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/settings/ldap/users", adminTok, nil), http.StatusBadRequest, 40001)
	})
}

// mustAuthedRequest 构造带 JWT 的请求
func mustAuthedRequest(t *testing.T, method, path string, token string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, path, nil)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}
