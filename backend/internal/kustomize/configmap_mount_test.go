package kustomize

import (
	"strings"
	"testing"
)

func TestUpsertConfigFileMountPathValidationAndClearPreserve(t *testing.T) {
	files, _, err := BuildGreenfieldManifests(GreenfieldInput{
		Header: HeaderMeta{
			EnvName:   "dev",
			AppName:   "cfg-app",
			Namespace: "dev-ns",
		},
		WorkloadName:    "cfg-app",
		TargetContainer: "cfg-app",
		InitialImage:    "harbor.local/team/cfg-app:v1",
		Replicas:        1,
		ServicePort:     8080,
		CreateService:   true,
	})
	if err != nil {
		t.Fatalf("BuildGreenfieldManifests: %v", err)
	}

	// 1. 非法 mountPath 应全部被拒绝
	for _, bad := range []string{"etc/cfg", "/etc/../secret", "/", "/etc\\cfg", "/etc/\x00cfg"} {
		if _, _, _, err := UpsertConfigFile(files, ConfigFileUpsertRequest{
			Header:          HeaderMeta{EnvName: "dev", AppName: "cfg-app", Namespace: "dev-ns"},
			WorkloadKind:    "Deployment",
			WorkloadName:    "cfg-app",
			TargetContainer: "cfg-app",
			Name:            "app.yaml",
			Content:         "k: v\n",
			MountPath:       bad,
		}); err == nil {
			t.Fatalf("expected invalid mountPath %q to be rejected", bad)
		}
	}

	// 2. 正常写入带 mountPath + asEnvFrom
	updated, _, _, err := UpsertConfigFile(files, ConfigFileUpsertRequest{
		Header:          HeaderMeta{EnvName: "dev", AppName: "cfg-app", Namespace: "dev-ns"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "cfg-app",
		TargetContainer: "cfg-app",
		Name:            "app.yaml",
		Content:         "k: v1\n",
		MountPath:       "/etc/cfg-app/",
		AsEnvFrom:       true,
	})
	if err != nil {
		t.Fatalf("initial UpsertConfigFile: %v", err)
	}
	for k, v := range updated {
		files[k] = v
	}
	listed, err := ListConfigFiles(files)
	if err != nil || len(listed) != 1 || listed[0].MountPath != "/etc/cfg-app" || !listed[0].AsEnvFrom {
		t.Fatalf("expected cleaned mountPath=/etc/cfg-app and asEnvFrom=true, got %+v err=%v", listed, err)
	}

	// 3. 仅更新文件内容（未传 MountPath/AsEnvFrom 且 ClearMount=false）必须保留既有挂载配置
	updated2, _, _, err := UpsertConfigFile(files, ConfigFileUpsertRequest{
		Header:          HeaderMeta{EnvName: "dev", AppName: "cfg-app", Namespace: "dev-ns"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "cfg-app",
		TargetContainer: "cfg-app",
		Name:            "app.yaml",
		Content:         "k: v2\n",
	})
	if err != nil {
		t.Fatalf("content-only UpsertConfigFile: %v", err)
	}
	for k, v := range updated2 {
		files[k] = v
	}
	listed, err = ListConfigFiles(files)
	if err != nil || len(listed) != 1 || listed[0].MountPath != "/etc/cfg-app" || !listed[0].AsEnvFrom || !strings.Contains(listed[0].Content, "v2") {
		t.Fatalf("content-only update must preserve mount config, got %+v err=%v", listed, err)
	}

	// 4. 显式 ClearMount=true 应清空既有 volumeMount 与 envFrom
	updated3, rendered3, _, err := UpsertConfigFile(files, ConfigFileUpsertRequest{
		Header:          HeaderMeta{EnvName: "dev", AppName: "cfg-app", Namespace: "dev-ns"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "cfg-app",
		TargetContainer: "cfg-app",
		Name:            "app.yaml",
		Content:         "k: v3\n",
		ClearMount:      true,
	})
	if err != nil {
		t.Fatalf("clear-mount UpsertConfigFile: %v", err)
	}
	for k, v := range updated3 {
		files[k] = v
	}
	listed, err = ListConfigFiles(files)
	if err != nil || len(listed) != 1 || listed[0].MountPath != "" || listed[0].AsEnvFrom {
		t.Fatalf("ClearMount=true must clear mountPath and asEnvFrom, got %+v err=%v", listed, err)
	}
	dep := rendered3.PrimaryDeployment("cfg-app")
	if dep != nil && len(dep.Spec.Template.Spec.Volumes) > 0 {
		t.Fatalf("expected app-configs volume removed after ClearMount, got %+v", dep.Spec.Template.Spec.Volumes)
	}
}
