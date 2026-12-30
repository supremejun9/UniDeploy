package executors

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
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
