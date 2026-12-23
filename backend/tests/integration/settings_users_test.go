package integration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestNotificationSettings(t *testing.T) {
	server := newTestServer(t)

	// 清理残留设置，保证“默认未启用”断言成立
	if err := testDB.Table("system_settings").Where("key = ?", "notifications").Delete(nil).Error; err != nil {
		t.Fatalf("清理设置失败: %v", err)
	}

	t.Run("developer 无权访问设置", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/settings/notifications", developerTok, nil), http.StatusForbidden, 40301)
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/notifications", developerTok, map[string]any{
			"enabled": true,
		}), http.StatusForbidden, 40301)
	})

	var saved map[string]any

	t.Run("默认返回未启用的空配置", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/settings/notifications", adminTok, nil), http.StatusOK, 0)
		if err := json.Unmarshal(env.Data, &saved); err != nil {
			t.Fatalf("解析配置失败: %v", err)
		}
		if saved["enabled"] != false {
			t.Fatalf("默认 enabled 应为 false: %v", saved["enabled"])
		}
	})

	t.Run("启用通知但未配渠道返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/notifications", adminTok, map[string]any{
			"enabled": true,
		}), http.StatusBadRequest, 40001)
	})

	t.Run("保存钉钉配置并回显", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/notifications", adminTok, map[string]any{
			"enabled":              true,
			"dingtalk_webhook_url": "https://oapi.dingtalk.com/robot/send?access_token=abc",
			"dingtalk_secret":      "SEC123",
			"feishu_webhook_url":   "",
			"feishu_secret":        "",
		}), http.StatusOK, 0)
		if err := json.Unmarshal(env.Data, &saved); err != nil {
			t.Fatalf("解析保存结果失败: %v", err)
		}
		// 密钥不回显（安全设计）：仅返回 *_set 标记；Webhook URL 中的 token 回显为掩码
		if saved["enabled"] != true || saved["dingtalk_webhook_url"] != "https://oapi.dingtalk.com/robot/send?access_token=******" {
			t.Fatalf("保存结果不正确: %v", saved)
		}
		if saved["dingtalk_secret"] != "" || saved["dingtalk_secret_set"] != true {
			t.Fatalf("密钥应脱敏为空并以 dingtalk_secret_set 标记: %v", saved)
		}
		// 再查一次确认落库（密钥不回显，以 *_set 标记判断持久化）
		env2 := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/settings/notifications", adminTok, nil), http.StatusOK, 0)
		var again map[string]any
		if err := json.Unmarshal(env2.Data, &again); err != nil {
			t.Fatalf("解析查询结果失败: %v", err)
		}
		if again["dingtalk_secret_set"] != true {
			t.Fatalf("配置未持久化: %v", again)
		}
	})

	t.Run("非法 Webhook URL 返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/notifications", adminTok, map[string]any{
			"enabled":              true,
			"dingtalk_webhook_url": "not-a-url",
		}), http.StatusBadRequest, 40001)
	})

	t.Run("明文 http Webhook 返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/notifications", adminTok, map[string]any{
			"enabled":              true,
			"dingtalk_webhook_url": "http://oapi.dingtalk.com/robot/send?access_token=abc",
		}), http.StatusBadRequest, 40001)
	})
}

func TestUserManagement(t *testing.T) {
	server := newTestServer(t)

	opsToken, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a005", "ops3-user", model.RoleOps, 0)

	t.Run("非管理员访问用户列表返回 403", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/users", developerTok, nil), http.StatusForbidden, 40301)
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/users", opsToken, map[string]any{
			"username": "intruder", "role": "developer",
		}), http.StatusForbidden, 40301)
	})

	var invitedID string
	var initialPassword string

	t.Run("邀请用户生成初始密码", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/users", adminTok, map[string]any{
			"username": "zhangsan",
			"email":    "zhangsan@example.com",
			"role":     "developer",
		}), http.StatusCreated, 0)
		var resp struct {
			User struct {
				ID       string `json:"id"`
				Username string `json:"username"`
				Email    string `json:"email"`
				Role     string `json:"role"`
			} `json:"user"`
			InitialPassword string `json:"initial_password"`
		}
		if err := json.Unmarshal(env.Data, &resp); err != nil {
			t.Fatalf("解析邀请结果失败: %v", err)
		}
		invitedID = resp.User.ID
		initialPassword = resp.InitialPassword
		if resp.User.Username != "zhangsan" || resp.User.Role != "developer" || resp.User.Email != "zhangsan@example.com" {
			t.Fatalf("用户信息不正确: %+v", resp.User)
		}
		if len(initialPassword) < 8 {
			t.Fatalf("初始密码过短: %q", initialPassword)
		}
		// 初始密码可用于登录
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/login", "", map[string]any{
			"username": "zhangsan",
			"password": initialPassword,
		}), http.StatusOK, 0)
	})

	t.Run("重复用户名返回 409", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/users", adminTok, map[string]any{
			"username": "zhangsan", "role": "developer",
		}), http.StatusConflict, 40901)
	})

	t.Run("角色筛选列表", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/users?role=developer", adminTok, nil), http.StatusOK, 0)
		var users []struct {
			Username string `json:"username"`
			Role     string `json:"role"`
		}
		if err := json.Unmarshal(env.Data, &users); err != nil {
			t.Fatalf("解析用户列表失败: %v", err)
		}
		found := false
		for _, u := range users {
			if u.Username == "zhangsan" {
				found = true
			}
			if u.Role != "developer" {
				t.Fatalf("role 筛选失效: %v", users)
			}
		}
		if !found {
			t.Fatal("列表应包含 zhangsan")
		}
	})

	t.Run("修改角色", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/users/"+invitedID+"/roles", adminTok, map[string]any{
			"roles": []string{"ops"},
		}), http.StatusOK, 0)
		var roles []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(env.Data, &roles); err != nil {
			t.Fatalf("解析角色失败: %v", err)
		}
		if len(roles) != 1 || roles[0].Name != "ops" {
			t.Fatalf("角色应为 [ops]，实际 %+v", roles)
		}
		// 非法角色 400
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/users/"+invitedID+"/roles", adminTok, map[string]any{
			"roles": []string{"root"},
		}), http.StatusBadRequest, 40001)
	})

	t.Run("不能删除自己", func(t *testing.T) {
		// 以受邀 admin 身份尝试删除自己 → 400
		selfEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/users", adminTok, map[string]any{
			"username": "selfdel-user",
			"role":     "admin",
		}), http.StatusCreated, 0)
		var invited struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
			InitialPassword string `json:"initial_password"`
		}
		if err := json.Unmarshal(selfEnv.Data, &invited); err != nil {
			t.Fatalf("解析邀请结果失败: %v", err)
		}
		// 以被邀请用户自己的身份删除自己 → 400
		selfTok, _ := testJWT.Generate(invited.User.ID, "selfdel-user", model.RoleAdmin, 0)
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/users/"+invited.User.ID, selfTok, nil), http.StatusBadRequest, 40001)
	})

	t.Run("删除用户", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/users/"+invitedID, adminTok, nil), http.StatusOK, 0)
		// 删除后再改角色 → 404
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/users/"+invitedID+"/roles", adminTok, map[string]any{
			"roles": []string{"ops"},
		}), http.StatusNotFound, 40401)
		// 已删除用户无法登录
		env := doRequest(t, server, http.MethodPost, "/api/v1/login", "", map[string]any{
			"username": "zhangsan",
			"password": initialPassword,
		})
		if env.Code == http.StatusOK {
			t.Fatal("已删除用户不应能登录")
		}
	})
}
