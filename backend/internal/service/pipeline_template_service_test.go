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
