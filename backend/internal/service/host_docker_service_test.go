package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/sshclient"
	"github.com/unideploy/unideploy/pkg/errx"
)

func isForbiddenErr(err error) bool {
	var ae *errx.AppError
	return errors.As(err, &ae) && ae.Code == 40301
}

func TestMatchesLegacyContainerPrefix(t *testing.T) {
	if !matchesLegacyContainerPrefix("order-api", "order-api") {
		t.Error("exact match should succeed")
	}
	if !matchesLegacyContainerPrefix("order-api-web-1", "order-api") {
		t.Error("hyphen suffix should succeed")
	}
	if !matchesLegacyContainerPrefix("order-api_worker_1", "order-api") {
		t.Error("underscore suffix should succeed")
	}
	if matchesLegacyContainerPrefix("order-api2", "order-api") {
		t.Error("prefix without delimiter must not match unrelated container")
	}
	if matchesLegacyContainerPrefix("billing-api", "order-api") {
		t.Error("different app name must not match")
	}
}

func TestVerifyContainerOwnershipUnit(t *testing.T) {
	svc := &HostDockerService{}
	app := &model.Application{ID: "app-1", Name: "order-api"}
	env := &model.Environment{ID: "env-1", Name: "host-uat", IsProduction: false}
	host := &model.DeployHost{ID: "host-1", Host: "10.0.0.1", Port: 22, Username: "deploy", AuthType: model.SSHAuthTypePassword, Password: "x"}

	cases := []struct {
		name       string
		inspectOut string
		container  string
		wantForbid bool
		wantNotFnd bool
	}{
		{"same app+env label", "app-1\tenv-1", "anything", false, false},
		{"prefixed same app+env label", "__UD_OWNER__=app-1\tenv-1", "anything", false, false},
		{"other app label", "app-2\tenv-1", "order-api", true, false},
		{"prefixed other app label", "__UD_OWNER__=app-2\tenv-1", "order-api", true, false},
		{"other env label", "app-1\tenv-2", "order-api", true, false},
		{"unlabeled matching prefix", "\t", "order-api-web-1", false, false},
		{"unlabeled other app", "\t", "billing-api", true, false},
		{"go template no value matching prefix", "__UD_OWNER__=<no value>\t<no value>", "order-api", false, false},
		{"go template no value other app", "__UD_OWNER__=<no value>\t<no value>", "billing-api", true, false},
		{"mock wrapper output matching prefix", "[mock-docker] inspect --format ...", "order-api", false, false},
		{"mock wrapper output other app", "[mock-docker] inspect --format ...", "billing-api", true, false},
		{"missing container", "__NOT_FOUND__", "order-api", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc.execFn = func(_ context.Context, _ sshclient.Config, _ string, _ io.Reader, onLine func(string)) error {
				if onLine != nil && tc.inspectOut != "" {
					onLine(tc.inspectOut)
				}
				return nil
			}
			err := svc.verifyContainerOwnership(context.Background(), app, env, host, tc.container, "order-api")
			if tc.wantForbid {
				if !isForbiddenErr(err) {
					t.Fatalf("expected 40301 forbidden, got %v", err)
				}
				return
			}
			if tc.wantNotFnd {
				var ae *errx.AppError
				if !errors.As(err, &ae) || ae.Code != 40401 {
					t.Fatalf("expected 40401 not found, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestHostDockerContainerOwnershipAndProdGuard(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()

	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	hostRepo := repository.NewDeployHostRepository(db)
	pipeRepo := repository.NewPipelineRepository(db)

	suffix := uuid.NewString()[:8]
	appA := &model.Application{Name: "host-app-a-" + suffix}
	if err := db.Create(appA).Error; err != nil {
		t.Fatalf("create appA: %v", err)
	}
	appB := &model.Application{Name: "host-app-b-" + suffix}
	if err := db.Create(appB).Error; err != nil {
		t.Fatalf("create appB: %v", err)
	}

	uatEnv := &model.Environment{
		Name:         "host-uat-" + suffix,
		EnvType:      model.EnvTypeHost,
		HostTags:     model.StringList{"uat-" + suffix},
		IsProduction: false,
	}
	if err := db.Create(uatEnv).Error; err != nil {
		t.Fatalf("create uatEnv: %v", err)
	}
	prodEnv := &model.Environment{
		Name:         "host-prod-" + suffix,
		EnvType:      model.EnvTypeHost,
		HostTags:     model.StringList{"prod-" + suffix},
		IsProduction: true,
	}
	if err := db.Create(prodEnv).Error; err != nil {
		t.Fatalf("create prodEnv: %v", err)
	}

	uatHost := &model.DeployHost{
		Name:     "uat-node-" + suffix,
		Host:     "10.10.1.10",
		Port:     22,
		Username: "deploy",
		AuthType: model.SSHAuthTypePassword,
		Password: "secret",
		Tags:     model.StringList{"uat-" + suffix},
	}
	if err := hostRepo.Create(ctx, uatHost); err != nil {
		t.Fatalf("create uatHost: %v", err)
	}
	prodHost := &model.DeployHost{
		Name:       "prod-node-" + suffix,
		Host:       "10.10.2.10",
		Port:       22,
		Username:   "deploy",
		AuthType:   model.SSHAuthTypePassword,
		Password:   "secret",
		KnownHosts: "10.10.2.10 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockKeyForTest",
		Tags:       model.StringList{"prod-" + suffix},
	}
	if err := hostRepo.Create(ctx, prodHost); err != nil {
		t.Fatalf("create prodHost: %v", err)
	}

	svc := NewHostDockerService(appRepo, envRepo, hostRepo, pipeRepo)

	var lastRequireKnownHosts bool
	inspectReply := ""
	svc.execFn = func(ctx context.Context, cfg sshclient.Config, command string, stdin io.Reader, onLine func(string)) error {
		lastRequireKnownHosts = cfg.RequireKnownHosts
		if strings.HasPrefix(command, "docker inspect") {
			if onLine != nil && inspectReply != "" {
				onLine(inspectReply)
			}
			return nil
		}
		if strings.HasPrefix(command, "docker logs") && onLine != nil {
			onLine("2026-12-21T10:00:00Z ok")
		}
		return nil
	}

	// 1. 容器带其他应用的 unideploy.app_id 标签 → 拒绝跨应用读取日志与重启
	inspectReply = appB.ID + "\t" + uatEnv.ID
	_, _, err := svc.GetContainerLogs(ctx, appA.ID, uatEnv.ID, uatHost.ID, "host-app-b-"+suffix, 100)
	if !isForbiddenErr(err) {
		t.Fatalf("cross-app labeled container logs should be forbidden, got: %v", err)
	}
	if err := svc.RestartContainer(ctx, appA.ID, uatEnv.ID, uatHost.ID, "host-app-b-"+suffix); !isForbiddenErr(err) {
		t.Fatalf("cross-app labeled container restart should be forbidden, got: %v", err)
	}

	// 2. 容器带本应用的 unideploy.app_id 标签 → 允许，且非生产环境不强制 known_hosts
	inspectReply = appA.ID + "\t" + uatEnv.ID
	logs, isProd, err := svc.GetContainerLogs(ctx, appA.ID, uatEnv.ID, uatHost.ID, "custom-name", 50)
	if err != nil {
		t.Fatalf("owned labeled container logs failed: %v", err)
	}
	if isProd || !strings.Contains(logs, "ok") || lastRequireKnownHosts {
		t.Fatalf("unexpected uat logs result: isProd=%v requireKH=%v logs=%q", isProd, lastRequireKnownHosts, logs)
	}

	// 3. 存量无标签容器：命中应用名前缀允许，不命中其他应用名拒绝
	inspectReply = "\t"
	if _, _, err := svc.GetContainerLogs(ctx, appA.ID, uatEnv.ID, uatHost.ID, appA.Name+"-web-1", 50); err != nil {
		t.Fatalf("legacy unlabeled container with matching prefix should be allowed: %v", err)
	}
	if err := svc.RestartContainer(ctx, appA.ID, uatEnv.ID, uatHost.ID, "other-service"); !isForbiddenErr(err) {
		t.Fatalf("legacy unlabeled container for other app must be forbidden, got: %v", err)
	}

	// 3b. Go template 输出 <no value> 或 SSH 包装器非标签回显时不得误判为跨应用，仍回退前缀严格校验
	inspectReply = "__UD_OWNER__=<no value>\t<no value>"
	if _, _, err := svc.GetContainerLogs(ctx, appA.ID, uatEnv.ID, uatHost.ID, appA.Name, 50); err != nil {
		t.Fatalf("<no value> template output for owned container should fall back to prefix check: %v", err)
	}
	inspectReply = "[mock-docker] inspect --format ..."
	if _, _, err := svc.GetContainerLogs(ctx, appA.ID, uatEnv.ID, uatHost.ID, appA.Name, 50); err != nil {
		t.Fatalf("non-label wrapper output for owned container should fall back to prefix check: %v", err)
	}
	if err := svc.RestartContainer(ctx, appA.ID, uatEnv.ID, uatHost.ID, "other-service"); !isForbiddenErr(err) {
		t.Fatalf("non-label wrapper output for other app must still be forbidden, got: %v", err)
	}

	// 4. 生产环境默认禁止容器日志/重启（POD_PROD_OPERATIONS_ENABLED=false）
	inspectReply = appA.ID + "\t" + prodEnv.ID
	if _, _, err := svc.GetContainerLogs(ctx, appA.ID, prodEnv.ID, prodHost.ID, appA.Name, 50); !isForbiddenErr(err) {
		t.Fatalf("prod container logs must be blocked when prodOpsEnabled=false, got: %v", err)
	}
	if err := svc.RestartContainer(ctx, appA.ID, prodEnv.ID, prodHost.ID, appA.Name); !isForbiddenErr(err) {
		t.Fatalf("prod container restart must be blocked when prodOpsEnabled=false, got: %v", err)
	}

	// 5. 开启 prodOpsEnabled 后允许生产操作，且强制 RequireKnownHosts=true
	svc.SetProdOperationsEnabled(true)
	if err := svc.RestartContainer(ctx, appA.ID, prodEnv.ID, prodHost.ID, appA.Name); err != nil {
		t.Fatalf("prod container restart with prodOpsEnabled=true failed: %v", err)
	}
	if !lastRequireKnownHosts {
		t.Error("prod host SSH execution must enforce RequireKnownHosts=true")
	}
}
