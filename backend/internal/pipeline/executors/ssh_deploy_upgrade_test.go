package executors

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/sshclient"
)

func TestSSHDeployUpgradeDockerRunParamsAndRegistryLogin(t *testing.T) {
	cfg := validSSHConfig()
	cfg["restart_policy"] = "unless-stopped"
	cfg["network"] = "app-net"
	cfg["volumes"] = "/data/app:/app/data:rw\n/etc/localtime:/etc/localtime:ro"
	cfg["env_vars"] = "SPRING_PROFILES_ACTIVE=prod\nAPP_VERSION=${TAG}"

	parsed, err := parseSSHConfig(cfg, map[string]string{"TAG": "v2.0"})
	if err != nil {
		t.Fatalf("parseSSHConfig failed: %v", err)
	}
	parsed.registryAuth = &RegistryAuthInfo{
		RegistryHost: "https://harbor.local/team",
		Username:     "robot$ci",
		Password:     "p@ss'word",
	}

	cmd := remoteCommand(parsed)
	for _, want := range []string{
		"trap 'docker logout 'harbor.local' >/dev/null 2>&1 || true' EXIT",
		"docker login --username 'robot$ci' --password-stdin 'harbor.local'",
		"--restart 'unless-stopped'",
		"--network 'app-net'",
		"-v '/data/app:/app/data:rw'",
		"-v '/etc/localtime:/etc/localtime:ro'",
		"-e 'SPRING_PROFILES_ACTIVE=prod'",
		"-e 'APP_VERSION=v2.0'",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("remoteCommand missing %q\nfull:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "p@ss'word") {
		t.Error("registry password must be base64-encoded for stdin, not raw in command")
	}
}

func TestSSHDeployUpgradeValidationRejectsInjection(t *testing.T) {
	badCases := []struct{ field, value string }{
		{"restart_policy", "always; reboot"},
		{"network", "net && id"},
		{"volumes", "/data/../etc:/etc"},
		{"volumes", "/a:/b; rm -rf /"},
		{"env_vars", "BAD-KEY=1"},
		{"env_vars", "MISSING_EQUALS"},
	}
	for _, tc := range badCases {
		cfg := validSSHConfig()
		cfg[tc.field] = tc.value
		if _, err := parseSSHConfig(cfg, nil); err == nil {
			t.Errorf("%s=%q should be rejected", tc.field, tc.value)
		}
	}
}

func TestSSHDeployComposeMode(t *testing.T) {
	cfg := validSSHConfig()
	cfg["deploy_mode"] = SSHDeployModeDockerCompose
	cfg["compose_source"] = SSHComposeSourceInline
	cfg["compose_content"] = "services:\n  web:\n    image: ${IMAGE_REF}\n"
	cfg["project_name"] = "order-prod"
	cfg["service_name"] = "web"
	cfg["image"] = "${IMAGE_REF}"
	cfg["env_vars"] = "PORT=8080"

	parsed, err := parseSSHConfig(cfg, map[string]string{"IMAGE_REF": "harbor.local/dist/order:v3"})
	if err != nil {
		t.Fatalf("compose parse failed: %v", err)
	}
	cmd := remoteCommand(parsed)
	for _, want := range []string{
		"/opt/unideploy/order-prod/docker-compose.yml",
		"/opt/unideploy/order-prod/.env",
		"docker compose -p 'order-prod'",
		"pull 'web'",
		"up -d --no-deps 'web'",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("compose command missing %q\nfull:\n%s", want, cmd)
		}
	}
}

func TestImageMatchesRegistryHost(t *testing.T) {
	if !imageMatchesRegistryHost("harbor.local/team/app:v1", "https://harbor.local") {
		t.Error("expected host match")
	}
	if !imageMatchesRegistryHost("swr.cn-north-4.myhuaweicloud.com/ns/app:1", "swr.cn-north-4.myhuaweicloud.com/ns") {
		t.Error("expected SWR host match")
	}
	if imageMatchesRegistryHost("docker.io/library/nginx:alpine", "https://harbor.local") {
		t.Error("different registry host should not match")
	}
}

func TestSSHDeployDirectModeExecution(t *testing.T) {
	cfg := validSSHConfig()
	cfg["transport"] = SSHTransportDirect
	cfg["image"] = "${IMAGE_REF}"

	var executedCmd string
	var executedHost string
	e := NewSSHDeployExecutor(nil, testSSHImage)
	e.SetRegistryLookup(func(ctx context.Context, appID, envID string) (*RegistryAuthInfo, error) {
		return &RegistryAuthInfo{
			RegistryHost: "https://harbor.local",
			Username:     "ci",
			Password:     "secret123",
		}, nil
	})
	e.directExec = func(ctx context.Context, c sshclient.Config, command string, onLine func(string)) error {
		executedHost = c.Host
		executedCmd = command
		onLine("Pulling image...")
		return nil
	}

	tc, outputs := sshTaskContext(cfg)
	tc.ApplicationID = "app-1"
	tc.EnvironmentID = "env-1"
	tc.Variables = map[string]string{"IMAGE_REF": "harbor.local/team/svc:v1"}

	if err := e.Execute(context.Background(), tc); err != nil {
		t.Fatalf("direct execute failed: %v", err)
	}
	if executedHost != "192.168.1.10" {
		t.Errorf("executedHost = %q, want 192.168.1.10", executedHost)
	}
	if !strings.Contains(executedCmd, "docker login") {
		t.Errorf("expected automatic docker login in command: %s", executedCmd)
	}
	if !strings.Contains(executedCmd, "--label 'unideploy.app_id=app-1'") || !strings.Contains(executedCmd, "--label 'unideploy.env_id=env-1'") {
		t.Errorf("expected unideploy app/env ownership labels in docker run command: %s", executedCmd)
	}
	if (*outputs)["DEPLOY_STATUS"] != "success" || (*outputs)["DEPLOY_IMAGE"] != "harbor.local/team/svc:v1" {
		t.Errorf("unexpected outputs: %+v", *outputs)
	}

	// 验证失败路径正常上抛错误
	e.directExec = func(ctx context.Context, c sshclient.Config, command string, onLine func(string)) error {
		return errors.New("exit status 1")
	}
	if err := e.Execute(context.Background(), tc); err == nil {
		t.Error("expected error on direct exec failure")
	}
}

func TestDeployHostMatchesEnvTags(t *testing.T) {
	h := model.DeployHost{Tags: model.StringList{"prod", "edge-bj"}}
	if !h.MatchesEnvTags(nil) {
		t.Error("empty env tags should match all hosts")
	}
	if !h.MatchesEnvTags([]string{"edge-bj", "edge-sh"}) {
		t.Error("overlapping tag should match")
	}
	if h.MatchesEnvTags([]string{"test"}) {
		t.Error("disjoint tags must not match")
	}
}
