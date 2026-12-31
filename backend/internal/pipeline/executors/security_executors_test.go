package executors

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/unideploy/unideploy/internal/model"
)

func TestDeriveSonarProjectKeyJenkinsParity(t *testing.T) {
	cases := []struct {
		repo string
		app  string
		want string
	}{
		{
			repo: "git@gitlab.bitv-ex.com:uc/bitex-uc.git",
			app:  "bitex-uc-ga-local-kr",
			want: "uc:bitex-uc:bitex-uc-ga-local-kr",
		},
		{
			repo: "https://gitlab.bitv-ex.com/devops/office-bpm.git",
			app:  "office-bpm",
			want: "devops:office-bpm:office-bpm",
		},
		{
			repo: "https://oauth2:secret-token@gitlab.bitv-ex.com/fe/bpm-web-vue3.git",
			app:  "bpm-web-vue3",
			want: "fe:bpm-web-vue3:bpm-web-vue3",
		},
	}
	for _, tc := range cases {
		if got := DeriveSonarProjectKey(tc.repo, tc.app); got != tc.want {
			t.Errorf("DeriveSonarProjectKey(%q, %q) = %q, want %q", tc.repo, tc.app, got, tc.want)
		}
	}
}

func TestCleanGitRepoURLStripsCredentials(t *testing.T) {
	got := cleanGitRepoURL("https://oauth2:glpat-super-secret@gitlab.bitv-ex.com/devops/UniDeploy.git")
	want := "https://gitlab.bitv-ex.com/devops/UniDeploy.git"
	if got != want {
		t.Fatalf("cleanGitRepoURL = %q, want %q", got, want)
	}
}

func TestBuildKitPrefersCompiledWorkspaceRef(t *testing.T) {
	runID := uuid.New().String()
	rawKey := "runs/" + runID + "/ws-raw.tar.gz"
	compiledKey := "runs/" + runID + "/compiled-ws.tar.gz"

	src, err := parseBuildSource(model.JSONMap{"source": "upstream"}, map[string]string{
		"WORKSPACE_REF":          rawKey,
		"COMPILED_WORKSPACE_REF": compiledKey,
	})
	if err != nil {
		t.Fatalf("parseBuildSource error: %v", err)
	}
	if src.objectKey != compiledKey {
		t.Fatalf("objectKey = %q, want %q", src.objectKey, compiledKey)
	}

	fallback, err := parseBuildSource(model.JSONMap{"source": "upstream"}, map[string]string{
		"WORKSPACE_REF": rawKey,
	})
	if err != nil {
		t.Fatalf("parseBuildSource fallback error: %v", err)
	}
	if fallback.objectKey != rawKey {
		t.Fatalf("fallback objectKey = %q, want %q", fallback.objectKey, rawKey)
	}
}

