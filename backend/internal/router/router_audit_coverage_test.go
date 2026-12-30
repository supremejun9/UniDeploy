package router

import (
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/dashboard"
	"github.com/unideploy/unideploy/internal/handler"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/pkg/jwtx"
)

// TestRouterFullAuditCoverageAndV2RouteContracts 验证完整路由表（含全部可选子模块与 Webhook 路由）
// 100% 通过 middleware.ValidateAuditCoverage（0 脱审路由），且新增/下线路由严格对齐 v2.0 契约。
func TestRouterFullAuditCoverageAndV2RouteContracts(t *testing.T) {
	cfg := &config.Config{
		Server: config.ServerConfig{
			Mode:        gin.TestMode,
			DocsEnabled: true,
		},
		ArgoCD: config.ArgoCDConfig{
			WebhookToken: "webhook-token",
		},
		Jenkins: config.JenkinsConfig{
			URL: "http://jenkins.local:8080",
		},
		GitHook: config.GitHookConfig{
			Secret: "git-hook-secret",
		},
	}
	jwtMgr := jwtx.NewManager("unit-test-secret-32-bytes-minimum!!", "unideploy", time.Hour)
	h := Handlers{
		Auth:             &handler.AuthHandler{},
		Application:      &handler.ApplicationHandler{},
		User:             &handler.UserHandler{},
		Environment:      &handler.EnvironmentHandler{},
		Deployment:       &handler.DeploymentHandler{},
		Webhook:          &handler.WebhookHandler{},
		Pipeline:         &handler.PipelineHandler{},
		PipelineApproval: &handler.PipelineApprovalHandler{},
		PipelineSSH:      &handler.PipelineSSHHandler{},
		Dashboard:        &dashboard.Handler{},
		Approval:         &handler.ApprovalHandler{},
		Setting:          &handler.SettingHandler{},
		Role:             &handler.RoleHandler{},
		LDAP:             &handler.LDAPHandler{},
		Artifact:         &handler.ArtifactHandler{},
		Credential:       &handler.CredentialHandler{},
		Pod:              &handler.PodHandler{},
		Audit:            &handler.AuditHandler{},
		Token:            &handler.TokenHandler{},
		SSE:              &handler.SSEHandler{},
		Takeover:         &handler.TakeoverHandler{},
		GitLabRepo:       &handler.GitLabRepoHandler{},
		BuildCredential:  &handler.BuildCredentialHandler{},
		BaseImage:        &handler.BaseImageHandler{},
		BuildTemplate:    &handler.BuildTemplateHandler{},
		DeployHost:       &handler.DeployHostHandler{},
		PipelineTemplate: &handler.PipelineTemplateHandler{},
		HostDocker:       &handler.HostDockerHandler{},
		ProjectGroup:     &handler.ProjectGroupHandler{},
		AppConfigSecret:  &handler.ApplicationConfigSecretHandler{},
		ReleaseTrain:     &handler.ReleaseTrainHandler{},
	}

	r := New(cfg, h, jwtMgr)
	routes := r.Routes()

	if missing := middleware.ValidateAuditCoverage(routes); len(missing) != 0 {
		t.Fatalf("expected 0 missing audit routes across full router, got %d: %v", len(missing), missing)
	}

	registered := make(map[string]bool, len(routes))
	for _, rt := range routes {
		registered[rt.Method+" "+rt.Path] = true
	}

	for _, mustExist := range []string{
		http.MethodPost + " /api/v1/applications/:id/restart",
		http.MethodPost + " /api/v1/applications/:id/scale",
		http.MethodDelete + " /api/v1/applications/:id/environments/:envId",
		http.MethodGet + " /api/v1/applications/:id/permissions",
		http.MethodPut + " /api/v1/applications/:id/gitops/sync-policy",
		http.MethodDelete + " /api/v1/applications/:id/pods/:namespace/:name",
		http.MethodGet + " /api/v1/project-groups",
		http.MethodPost + " /api/v1/project-groups",
		http.MethodPut + " /api/v1/project-groups/:id",
		http.MethodDelete + " /api/v1/project-groups/:id",
		http.MethodGet + " /api/v1/project-groups/:id/members",
		http.MethodPost + " /api/v1/project-groups/:id/members",
		http.MethodDelete + " /api/v1/project-groups/:id/members/:userId",
		http.MethodGet + " /api/v1/deployments/:id/promote-preview",
		http.MethodGet + " /api/v1/deployments/:id/rollback-preview",
		http.MethodGet + " /api/v1/credentials/:id/references",
		http.MethodPost + " /api/v1/credentials/:id/repush-pull-secrets",
		http.MethodGet + " /api/v1/settings/gitlab/repos/:id/references",
		http.MethodGet + " /api/v1/settings/build-credentials/:id/references",
		http.MethodGet + " /api/v1/settings/expiring-credentials",
		http.MethodPost + " /api/v1/settings/notifications/test",
		// Batch 3 routes
		http.MethodGet + " /api/v1/applications/:id/config-files",
		http.MethodPut + " /api/v1/applications/:id/config-files",
		http.MethodDelete + " /api/v1/applications/:id/config-files/:name",
		http.MethodGet + " /api/v1/applications/:id/secrets",
		http.MethodPost + " /api/v1/applications/:id/secrets",
		http.MethodPut + " /api/v1/applications/:id/secrets/:secretId",
		http.MethodDelete + " /api/v1/applications/:id/secrets/:secretId",
		http.MethodPost + " /api/v1/applications/:id/secrets/:secretId/sync",
		http.MethodPost + " /api/v1/applications/:id/cronjobs/trigger",
		http.MethodGet + " /api/v1/deployments/:id/diagnosis",
		http.MethodPost + " /api/v1/deployments/:id/canary/promote",
		http.MethodPost + " /api/v1/deployments/:id/canary/abort",
		http.MethodGet + " /api/v1/release-trains",
		http.MethodPost + " /api/v1/release-trains",
		http.MethodGet + " /api/v1/release-trains/:id",
		http.MethodDelete + " /api/v1/release-trains/:id",
		http.MethodPost + " /api/v1/release-trains/:id/start",
		http.MethodPost + " /api/v1/release-trains/:id/pause",
		http.MethodPost + " /api/v1/release-trains/:id/advance",
		http.MethodPost + " /api/v1/release-trains/:id/rollback",
		http.MethodPost + " /api/v1/webhooks/gitops",
		http.MethodGet + " /api/v1/settings/security-scanners",
		http.MethodPut + " /api/v1/settings/security-scanners",
		http.MethodPost + " /api/v1/settings/security-scanners/test",
		http.MethodGet + " /api/v1/settings/security-scanners-summary",
		http.MethodGet + " /api/v1/pipeline-run-nodes/:id/sarif",
	} {
		if !registered[mustExist] {
			t.Errorf("expected v2.0 route %q to be registered", mustExist)
		}
	}

	for _, mustBeRemoved := range []string{
		http.MethodPost + " /api/v1/applications/:id/graduate",
		http.MethodPost + " /api/v1/settings/gitlab/repos/:id/sync-templates",
		http.MethodPost + " /api/v1/pods/:namespace/:name/network-test",
	} {
		if registered[mustBeRemoved] {
			t.Errorf("expected legacy v1 route %q to be removed", mustBeRemoved)
		}
	}
}
