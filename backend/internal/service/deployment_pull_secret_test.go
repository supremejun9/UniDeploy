package service

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
)

func TestRegistryPullSecretName(t *testing.T) {
	cases := map[string]string{
		"user-service": "unideploy-regcred-user-service",
		"My_App.1":     "unideploy-regcred-my-app-1",
	}
	for in, want := range cases {
		if got := registryPullSecretName(in); got != want {
			t.Fatalf("registryPullSecretName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRegistryDockerConfigJSON(t *testing.T) {
	cred := &model.RegistryCredential{Type: "harbor", RegistryURL: "https://harbor.example.com", Username: "robot", Secret: "token"}
	data, err := registryDockerConfigJSON(cred)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var cfg struct {
		Auths map[string]struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Auth     string `json:"auth"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	entry, ok := cfg.Auths["harbor.example.com"]
	if !ok {
		t.Fatalf("auths 应含 harbor.example.com: %s", data)
	}
	if entry.Username != "robot" || entry.Password != "token" {
		t.Fatalf("用户名/密码不符: %+v", entry)
	}
	if want := base64.StdEncoding.EncodeToString([]byte("robot:token")); entry.Auth != want {
		t.Fatalf("auth 应为 base64(user:pass)，got %s want %s", entry.Auth, want)
	}
}

func TestRegistryDockerConfigJSONDockerHub(t *testing.T) {
	cred := &model.RegistryCredential{Type: "dockerhub", Username: "u", Secret: "p"}
	data, err := registryDockerConfigJSON(cred)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !strings.Contains(string(data), `"docker.io"`) {
		t.Fatalf("dockerhub 凭证应映射到 docker.io: %s", data)
	}
}

func TestRegistryDockerConfigJSONMissingHost(t *testing.T) {
	if _, err := registryDockerConfigJSON(&model.RegistryCredential{Type: "harbor", RegistryURL: "://bad"}); err == nil {
		t.Fatal("无法识别仓库地址的凭证应报错")
	}
}

func TestRegistryDockerConfigJSONSWR(t *testing.T) {
	cred := &model.RegistryCredential{Type: model.CredentialTypeHuaweiCloudSWR, Region: "cn-north-4", Username: "ak", Secret: "sk"}
	data, err := registryDockerConfigJSON(cred)
	if err != nil {
		t.Fatalf("SWR 凭证应可构造: %v", err)
	}
	if !strings.Contains(string(data), `"swr.cn-north-4.myhuaweicloud.com"`) {
		t.Fatalf("SWR host 应按 Region 派生: %s", data)
	}
	// SWR 登录凭证须按官方规则派生：用户名 region@AK、密码 hex(HMAC(key=SK, msg=AK))，
	// 裸 AK/SK 直接作 docker 凭证会 401
	if !strings.Contains(string(data), `"cn-north-4@ak"`) || !strings.Contains(string(data), `"password":"`) {
		t.Fatalf("SWR 凭证应派生 region@AK 登录名: %s", data)
	}
	// Region 缺失时明确报错而非下发空 host 的 Secret
	if _, err := registryDockerConfigJSON(&model.RegistryCredential{Type: model.CredentialTypeHuaweiCloudSWR, Username: "ak", Secret: "sk"}); err == nil {
		t.Fatal("SWR 凭证缺 Region 应报错")
	}
	// 畸形 Region 在构造阶段拦截（发布模式的 Region 格式校验语义；开发模式
	// allowPrivateEndpoints 放行端点校验，测试临时切换以覆盖同一分支）
	registry.SetAllowPrivateEndpoints(false)
	defer registry.SetAllowPrivateEndpoints(true)
	if _, err := registryDockerConfigJSON(&model.RegistryCredential{Type: model.CredentialTypeHuaweiCloudSWR, Region: "evil.com:5000/#", Username: "ak", Secret: "sk"}); err == nil {
		t.Fatal("畸形 Region 应被既有格式校验拦截")
	}
}