func TestCodeQLConcurrencyLimiterDynamicResize(t *testing.T) {
	lim := NewCodeQLConcurrencyLimiter(1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	rel1, err := lim.Acquire(ctx, nil)
	if err != nil {
		t.Fatalf("first Acquire failed: %v", err)
	}
	defer rel1()

	var waited atomic.Bool
	acquired2 := make(chan func(), 1)
	go func() {
		rel2, aerr := lim.Acquire(ctx, func(_, _ int) {
			waited.Store(true)
		})
		if aerr == nil {
			acquired2 <- rel2
		}
	}()

	deadline := time.Now().Add(time.Second)
	for !waited.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !waited.Load() {
		t.Fatal("expected second Acquire to wait while max=1")
	}

	// 动态扩容到 2 后应立即唤醒阻塞的排队任务
	lim.UpdateMax(2)
	select {
	case rel2 := <-acquired2:
		rel2()
	case <-time.After(time.Second):
		t.Fatal("UpdateMax(2) did not wake blocked waiter")
	}
}

func TestParseSafeSonarExtraArgsAndRender(t *testing.T) {
	args, err := parseSafeSonarExtraArgs("-Dsonar.coverage.exclusions=**/dto/** -X -Dsonar.java.source=17")
	if err != nil {
		t.Fatalf("expected valid extra_args to pass, got %v", err)
	}
	if len(args) != 3 {
		t.Fatalf("expected 3 args, got %v", args)
	}
	script := renderSonarQubeScript(sonarQubeJobInput{
		projectKey:  "demo:app:app",
		projectName: "app",
		projectType: "java",
		extraArgs:   args,
	})
	if !strings.Contains(script, "'-Dsonar.coverage.exclusions=**/dto/**'") || !strings.Contains(script, "'-X'") {
		t.Fatalf("expected rendered script to include quoted extra_args, got:\n%s", script)
	}

	for _, bad := range []string{
		"-Dsonar.a=1; id",
		"$(whoami)",
		"-Dsonar.token=leaked",
		"-Dsonar.login=admin",
		"--arbitrary-flag",
	} {
		if _, err := parseSafeSonarExtraArgs(bad); err == nil {
			t.Fatalf("expected invalid extra_args %q to be rejected", bad)
		}
	}
}

func TestSanitizeOBSKeySegment(t *testing.T) {
	cases := map[string]string{
		"order-service":    "order-service",
		"../etc/passwd":    "etc-passwd",
		"  ":               "app",
		"app/with spaces!": "app-with-spaces",
		"a..b":             "a-b",
	}
	for in, want := range cases {
		if got := sanitizeOBSKeySegment(in); got != want {
			t.Errorf("sanitizeOBSKeySegment(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCodeQLConcurrencyLimiterDistributedAcrossReplicas(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	replicaA := NewCodeQLConcurrencyLimiter(2)
	replicaA.SetRedis(rdb)
	replicaA.leaseTTL = 200 * time.Millisecond
	replicaA.pollInterval = 20 * time.Millisecond

	replicaB := NewCodeQLConcurrencyLimiter(2)
	replicaB.SetRedis(rdb)
	replicaB.leaseTTL = 200 * time.Millisecond
	replicaB.pollInterval = 20 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 副本 A 与副本 B 各占 1 个槽位，集群已满 max=2
	relA1, err := replicaA.Acquire(ctx, nil)
	if err != nil {
		t.Fatalf("replicaA first Acquire failed: %v", err)
	}
	defer relA1()

	relB1, err := replicaB.Acquire(ctx, nil)
	if err != nil {
		t.Fatalf("replicaB first Acquire failed: %v", err)
	}

	// 副本 A 第 3 个请求应跨副本感知阻塞排队
	var waited atomic.Bool
	gotThird := make(chan func(), 1)
	go func() {
		rel, aerr := replicaA.Acquire(ctx, func(_, _ int) { waited.Store(true) })
		if aerr == nil {
			gotThird <- rel
		}
	}()

	deadline := time.Now().Add(time.Second)
	for !waited.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !waited.Load() {
		t.Fatal("expected 3rd Acquire across replicas to wait when global max=2")
	}

	// 副本 B 释放槽位后，副本 A 阻塞请求应立即接管
	relB1()
	select {
	case rel3 := <-gotThird:
		rel3()
	case <-time.After(time.Second):
		t.Fatal("replicaB release did not unblock replicaA waiter")
	}
}

func TestUDTransferPositionalArgsAcrossSecurityExecutors(t *testing.T) {
	scripts := map[string]string{
		"murphysec": renderMurphySecScript(murphySecJobInput{
			projectName:  "office-bpm",
			projectsName: "业务系统",
			branch:       "master",
		}),
		"sonarqube": renderSonarQubeScript(sonarQubeJobInput{
			projectKey:     "office:bpm:office-bpm",
			projectName:    "office-bpm",
			projectType:    "java",
			hasBytecodeURL: true,
			hasSarifURL:    true,
		}),
		"codeql_prebuilt": renderCodeQLScript(codeqlJobInput{
			usePrebuiltDB:  true,
			hasSarifUpload: true,
			queriesPath:    "/opt/codeqlrules/java/ql/src/Security/",
			threads:        2,
			ramMB:          4096,
		}),
		"codeql_standalone": renderCodeQLScript(codeqlJobInput{
			usePrebuiltDB:     false,
			hasBytecodeUpload: true,
			hasSarifUpload:    true,
			compileCmd:        "mvn compile",
			queriesPath:       "/opt/codeqlrules/java/ql/src/Security/",
			threads:           2,
			ramMB:             4096,
		}),
		"java_compile_init": renderJavaCompileInitScript(true),
		"java_compile_main": renderJavaCompileMainScript(javaCompileJobInput{
			compileCmd:   "mvn clean package",
			enableCodeQL: true,
		}),
	}
	for name, sc := range scripts {
		if strings.Contains(sc, "ud-transfer get --url") || strings.Contains(sc, "ud-transfer put --url") ||
			strings.Contains(sc, " --out ") || strings.Contains(sc, " --in ") {
			t.Fatalf("%s generated unsupported ud-transfer flags:\n%s", name, sc)
		}
	}
	if !strings.Contains(scripts["murphysec"], `ud-transfer get "$WS_DOWNLOAD_URL" /tmp/ws.tar.gz`) {
		t.Fatalf("murphysec script missing positional ud-transfer get:\n%s", scripts["murphysec"])
	}
	if !strings.Contains(scripts["sonarqube"], `ud-transfer get "$WS_DOWNLOAD_URL" /tmp/ws.tar.gz`) ||
		!strings.Contains(scripts["sonarqube"], `ud-transfer get "$BYTECODE_DOWNLOAD_URL" /tmp/bc.tar.gz`) ||
		!strings.Contains(scripts["sonarqube"], `ud-transfer get "$SARIF_DOWNLOAD_URL" /tmp/codeql.sarif`) {
		t.Fatalf("sonarqube script missing positional ud-transfer get:\n%s", scripts["sonarqube"])
	}
	if !strings.Contains(scripts["codeql_standalone"], `ud-transfer put /tmp/bytecode.tar.gz "$BYTECODE_UPLOAD_URL"`) ||
		!strings.Contains(scripts["codeql_standalone"], `ud-transfer put /tmp/codeql-result.sarif "$SARIF_UPLOAD_URL"`) {
		t.Fatalf("codeql_standalone script missing positional ud-transfer put (<file> <url>):\n%s", scripts["codeql_standalone"])
	}
	if !strings.Contains(scripts["java_compile_main"], `ud-transfer put /tmp/codeql-db.tar.gz "$CODEQL_DB_UPLOAD_URL"`) ||
		!strings.Contains(scripts["java_compile_main"], `ud-transfer put /tmp/compiled-ws.tar.gz "$COMPILED_UPLOAD_URL"`) {
		t.Fatalf("java_compile_main script missing positional ud-transfer put (<file> <url>):\n%s", scripts["java_compile_main"])
	}
	if !strings.Contains(scripts["codeql_prebuilt"], `EFFECTIVE_QUERIES="codeql/java-queries"`) {
		t.Fatalf("codeql script missing builtin qlpack fallback for missing /opt/codeqlrules:\n%s", scripts["codeql_prebuilt"])
	}
}

func TestNonRootSecurityContextAndCacheMountForScannerJobs(t *testing.T) {
	javaJob := buildJavaCompileJobSpec(javaCompileJobInput{
		name:         "ud-javac-test",
		namespace:    "unideploy-builds",
		secretName:   "sec",
		bundleImage:  "unideploy/unideploy-codeql-bundle:v2.25.6",
		mavenImage:   "maven:3.9-eclipse-temurin-17",
		compileCmd:   "mvn compile",
		enableCodeQL: true,
	})
	sc := javaJob.Spec.Template.Spec.SecurityContext
	if sc == nil || sc.FSGroup == nil || *sc.FSGroup != 10001 {
		t.Fatalf("java_compile Pod must set FSGroup=10001 so USER 10001 initContainer can write EmptyDir, got %+v", sc)
	}

	codeqlJob := buildCodeQLJobSpec(codeqlJobInput{
		name:          "ud-codeql-test",
		namespace:     "unideploy-builds",
		secretName:    "sec",
		image:         "unideploy/unideploy-scanner-codeql:v1",
		usePrebuiltDB: false,
		queriesPath:   "codeql/java-queries",
		threads:       2,
		ramMB:         4096,
	})
	csc := codeqlJob.Spec.Template.Spec.SecurityContext
	if csc == nil || csc.FSGroup == nil || *csc.FSGroup != 10001 {
		t.Fatalf("codeql_scan Pod must set FSGroup=10001 for USER 10001 container, got %+v", csc)
	}
	var m2MountPath string
	for _, m := range codeqlJob.Spec.Template.Spec.Containers[0].VolumeMounts {
		if m.Name == "m2-cache" {
			m2MountPath = m.MountPath
		}
	}
	if m2MountPath != "/home/scanner/.m2/repository" {
		t.Fatalf("codeql_scan m2-cache mount path = %q, want /home/scanner/.m2/repository", m2MountPath)
	}
}
