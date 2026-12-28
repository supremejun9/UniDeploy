package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// 纯函数组：Git URL 凭证改写
func TestRewriteGitURL(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"https形式", "https://gitlab.example.com/team/app.git", "https://oauth2:tok@gitlab.example.com/team/app.git"},
		{"scp形式", "git@gitlab.example.com:team/app.git", "https://oauth2:tok@gitlab.example.com/team/app.git"},
		{"无scheme", "gitlab.example.com/team/app", "https://oauth2:tok@gitlab.example.com/team/app"},
		{"已有https后缀", "https://gitlab.example.com/team/app", "https://oauth2:tok@gitlab.example.com/team/app"},
		{"内网http保留scheme", "http://192.168.1.10:8080/team/app.git", "http://oauth2:tok@192.168.1.10:8080/team/app.git"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rewriteGitURL(tc.raw, "tok")
			if err != nil {
				t.Fatalf("改写失败: %v", err)
			}
			if got != tc.want {
				t.Fatalf("期望 %s，实际 %s", tc.want, got)
			}
		})
	}
	if _, err := rewriteGitURL("", "tok"); err == nil {
		t.Fatal("空地址应报错")
	}
}

// 纯函数组：镜像仓库 host/项目提取与镜像引用拼接
func TestRegistryURLHostAndImageReference(t *testing.T) {
	if got := registryURLHost("https://Harbor.Example.com/project/"); got != "harbor.example.com" {
		t.Fatalf("host 提取不符: %s", got)
	}
	if got := registryURLHost("harbor.example.com"); got != "harbor.example.com" {
		t.Fatalf("无 scheme host 提取不符: %s", got)
	}
	if got := registryURLProject("https://host.dev/dist"); got != "dist" {
		t.Fatalf("路径段项目推导不符: %s", got)
	}
	if got := registryURLProject("https://host.dev/a/b"); got != "a" {
		t.Fatalf("多段路径应取首段: %s", got)
	}
	if got := registryURLProject("harbor.example.com"); got != "" {
		t.Fatalf("无路径段应为空: %s", got)
	}
	// project 由调用方解析（环境构建配置优先，回退应用级 registry_project）
	app := &model.Application{Name: "My Service!"}
	if got := imageReference("harbor.example.com", "team-a", app, "v1.2"); got != "harbor.example.com/team-a/my-service:v1.2" {
		t.Fatalf("显式 project 引用不符: %s", got)
	}
	app2 := &model.Application{Name: "svc"}
	if got := imageReference("reg.io", "", app2, "latest"); got != "reg.io/svc:latest" {
		t.Fatalf("空 project 应省略: %s", got)
	}
	// registry_project 为空时从 registry_url 路径段推导（unideploy 场景）
	app3 := &model.Application{Name: "unideploy"}
	if got := imageReference("zh-harbor.dev.bitv-ex.com", registryURLProject("https://zh-harbor.dev.bitv-ex.com/dist"), app3, "latest"); got != "zh-harbor.dev.bitv-ex.com/dist/unideploy:latest" {
		t.Fatalf("URL 路径段推导 project 引用不符: %s", got)
	}

	// tag 清洗：合法字符保留，非法字符折叠 '-'，空回退 latest
	for _, tt := range []struct{ in, want string }{
		{"v1.2.3", "v1.2.3"},
		{"release_01-beta", "release_01-beta"},
		{"feature/x", "feature-x"},
		{"  ", "latest"},
		{"", "latest"},
		{"---", "latest"},
	} {
		if got := sanitizeImageTag(tt.in); got != tt.want {
			t.Fatalf("sanitizeImageTag(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// 触发成功路径：GitLab 接入匹配 → 凭证 Secret×2 与 Job 创建 → ExternalRef=Job 名
func TestNativeProviderTriggerBuild(t *testing.T) {
	db := testServiceDB(t)
	app := &model.Application{
		Name:            "native-app",
		GitRepo:         "https://gitlab.example.com/team/native-app.git",
		DockerfilePath:  "/Dockerfile",
		RegistryType:    model.CredentialTypeHarbor,
		RegistryURL:     "https://harbor.example.com",
		RegistryProject: "team-a",
		CreatedBy:       "ut",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(app) })
	cred := &model.RegistryCredential{
		Name:        fmt.Sprintf("ut-cred-%d", time.Now().UnixNano()),
		Type:        model.CredentialTypeHarbor,
		Username:    "harbor-user",
		Secret:      "harbor-pass",
		RegistryURL: "https://harbor.example.com",
	}
	if err := db.Create(cred).Error; err != nil {
		t.Fatalf("创建凭证失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(cred) })
	app.RegistryCredentialID = cred.ID
	if err := db.Save(app).Error; err != nil {
		t.Fatalf("回填应用凭证引用失败: %v", err)
	}
	repo := &model.GitLabRepo{
		Name:    fmt.Sprintf("ut-gl-%d", time.Now().UnixNano()),
		URL:     "https://gitlab.example.com",
		Purpose: model.GitLabRepoPurposeClone,
	}
	repo.Token = "glpat-token"
	if err := db.Create(repo).Error; err != nil {
		t.Fatalf("创建 GitLab 接入失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(repo) })

	cs := fake.NewSimpleClientset()
	p := NewNativeProvider(
		native.NewClientWithClientset("", cs),
		repository.NewApplicationRepository(db),
		repository.NewRegistryCredentialRepository(db),
		repository.NewGitLabRepoRepository(db),
		NativeProviderConfig{},
	)
	pipeline := &model.Pipeline{ID: "pipeline-uuid-1", ApplicationID: app.ID, Provider: model.PipelineProviderNative}

	result, err := p.TriggerBuild(context.Background(), pipeline, "550e8400-e29b-41d4-a716-446655440000", model.ParamMap{"BRANCH": "main"}, "")
	if err != nil {
		t.Fatalf("触发失败: %v", err)
	}
	if result.ExternalRef == "" || !strings.HasPrefix(result.ExternalRef, "build-") {
		t.Fatalf("ExternalRef 应为 Job 名: %+v", result)
	}
	if result.BuildID != 0 {
		t.Fatal("native 引擎不应有数字构建号")
	}

	ns := native.DefaultNamespace
	// Job：标签与镜像引用
	job, err := cs.BatchV1().Jobs(ns).Get(context.Background(), result.ExternalRef, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Job 未创建: %v", err)
	}
	if job.Labels[native.LabelRunID] != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatal("Job 缺少 run-id 标签")
	}
	main := job.Spec.Template.Spec.Containers[0]
	foundImage := false
	for _, a := range main.Args {
		if strings.Contains(a, "name=harbor.example.com/team-a/native-app:latest,push=true") {
			foundImage = true
		}
	}
	if !foundImage {
		t.Fatalf("推送镜像引用不符: %v", main.Args)
	}

	// Secret×2：git 凭证含改写后的 URL，registry 为 dockerconfigjson 类型
	secrets, err := cs.CoreV1().Secrets(ns).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("列出 Secret 失败: %v", err)
	}
	kinds := map[string]corev1.SecretType{}
	for _, s := range secrets.Items {
		kinds[string(s.Type)] = s.Type
		if s.Type == corev1.SecretTypeOpaque {
			gitURL := string(s.Data["GIT_URL"])
			if !strings.Contains(gitURL, "oauth2:glpat-token@gitlab.example.com") {
				t.Fatalf("GIT_URL 应含凭证重写: %s", gitURL)
			}
			if strings.Contains(gitURL, "GIT_URL=") {
				t.Fatal("GIT_URL 不应被 base64 双重编码")
			}
		}
		if s.Type == corev1.SecretTypeDockerConfigJson {
			cfgText := string(s.Data[".dockerconfigjson"])
			if !strings.Contains(cfgText, "harbor-user") || !strings.Contains(cfgText, "harbor.example.com") {
				t.Fatalf("dockerconfigjson 内容不符: %s", cfgText)
			}
		}
	}
	if kinds["Opaque"] == "" || kinds[string(corev1.SecretTypeDockerConfigJson)] == "" {
		t.Fatalf("应创建 git 与 registry 两类 Secret: %v", kinds)
	}

	t.Run("镜像预留先于资源提交且不改 Git ref", func(t *testing.T) {
		ctx := context.Background()
		params := model.ParamMap{"TAG": "v1", "BRANCH": "main"}
		const requested = "harbor.example.com/team-a/native-app:v1"
		const reserved = requested + "-3"
		const nodeRunID = "833f23ab-ec56-43e9-beb4-ccaac2879874"
		failure := errors.New("reservation unavailable")
		testClient := fake.NewSimpleClientset()
		p.client = native.NewClientWithClientset("", testClient)
		if _, err := p.TriggerDAGBuild(ctx, pipeline, nodeRunID, params, "", func(string) (string, error) {
			return "", failure
		}); !errors.Is(err, failure) || len(testClient.Actions()) != 0 {
			t.Fatalf("预留失败应透传且不提交 K8s 请求，err=%v，actions=%d", err, len(testClient.Actions()))
		}
		result, err := p.TriggerDAGBuild(ctx, pipeline, nodeRunID, params, "", func(ref string) (string, error) {
			if ref != requested || len(testClient.Actions()) != 0 {
				t.Fatalf("预留时的候选镜像或提交顺序不符：ref=%q，actions=%d", ref, len(testClient.Actions()))
			}
			return reserved, nil
		})
		if err != nil || result.ImageRef != reserved || params["TAG"] != "v1" {
			t.Fatalf("最终镜像引用或原始参数不符：result=%+v，err=%v，TAG=%q", result, err, params["TAG"])
		}
		job, err := testClient.BatchV1().Jobs(ns).Get(ctx, result.ExternalRef, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		pod := job.Spec.Template.Spec
		if !strings.Contains(strings.Join(pod.Containers[0].Args, " "), "name="+reserved+",push=true") {
			t.Fatal("构建 Job 未推送预留的镜像引用")
		}
		for _, env := range pod.InitContainers[0].Env {
			if env.Name == "GIT_REF" && env.Value == "v1" {
				return
			}
		}
		t.Fatal("源码仍应使用原 Git ref v1")
	})
}

// ResolveGitURL：git_clone 节点与 native 构建同源的克隆地址解析。
// 正常路径（GitLab 接入匹配 → token 重写）与无仓库/未接入的拒绝分支
func TestNativeProviderResolveGitURL(t *testing.T) {
	db := testServiceDB(t)
	app := &model.Application{
		Name:           "clone-app",
		GitRepo:        "https://gitlab.example.com/team/clone-app.git",
		DockerfilePath: "/Dockerfile",
		RegistryURL:    "https://harbor.example.com",
		CreatedBy:      "ut",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(app) })
	repo := &model.GitLabRepo{
		Name:    fmt.Sprintf("ut-gl-clone-%d", time.Now().UnixNano()),
		URL:     "https://gitlab.example.com",
		Purpose: model.GitLabRepoPurposeClone,
	}
	repo.Token = "glpat-token"
	if err := db.Create(repo).Error; err != nil {
		t.Fatalf("创建 GitLab 接入失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(repo) })

	p := NewNativeProvider(
		native.NewClientWithClientset("", fake.NewSimpleClientset()),
		repository.NewApplicationRepository(db),
		nil,
		repository.NewGitLabRepoRepository(db),
		NativeProviderConfig{},
	)
	pipeline := &model.Pipeline{ID: "pipeline-uuid-1", ApplicationID: app.ID, Provider: model.PipelineProviderDAG}

	gitURL, err := p.ResolveGitURL(context.Background(), pipeline)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !strings.Contains(gitURL, "oauth2:glpat-token@gitlab.example.com") {
		t.Errorf("URL 应含 token 重写: %s", gitURL)
	}

	// 未配置仓库 → 拒绝
	if err := db.Model(app).Update("git_repo", " ").Error; err != nil {
		t.Fatalf("更新应用失败: %v", err)
	}
	noRepo := &model.Pipeline{ID: "pipeline-uuid-2", ApplicationID: app.ID, Provider: model.PipelineProviderDAG}
	if _, err := p.ResolveGitURL(context.Background(), noRepo); err == nil || !strings.Contains(err.Error(), "Git 仓库") {
		t.Errorf("应用无仓库应报错, got %v", err)
	}

	// GitLab 未接入的 host → 拒绝
	if err := db.Model(app).Update("git_repo", "https://github.com/team/x.git").Error; err != nil {
		t.Fatalf("更新应用失败: %v", err)
	}
	if _, err := p.ResolveGitURL(context.Background(), noRepo); err == nil {
		t.Error("未接入 host 应拒绝")
	}
}

// GitLab 未接入的仓库触发前拒绝（MVP 决策：明确报错不静默），且不产生任何资源
func TestNativeProviderRejectsUnmatchedGitHost(t *testing.T) {
	db := testServiceDB(t)
	app := &model.Application{
		Name:                 "orphan-app",
		GitRepo:              "https://github.com/team/orphan.git",
		DockerfilePath:       "/Dockerfile",
		RegistryURL:          "https://harbor.example.com",
		RegistryCredentialID: "cred-x",
		CreatedBy:            "ut",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(app) })

	cs := fake.NewSimpleClientset()
	p := NewNativeProvider(
		native.NewClientWithClientset("", cs),
		repository.NewApplicationRepository(db),
		repository.NewRegistryCredentialRepository(db),
		repository.NewGitLabRepoRepository(db),
		NativeProviderConfig{},
	)
	_, err := p.TriggerBuild(context.Background(), &model.Pipeline{ApplicationID: app.ID}, "run-1", nil, "")
	if err == nil {
		t.Fatal("未接入仓库应被拒绝")
	}
	if _, ok := err.(*errx.AppError); !ok {
		t.Fatalf("应返回平台错误类型: %T", err)
	}
	if secrets, _ := cs.CoreV1().Secrets(native.DefaultNamespace).List(context.Background(), metav1.ListOptions{}); len(secrets.Items) != 0 {
		t.Fatal("拒绝触发不应创建 Secret")
	}
}

// 纯函数组：构建凭证 → deps Secret Data 与挂载清单
func TestDependencySpecs(t *testing.T) {
	data, mounts, err := dependencySpecs([]model.BuildCredential{
		{ID: "id-maven", Type: model.BuildCredentialTypeMavenSettings, Secret: "<settings>mvn</settings>"},
		{ID: "id-npm", Type: model.BuildCredentialTypeNpmrc, Secret: "//npm.example.com/:_authToken=npm-tok"},
		{ID: "id-git", Type: model.BuildCredentialTypeGitToken, Secret: "glpat-dep", Host: "GitLab.Example.com/"},
	})
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if string(data["settings.xml"]) != "<settings>mvn</settings>" {
		t.Fatalf("maven 明文应原样进 Secret: %q", data["settings.xml"])
	}
	if string(data[".npmrc"]) != "//npm.example.com/:_authToken=npm-tok" {
		t.Fatalf("npmrc 明文应原样进 Secret: %q", data[".npmrc"])
	}
	gitcfg := string(data[".gitconfig"])
	if !strings.Contains(gitcfg, "insteadOf = https://gitlab.example.com/") {
		t.Fatalf(".gitconfig 应含规范化 host 的 insteadOf 规则: %q", gitcfg)
	}
	if !strings.Contains(gitcfg, "oauth2:glpat-dep@gitlab.example.com") {
		t.Fatalf(".gitconfig 应含带令牌的改写目标 URL: %q", gitcfg)
	}
	wantMounts := map[string]string{
		"settings.xml": "/home/user/.m2/settings.xml",
		".npmrc":       "/home/user/.npmrc",
		".gitconfig":   "/home/user/.gitconfig",
	}
	if len(mounts) != 3 {
		t.Fatalf("应生成 3 条挂载，实际 %d", len(mounts))
	}
	for _, m := range mounts {
		if wantMounts[m.Key] != m.MountPath {
			t.Errorf("挂载映射不符: %s -> %s，期望 %s", m.Key, m.MountPath, wantMounts[m.Key])
		}
	}

	// 同类型重复绑定拒绝（同名 key 互相覆盖）
	if _, _, err := dependencySpecs([]model.BuildCredential{
		{ID: "a", Type: model.BuildCredentialTypeNpmrc, Secret: "1"},
		{ID: "b", Type: model.BuildCredentialTypeNpmrc, Secret: "2"},
	}); err == nil {
		t.Fatal("同类型重复绑定应被拒绝")
	}
	// 未知类型拒绝（防御：建凭证入口已卡，渲染层兜底）
	if _, _, err := dependencySpecs([]model.BuildCredential{{ID: "a", Type: "weird", Secret: "1"}}); err == nil {
		t.Fatal("未知类型应被拒绝")
	}

	// 非法 Host 的存量 git_token 凭证渲染端跳过（不生成 insteadOf 注入面），其余凭证不受影响
	data2, mounts2, err := dependencySpecs([]model.BuildCredential{
		{ID: "id-bad", Type: model.BuildCredentialTypeGitToken, Secret: "tok", Host: "evil.com\n\tfsmonitor = !id"},
		{ID: "id-ok", Type: model.BuildCredentialTypeNpmrc, Secret: "registry=x"},
	})
	if err != nil {
		t.Fatalf("含非法 Host 凭证不应整体失败: %v", err)
	}
	if _, ok := data2[".gitconfig"]; ok {
		t.Fatal("非法 Host 凭证不应生成 .gitconfig")
	}
	if string(data2[".npmrc"]) != "registry=x" || len(mounts2) != 1 {
		t.Fatalf("合法凭证应正常渲染: %v %v", data2, mounts2)
	}
}

// 纯函数组：build_credential_ids 串解析与缺失比对
func TestSplitAndMissingIDs(t *testing.T) {
	got := splitIDs(" a , ,b,a ")
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("去重去空不符: %v", got)
	}
	missing := missingIDs([]string{"a", "b", "c"}, []model.BuildCredential{{ID: "a"}, {ID: "c"}})
	if len(missing) != 1 || missing[0] != "b" {
		t.Fatalf("缺失比对不符: %v", missing)
	}
}

// 集成：流水线绑定构建凭证 + base_image 时，deps Secret 创建、Job 挂载与
// BUILD_BASE_IMAGE 注入齐全；未绑定路径不受影响（TestNativeProviderTriggerBuild）
func TestNativeProviderDependencyCredentials(t *testing.T) {
	db := testServiceDB(t)
	app := &model.Application{
		Name:            "dep-app",
		GitRepo:         "https://gitlab.example.com/team/dep-app.git",
		DockerfilePath:  "/Dockerfile",
		RegistryType:    model.CredentialTypeHarbor,
		RegistryURL:     "https://harbor.example.com",
		RegistryProject: "team-a",
		CreatedBy:       "ut",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(app) })
	cred := &model.RegistryCredential{
		Name:        fmt.Sprintf("ut-cred-%d", time.Now().UnixNano()),
		Type:        model.CredentialTypeHarbor,
		Username:    "harbor-user",
		Secret:      "harbor-pass",
		RegistryURL: "https://harbor.example.com",
	}
	if err := db.Create(cred).Error; err != nil {
		t.Fatalf("创建凭证失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(cred) })
	app.RegistryCredentialID = cred.ID
	if err := db.Save(app).Error; err != nil {
		t.Fatalf("回填应用凭证引用失败: %v", err)
	}
	repo := &model.GitLabRepo{
		Name:    fmt.Sprintf("ut-gl-dep-%d", time.Now().UnixNano()),
		URL:     "https://gitlab.example.com",
		Purpose: model.GitLabRepoPurposeClone,
	}
	repo.Token = "glpat-token"
	if err := db.Create(repo).Error; err != nil {
		t.Fatalf("创建 GitLab 接入失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(repo) })

	maven := &model.BuildCredential{
		Name:   fmt.Sprintf("ut-mvn-%d", time.Now().UnixNano()),
		Type:   model.BuildCredentialTypeMavenSettings,
		Secret: "<settings>dep-mvn</settings>",
	}
	if err := db.Create(maven).Error; err != nil {
		t.Fatalf("创建 Maven 凭证失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(maven) })
	gitCred := &model.BuildCredential{
		Name:   fmt.Sprintf("ut-git-%d", time.Now().UnixNano()),
		Type:   model.BuildCredentialTypeGitToken,
		Secret: "glpat-dep",
		Host:   "https://gitlab.example.com/",
	}
	if err := db.Create(gitCred).Error; err != nil {
		t.Fatalf("创建 Git 凭证失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(gitCred) })

	cs := fake.NewSimpleClientset()
	p := NewNativeProvider(
		native.NewClientWithClientset("", cs),
		repository.NewApplicationRepository(db),
		repository.NewRegistryCredentialRepository(db),
		repository.NewGitLabRepoRepository(db),
		NativeProviderConfig{},
	)
	p.SetBuildCredentials(repository.NewBuildCredentialRepository(db))
	pipeline := &model.Pipeline{
		ID:            "pipeline-uuid-dep",
		ApplicationID: app.ID,
		Provider:      model.PipelineProviderNative,
		NativeConfig: model.ParamMap{
			"base_image":           " harbor.example.com/base/jdk:17 ",
			"build_credential_ids": maven.ID + ", " + gitCred.ID,
		},
	}
	result, err := p.TriggerBuild(context.Background(), pipeline, "660e8400-e29b-41d4-a716-446655440000", model.ParamMap{"BRANCH": "main"}, "")
	if err != nil {
		t.Fatalf("触发失败: %v", err)
	}

	ns := native.DefaultNamespace
	// deps Secret：名随 job、run 标签齐、Data 为解密明文、git_token 已拼接 insteadOf
	depSecretName := result.ExternalRef + "-deps"
	depSecret, err := cs.CoreV1().Secrets(ns).Get(context.Background(), depSecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("deps Secret 未创建: %v", err)
	}
	if depSecret.Labels[native.LabelRunID] != "660e8400-e29b-41d4-a716-446655440000" {
		t.Fatal("deps Secret 缺少 run-id 标签（终态回收按此定位）")
	}
	if string(depSecret.Data["settings.xml"]) != "<settings>dep-mvn</settings>" {
		t.Fatalf("settings.xml 内容不符: %q", depSecret.Data["settings.xml"])
	}
	gitcfg := string(depSecret.Data[".gitconfig"])
	if !strings.Contains(gitcfg, "insteadOf = https://gitlab.example.com/") || !strings.Contains(gitcfg, "oauth2:glpat-dep@gitlab.example.com") {
		t.Fatalf(".gitconfig 内容不符: %q", gitcfg)
	}

	// Job：BUILD_BASE_IMAGE 注入与 SubPath 挂载
	job, err := cs.BatchV1().Jobs(ns).Get(context.Background(), result.ExternalRef, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Job 未创建: %v", err)
	}
	main := job.Spec.Template.Spec.Containers[0]
	foundBase := false
	for _, a := range main.Args {
		if a == "--opt=build-arg:BUILD_BASE_IMAGE=harbor.example.com/base/jdk:17" {
			foundBase = true
		}
	}
	if !foundBase {
		t.Fatalf("未注入 BUILD_BASE_IMAGE: %v", main.Args)
	}
	mounts := map[string]corev1.VolumeMount{}
	for _, m := range main.VolumeMounts {
		if m.Name == "dependency-config" {
			mounts[m.MountPath] = m
		}
	}
	if len(mounts) != 2 {
		t.Fatalf("应挂载 2 条依赖配置，实际 %d", len(mounts))
	}
	if m := mounts["/home/user/.m2/settings.xml"]; m.SubPath != "settings.xml" || !m.ReadOnly {
		t.Fatalf("settings.xml 挂载不符: %+v", m)
	}
	if m := mounts["/home/user/.gitconfig"]; m.SubPath != ".gitconfig" || !m.ReadOnly {
		t.Fatalf(".gitconfig 挂载不符: %+v", m)
	}
}

// 集成：绑定的凭证已被删除时触发前拒绝，且不产生任何资源
func TestNativeProviderRejectsMissingBuildCredentials(t *testing.T) {
	db := testServiceDB(t)
	app := &model.Application{
		Name:                 "ghost-cred-app",
		GitRepo:              "https://gitlab.example.com/team/ghost.git",
		DockerfilePath:       "/Dockerfile",
		RegistryURL:          "https://harbor.example.com",
		RegistryCredentialID: "cred-x",
		CreatedBy:            "ut",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(app) })
	cred := &model.RegistryCredential{
		Name:        fmt.Sprintf("ut-cred-%d", time.Now().UnixNano()),
		Type:        model.CredentialTypeHarbor,
		Username:    "harbor-user",
		Secret:      "harbor-pass",
		RegistryURL: "https://harbor.example.com",
	}
	if err := db.Create(cred).Error; err != nil {
		t.Fatalf("创建凭证失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(cred) })
	app.RegistryCredentialID = cred.ID
	if err := db.Save(app).Error; err != nil {
		t.Fatalf("回填应用凭证引用失败: %v", err)
	}
	repo := &model.GitLabRepo{
		Name:    fmt.Sprintf("ut-gl-ghost-%d", time.Now().UnixNano()),
		URL:     "https://gitlab.example.com",
		Purpose: model.GitLabRepoPurposeClone,
	}
	repo.Token = "glpat-token"
	if err := db.Create(repo).Error; err != nil {
		t.Fatalf("创建 GitLab 接入失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(repo) })

	cs := fake.NewSimpleClientset()
	p := NewNativeProvider(
		native.NewClientWithClientset("", cs),
		repository.NewApplicationRepository(db),
		repository.NewRegistryCredentialRepository(db),
		repository.NewGitLabRepoRepository(db),
		NativeProviderConfig{},
	)
	p.SetBuildCredentials(repository.NewBuildCredentialRepository(db))
	pipeline := &model.Pipeline{
		ApplicationID: app.ID,
		Provider:      model.PipelineProviderNative,
		NativeConfig:  model.ParamMap{"build_credential_ids": "00000000-0000-0000-0000-000000000000"},
	}
	_, err := p.TriggerBuild(context.Background(), pipeline, "770e8400-e29b-41d4-a716-446655440000", nil, "")
	if err == nil {
		t.Fatal("绑定不存在的凭证应被拒绝")
	}
	if !strings.Contains(err.Error(), "不存在或已被删除") {
		t.Fatalf("错误信息应指名凭证缺失: %v", err)
	}
	if secrets, _ := cs.CoreV1().Secrets(native.DefaultNamespace).List(context.Background(), metav1.ListOptions{}); len(secrets.Items) != 0 {
		t.Fatal("拒绝触发不应创建 Secret")
	}
}

// 状态查询：Complete 条件归一化为 SUCCESS（Secret 清理为异步，不在此断言）
func TestNativeProviderGetBuildStatus(t *testing.T) {
	cs := fake.NewSimpleClientset(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "build-ok-1", Namespace: native.DefaultNamespace},
		Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{
			Type:   batchv1.JobComplete,
			Status: corev1.ConditionTrue,
		}}},
	})
	p := NewNativeProvider(native.NewClientWithClientset("", cs), nil, nil, nil, NativeProviderConfig{})
	status, err := p.GetBuildStatus(context.Background(), "build-ok-1", 0)
	if err != nil {
		t.Fatalf("状态查询失败: %v", err)
	}
	if status != native.BuildStatusSuccess {
		t.Fatalf("期望 SUCCESS，实际 %s", status)
	}
	if _, err := p.GetBuildStatus(context.Background(), "build-missing", 0); err == nil {
		t.Fatal("Job 不存在应报错")
	}
}

// 日志增量：无 Pod（排队中）返回空日志且偏移不变
func TestNativeProviderGetBuildLogsNoPod(t *testing.T) {
	cs := fake.NewSimpleClientset()
	p := NewNativeProvider(native.NewClientWithClientset("", cs), nil, nil, nil, NativeProviderConfig{})
	lines, next, err := p.GetBuildLogs(context.Background(), "build-none", 0, 0)
	if err != nil {
		t.Fatalf("排队中拉日志不应报错: %v", err)
	}
	if len(lines) != 0 || next != 0 {
		t.Fatalf("应为空日志: %v %d", lines, next)
	}
}

// 调度进展行：只追加不替换（字节偏移增量语义），状态变化累积新行；
// 容器启动后（init 运行中）不再新增
func TestPodScheduleLine(t *testing.T) {
	p := NewNativeProvider(native.NewClientWithClientset("", fake.NewSimpleClientset()), nil, nil, nil, NativeProviderConfig{})
	pending := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "build-x-br676", Namespace: "default"},
		Status:     corev1.PodStatus{Phase: corev1.PodPending},
	}
	first := p.scheduleProgress("build-x", pending)
	if !strings.Contains(first, "[构建调度]") || !strings.Contains(first, "Pending") {
		t.Fatalf("Pending 期应输出进展行, got %q", first)
	}
	if again := p.scheduleProgress("build-x", pending); again != first {
		t.Fatalf("稳定状态不应产生新行: %q vs %q", first, again)
	}
	// 状态推进：新行追加在前缀之后（前缀保持不变，偏移语义成立）
	waiting := pending.DeepCopy()
	waiting.Status.InitContainerStatuses = []corev1.ContainerStatus{{
		Name:  "git-clone",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
	}}
	second := p.scheduleProgress("build-x", waiting)
	if !strings.HasPrefix(second, first) || !strings.Contains(second, "PodInitializing") {
		t.Fatalf("状态变化应追加新行且前缀稳定: %q", second)
	}
	// init 容器已运行：不再新增进展行
	running := waiting.DeepCopy()
	running.Status.InitContainerStatuses[0].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	if third := p.scheduleProgress("build-x", running); third != second {
		t.Fatalf("容器启动后不应新增进展行: %q", third)
	}
	// 终态清理
	p.forgetScheduleProgress("build-x")
	if cleaned := p.scheduleProgress("build-x", pending); !strings.Contains(cleaned, "[构建调度]") {
		t.Fatalf("清理后新构建应重新输出进展行")
	}
}

// 字节偏移落在 UTF-8 多字节字符中间时前跳字符起点，不产出乱码
func TestGetBuildLogsUtf8Boundary(t *testing.T) {
	cs := fake.NewSimpleClientset()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "build-u-br0", Namespace: "default", Labels: map[string]string{"job-name": "build-u"}},
		Status:     corev1.PodStatus{Phase: corev1.PodPending},
	}
	if _, err := cs.CoreV1().Pods("default").Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("创建 Pod 失败: %v", err)
	}
	p := NewNativeProvider(native.NewClientWithClientset("default", cs), nil, nil, nil, NativeProviderConfig{})
	_, next, err := p.GetBuildLogs(context.Background(), "build-u", 0, 0)
	if err != nil {
		t.Fatalf("拉取进展行失败: %v", err)
	}
	// 人为把偏移推进到进展行中文中间，模拟旧版本前缀替换造成的偏移错位
	mid := next - 2
	lines, _, err := p.GetBuildLogs(context.Background(), "build-u", 0, mid)
	if err != nil {
		t.Fatalf("边界偏移不应报错: %v", err)
	}
	for _, l := range lines {
		if strings.ContainsRune(l, '\uFFFD') {
			t.Fatalf("不应产出乱码: %q", l)
		}
	}
}

// 引擎未就绪提示按引擎区分：native 不得误报 Jenkins 环境变量
func TestProviderUnavailableMessage(t *testing.T) {
	if msg := providerUnavailableMessage(model.PipelineProviderNative); strings.Contains(msg, "JENKINS_URL") {
		t.Fatalf("native 未就绪提示不应指向 Jenkins 环境变量: %s", msg)
	}
	if msg := providerUnavailableMessage(model.PipelineProviderJenkins); !strings.Contains(msg, "JENKINS_URL") {
		t.Fatalf("jenkins 未就绪提示应包含 JENKINS_URL: %s", msg)
	}
}

// upstream 模式构建：app 无 GitRepo、平台无 GitLab 接入也能触发（源码来自
// 上游产物）；仅建 registry Secret，Job init 容器走下载解包而非 git clone
func TestNativeProviderTriggerBuildUpstreamSource(t *testing.T) {
	db := testServiceDB(t)
	app := &model.Application{
		Name:            "upstream-app",
		DockerfilePath:  "/Dockerfile",
		RegistryType:    model.CredentialTypeHarbor,
		RegistryURL:     "https://harbor.example.com",
		RegistryProject: "team-a",
		CreatedBy:       "ut",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(app) })
	cred := &model.RegistryCredential{
		Name:        fmt.Sprintf("ut-cred-%d", time.Now().UnixNano()),
		Type:        model.CredentialTypeHarbor,
		Username:    "harbor-user",
		Secret:      "harbor-pass",
		RegistryURL: "https://harbor.example.com",
	}
	if err := db.Create(cred).Error; err != nil {
		t.Fatalf("创建凭证失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(cred) })
	app.RegistryCredentialID = cred.ID
	if err := db.Save(app).Error; err != nil {
		t.Fatalf("回填应用凭证引用失败: %v", err)
	}

	cs := fake.NewSimpleClientset()
	p := NewNativeProvider(
		native.NewClientWithClientset("", cs),
		repository.NewApplicationRepository(db),
		repository.NewRegistryCredentialRepository(db),
		repository.NewGitLabRepoRepository(db),
		NativeProviderConfig{},
	)
	pipeline := &model.Pipeline{ID: "pipeline-uuid-9", ApplicationID: app.ID, Provider: model.PipelineProviderNative}
	ctx := context.Background()

	// upstream 模式 + 无 GitRepo：不解析 Git 凭证，直接触发成功
	downloadURL := "http://minio:9000/unideploy-workspace/runs/770e8400-e29b-41d4-a716-446655440000/ws.tar.gz?X-Amz-Signature=tok"
	result, err := p.TriggerBuild(ctx, pipeline, "770e8400-e29b-41d4-a716-446655440000", model.ParamMap{"BRANCH": "main"}, downloadURL)
	if err != nil {
		t.Fatalf("upstream 触发失败: %v", err)
	}
	secrets, err := cs.CoreV1().Secrets(native.DefaultNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("列出 Secret 失败: %v", err)
	}
	if len(secrets.Items) != 1 || secrets.Items[0].Type != corev1.SecretTypeDockerConfigJson {
		t.Fatalf("upstream 模式应只建 registry Secret, got %+v", secrets.Items)
	}
	job, err := cs.BatchV1().Jobs(native.DefaultNamespace).Get(ctx, result.ExternalRef, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Job 未创建: %v", err)
	}
	initC := job.Spec.Template.Spec.InitContainers[0]
	script := strings.Join(initC.Args, " ")
	if !strings.Contains(script, "wget") || strings.Contains(script, "git clone") {
		t.Errorf("upstream init 脚本应为下载解包: %s", script)
	}
	envs := map[string]string{}
	for _, e := range initC.Env {
		envs[e.Name] = e.Value
	}
	if envs["SOURCE_ARCHIVE_URL"] != downloadURL {
		t.Errorf("SOURCE_ARCHIVE_URL 注入不符: %q", envs["SOURCE_ARCHIVE_URL"])
	}

	// 回归确认：同环境 git 模式（URL 空 + 无 GitRepo）仍被拒绝
	if _, err := p.TriggerBuild(ctx, pipeline, "880e8400-e29b-41d4-a716-446655440000", nil, ""); err == nil {
		t.Error("git 模式缺 GitRepo 应拒绝")
	}
}

// 取消构建：DeleteJob 删除已提交 Job；Job 不存在幂等；调用方 ctx 已取消仍能删除
func TestNativeProviderCancelBuild(t *testing.T) {
	cs := fake.NewSimpleClientset(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "build-c1", Namespace: native.DefaultNamespace},
	})
	p := NewNativeProvider(native.NewClientWithClientset(native.DefaultNamespace, cs), nil, nil, nil, NativeProviderConfig{})

	p.CancelBuild(context.Background(), "build-c1")
	if _, err := cs.BatchV1().Jobs(native.DefaultNamespace).Get(context.Background(), "build-c1", metav1.GetOptions{}); err == nil {
		t.Fatal("取消后构建 Job 应已被删除")
	}

	// Job 不存在（尚未创建成功即取消）不报错
	p.CancelBuild(context.Background(), "build-none")

	// 调用方 ctx 已取消：删除走独立短超时 ctx，仍成功
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	p.CancelBuild(canceled, "build-c2")
}

// resolverEnvSource 测试用构建集群环境凭证来源（内存表，不依赖 environments DB）
type resolverEnvSource struct{ envs map[string]*model.Environment }

func (s resolverEnvSource) FindByID(_ context.Context, id string) (*model.Environment, error) {
	if e, ok := s.envs[id]; ok {
		return e, nil
	}
	return nil, fmt.Errorf("环境不存在: %s", id)
}

const routingJobJSON = `{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"routing-job"},"status":{"conditions":[{"type":"Complete","status":"True","lastProbeTime":"2026-01-01T00:00:00Z"}]}}`

// 构建集群按环境路由：应用绑定 GitOps.EnvironmentID 时，Secret/Job 建在
// 环境 kubeconfig 指向的集群，ExternalRef 携带环境前缀；状态/取消按前缀回源
func TestNativeProviderEnvClusterRouting(t *testing.T) {
	db := testServiceDB(t)
	envID := "00000000-0000-0000-0000-00000000e001"
	app := &model.Application{
		Name: "routing-app", GitRepo: "https://gitlab.example.com/team/routing.git",
		DockerfilePath: "/Dockerfile", RegistryURL: "https://harbor.example.com", CreatedBy: "ut",
		GitOps: &model.GitOpsBinding{EnvironmentID: envID, Namespace: "routing-app", RepoURL: "https://git.example/c.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/uat/routing-app/values.yaml"},
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(app) })
	routingBinding := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: envID,
		Namespace:     "routing-app",
		RepoURL:       "https://git.example/c.git",
		Revision:      "master",
		KustomizePath: "envs/uat/routing-app",
	}
	if err := db.Create(routingBinding).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(routingBinding) })
	cred := &model.RegistryCredential{
		Name: "routing-reg", Type: model.CredentialTypeHarbor, Username: "u", Secret: "p",
		RegistryURL: "https://harbor.example.com",
	}
	if err := db.Create(cred).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(cred) })
	app.RegistryCredentialID = cred.ID
	if err := db.Save(app).Error; err != nil {
		t.Fatal(err)
	}
	repo := &model.GitLabRepo{Name: "routing-gl", URL: "https://gitlab.example.com", Purpose: model.GitLabRepoPurposeClone, Token: "glpat-token"}
	if err := db.Create(repo).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(repo) })

	var mu sync.Mutex
	var secretPosts, jobPosts, jobDeletes int
	var gotToken string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotToken = req.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if req.Header.Get("Authorization") != "Bearer ut-token" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"kind":"Status","code":401}`)
			return
		}
		path := req.URL.Path
		switch {
		case strings.Contains(path, "/secrets") && req.Method == http.MethodPost:
			secretPosts++
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "s"}})
		case strings.Contains(path, "/secrets") && req.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "SecretList", "items": []any{}})
		case strings.Contains(path, "/jobs") && req.Method == http.MethodPost:
			jobPosts++
			fmt.Fprint(w, routingJobJSON)
		case strings.Contains(path, "/jobs") && req.Method == http.MethodDelete:
			jobDeletes++
			fmt.Fprint(w, routingJobJSON)
		case strings.Contains(path, "/jobs"):
			fmt.Fprint(w, routingJobJSON)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"kind":"Status","code":404}`)
		}
	}))
	defer srv.Close()
	kubeYAML := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: %s, insecure-skip-tls-verify: true}}]\ncontexts: [{name: x, context: {cluster: c, user: u}}]\ncurrent-context: x\nusers: [{name: u, user: {token: ut-token}}]\n", srv.URL)

	defCS := fake.NewSimpleClientset(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "routing-job", Namespace: native.DefaultNamespace},
		Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
		}},
	})
	defClient := native.NewClientWithClientset(native.DefaultNamespace, defCS)
	resolver := native.NewResolver(defClient, resolverEnvSource{envs: map[string]*model.Environment{
		envID: {ID: envID, Name: "uat", K8sKubeconfig: kubeYAML},
	}})
	p := NewNativeProvider(defClient, repository.NewApplicationRepository(db), repository.NewRegistryCredentialRepository(db), repository.NewGitLabRepoRepository(db), NativeProviderConfig{})
	p.SetClusterResolver(resolver)

	pipeline := &model.Pipeline{ID: "pipeline-routing-1", ApplicationID: app.ID, Provider: model.PipelineProviderNative}
	result, err := p.TriggerBuild(context.Background(), pipeline, "770e8400-e29b-41d4-a716-446655440001", model.ParamMap{"BRANCH": "main"}, "")
	if err != nil {
		t.Fatalf("按环境触发失败: %v", err)
	}
	if !strings.HasPrefix(result.ExternalRef, envID+"/") {
		t.Fatalf("ExternalRef 应携带环境前缀: %s", result.ExternalRef)
	}
	mu.Lock()
	secrets, jobs := secretPosts, jobPosts
	mu.Unlock()
	if secrets != 2 || jobs != 1 {
		t.Fatalf("构建资源应落环境集群: secrets=%d jobs=%d", secrets, jobs)
	}
	if list, _ := defCS.CoreV1().Secrets(native.DefaultNamespace).List(context.Background(), metav1.ListOptions{}); len(list.Items) != 0 {
		t.Fatal("默认集群不应创建任何构建资源")
	}

	// 状态查询按前缀回源环境集群（Complete → SUCCESS）
	status, err := p.GetBuildStatus(context.Background(), result.ExternalRef, 0)
	if err != nil || status != native.BuildStatusSuccess {
		t.Fatalf("环境集群状态解析失败: %s %v", status, err)
	}

	// 取消按前缀删除环境集群 Job
	p.CancelBuild(context.Background(), result.ExternalRef)
	mu.Lock()
	deletes := jobDeletes
	mu.Unlock()
	if deletes != 1 {
		t.Fatalf("取消应删除环境集群 Job: %d", deletes)
	}

	// 历史纯 Job 名引用落默认集群
	plain, err := p.GetBuildStatus(context.Background(), "routing-job", 0)
	if err != nil || plain != native.BuildStatusSuccess {
		t.Fatalf("纯引用应走默认集群: %s %v", plain, err)
	}

	// 环境凭证缺失：触发拒绝且错误可行动
	p2 := NewNativeProvider(defClient, repository.NewApplicationRepository(db), repository.NewRegistryCredentialRepository(db), repository.NewGitLabRepoRepository(db), NativeProviderConfig{})
	p2.SetClusterResolver(native.NewResolver(defClient, resolverEnvSource{}))
	_, err = p2.TriggerBuild(context.Background(), pipeline, "770e8400-e29b-41d4-a716-446655440002", nil, "")
	if err == nil || !strings.Contains(err.Error(), "构建集群") {
		t.Fatalf("环境凭证缺失应拒绝触发: %v", err)
	}
	if gotToken == "" {
		t.Error("环境集群客户端未携带 kubeconfig 凭证")
	}
}

