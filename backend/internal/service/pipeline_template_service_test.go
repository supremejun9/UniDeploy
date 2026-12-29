package service

import (
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestBuiltinPipelineTemplatesAreValid(t *testing.T) {
	seeds := builtinPipelineTemplates()
	if len(seeds) < 4 {
		t.Fatalf("expected at least 4 builtin templates, got %d", len(seeds))
	}
	for _, tmpl := range seeds {
		if _, err := validateTemplateNodes(tmpl.Nodes); err != nil {
			t.Errorf("builtin template %q failed validation: %v", tmpl.Name, err)
		}
	}
}

func TestValidateTemplateNodesRejectsSecretsAndCycles(t *testing.T) {
	_, err := validateTemplateNodes([]model.PipelineTemplateNode{
		{
			NodeName: "ssh-1",
			NodeType: model.NodeTypeSSHDeploy,
			Config:   model.JSONMap{"password": "plain-secret"},
		},
	})
	if err == nil {
		t.Error("template containing plaintext password must be rejected")
	}

	_, err = validateTemplateNodes([]model.PipelineTemplateNode{
		{NodeName: "a", NodeType: model.NodeTypeShell, DependsOn: []string{"b"}},
		{NodeName: "b", NodeType: model.NodeTypeShell, DependsOn: []string{"a"}},
	})
	if err == nil {
		t.Error("cyclic template DAG must be rejected")
	}
}

func TestRenderAndSanitizeTemplateNodeConfig(t *testing.T) {
	rendered := renderTemplateNodeConfig(
		model.NodeTypeSSHDeploy,
		model.JSONMap{
			"container_name": "${APP_NAME}",
			"image":          "${IMAGE_REF}",
		},
		"billing-api",
		"host-prod",
		[]string{"host-uuid-1"},
	)
	if rendered["container_name"] != "billing-api" {
		t.Errorf("container_name = %v, want billing-api", rendered["container_name"])
	}
	hostIDs, ok := rendered["host_ids"].([]string)
	if !ok || len(hostIDs) != 1 || hostIDs[0] != "host-uuid-1" {
		t.Errorf("expected single matching host auto-selected, got %#v", rendered["host_ids"])
	}

	sanitized := sanitizeNodeConfigForTemplate(
		model.NodeTypeSSHDeploy,
		model.JSONMap{
			"host_ids":       []string{"host-uuid-1"},
			"password":       "topsecret",
			"container_name": "billing-api",
			"ports":          "8080:80",
		},
		"billing-api",
		"host-prod",
	)
	if sanitized["password"] != "" {
		t.Errorf("password should be stripped, got %v", sanitized["password"])
	}
	if _, exists := sanitized["host_ids"]; exists {
		t.Error("host_ids should be removed when saving as reusable template")
	}
	if sanitized["container_name"] != "${APP_NAME}" {
		t.Errorf("container_name should be templatized to ${APP_NAME}, got %v", sanitized["container_name"])
	}
}

func TestValidateTemplateEnvCompatibility(t *testing.T) {
	k8sEnv := &model.Environment{ID: "e1", Name: "uat", EnvType: model.EnvTypeGitOps, IsActive: true}
	hostEnv := &model.Environment{ID: "e2", Name: "host-uat", EnvType: model.EnvTypeHost, IsActive: true}
	inactiveEnv := &model.Environment{ID: "e3", Name: "old", EnvType: model.EnvTypeGitOps, IsActive: false}

	hostTmpl := &model.PipelineTemplate{TargetEnvType: model.PipelineTemplateTargetHost}
	k8sTmpl := &model.PipelineTemplate{TargetEnvType: model.PipelineTemplateTargetGitOps}
	anyTmpl := &model.PipelineTemplate{TargetEnvType: model.PipelineTemplateTargetAny}

	if err := validateTemplateEnvCompatibility(hostTmpl, k8sEnv); err == nil {
		t.Fatal("host template must reject k8s env")
	}
	if err := validateTemplateEnvCompatibility(k8sTmpl, hostEnv); err == nil {
		t.Fatal("k8s template must reject host env")
	}
	if err := validateTemplateEnvCompatibility(k8sTmpl, inactiveEnv); err == nil {
		t.Fatal("inactive env must be rejected")
	}
	if err := validateTemplateEnvCompatibility(k8sTmpl, k8sEnv); err != nil {
		t.Fatalf("k8s template on k8s env failed: %v", err)
	}
	if err := validateTemplateEnvCompatibility(anyTmpl, hostEnv); err != nil {
		t.Fatalf("any template on host env failed: %v", err)
	}
}

func TestClassifyBatchTargetStatus(t *testing.T) {
	tmpl := &model.PipelineTemplate{ID: "t-1", Version: 2}
	t1, t2 := "t-1", "t-2"
	v1, v2 := 1, 2

	cases := []struct {
		name     string
		pipe     *model.Pipeline
		nodes    int
		wantStat string
		wantRec  bool
	}{
		{"nil pipeline", nil, 0, BatchTargetStatusUnconfigured, true},
		{"empty canvas", &model.Pipeline{ID: "p0"}, 0, BatchTargetStatusUnconfigured, true},
		{"same template older version", &model.Pipeline{ID: "p1", SourceTemplateID: &t1, SourceTemplateVersion: &v1}, 3, BatchTargetStatusUpgradeable, true},
		{"same template latest version", &model.Pipeline{ID: "p2", SourceTemplateID: &t1, SourceTemplateVersion: &v2}, 3, BatchTargetStatusUpToDate, false},
		{"other template", &model.Pipeline{ID: "p3", SourceTemplateID: &t2, SourceTemplateVersion: &v1}, 3, BatchTargetStatusOtherTemplate, false},
		{"handcrafted custom pipeline", &model.Pipeline{ID: "p4"}, 4, BatchTargetStatusCustom, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stat, rec := classifyBatchTargetStatus(tc.pipe, tc.nodes, tmpl)
			if stat != tc.wantStat || rec != tc.wantRec {
				t.Fatalf("got (%q, %v), want (%q, %v)", stat, rec, tc.wantStat, tc.wantRec)
			}
		})
	}
}