// S2-B：resolveGitToken 优先命中 build_credentials(type=git_token)，未命中回退存量 gitlab_repos(purpose=clone)
func TestNativeProviderResolveGitTokenUnifiedPriority(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.BuildCredential{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	suffix := model.NewUUID()[:8]
	hostUnified := "git-unified-" + suffix + ".example.com"
	hostLegacy := "git-legacy-" + suffix + ".example.com"

	bcRepo := repository.NewBuildCredentialRepository(db)
	glRepo := repository.NewGitLabRepoRepository(db)

	legacySameHost := &model.GitLabRepo{Name: "ut-legacy-same-" + suffix, URL: "https://" + hostUnified + "/team/repo.git", Purpose: model.GitLabRepoPurposeClone, Token: "legacy-clone-tok"}
	legacyOnly := &model.GitLabRepo{Name: "ut-legacy-only-" + suffix, URL: "https://" + hostLegacy + "/team/repo.git", Purpose: model.GitLabRepoPurposeClone, Token: "legacy-only-tok"}
	unifiedCred := &model.BuildCredential{Name: "ut-unified-git-" + suffix, Type: model.BuildCredentialTypeGitToken, Host: hostUnified, Secret: "build-cred-tok", CreatedBy: "ut"}
	for _, row := range []any{legacySameHost, legacyOnly, unifiedCred} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		db.Unscoped().Delete(legacySameHost)
		db.Unscoped().Delete(legacyOnly)
		db.Unscoped().Delete(unifiedCred)
	})

	p := NewNativeProvider(nil, repository.NewApplicationRepository(db), repository.NewRegistryCredentialRepository(db), glRepo, NativeProviderConfig{})
	p.SetBuildCredentials(bcRepo)

	// 1. 同 host 两者都存在时，优先返回 build_credentials 的 git_token
	tok, err := p.resolveGitToken(ctx, "https://"+hostUnified+"/org/svc.git")
	if err != nil || tok != "build-cred-tok" {
		t.Fatalf("应优先命中 build_credentials git_token，实际 tok=%q err=%v", tok, err)
	}

	// 2. 仅存在存量 gitlab_repos(purpose=clone) 时平滑回退
	tok2, err := p.resolveGitToken(ctx, "https://"+hostLegacy+"/org/svc.git")
	if err != nil || tok2 != "legacy-only-tok" {
		t.Fatalf("存量 clone 凭证应平滑回退，实际 tok=%q err=%v", tok2, err)
	}
}