func TestMergePreservedNodeConfig(t *testing.T) {
	renderedBuild := model.JSONMap{
		"source":           "upstream",
		"dockerfile":       "Dockerfile",
		"image_tag":        "",
		"resource_profile": "small",
	}
	existingBuild := model.JSONMap{
		"dockerfile":       "services/kyc/Dockerfile",
		"build_args":       "ENV=uat",
		"base_image":       "harbor.local/base/jdk:17",
		"resource_profile": "large",
	}
	merged := mergePreservedNodeConfig(model.NodeTypeBuildKit, renderedBuild, existingBuild)
	if merged["dockerfile"] != "services/kyc/Dockerfile" {
		t.Fatalf("expected dockerfile preserved, got %v", merged["dockerfile"])
	}
	if merged["build_args"] != "ENV=uat" {
		t.Fatalf("expected build_args preserved, got %v", merged["build_args"])
	}
	if merged["base_image"] != "harbor.local/base/jdk:17" {
		t.Fatalf("expected base_image preserved, got %v", merged["base_image"])
	}
	if merged["source"] != "upstream" {
		t.Fatalf("expected template field source kept, got %v", merged["source"])
	}

	// notify 节点：模板未配置 webhook 时保留应用原有 webhook；模板配置了统一 webhook 时使用模板值
	notifyKept := mergePreservedNodeConfig(
		model.NodeTypeNotify,
		model.JSONMap{"webhook_url": "", "message": "new msg"},
		model.JSONMap{"webhook_url": "https://hook.local/app"},
	)
	if notifyKept["webhook_url"] != "https://hook.local/app" || notifyKept["message"] != "new msg" {
		t.Fatalf("unexpected notify merge (empty template webhook): %+v", notifyKept)
	}
	notifyOverride := mergePreservedNodeConfig(
		model.NodeTypeNotify,
		model.JSONMap{"webhook_url": "https://hook.local/global", "message": "new msg"},
		model.JSONMap{"webhook_url": "https://hook.local/app"},
	)
	if notifyOverride["webhook_url"] != "https://hook.local/global" {
		t.Fatalf("unexpected notify merge (explicit template webhook): %+v", notifyOverride)
	}
}
