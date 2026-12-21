package executors

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
)

// P1-7: gitCloneJobSpec 必须禁用 ServiceAccount Token 自动挂载
func TestGitCloneJobSpecDisablesAutomountServiceAccountToken(t *testing.T) {
	job := gitCloneJobSpec(gitCloneJobInput{
		name:       "clone-test",
		namespace:  "unideploy-builds",
		pipelineID: uuid.New().String(),
		runID:      uuid.New().String(),
		secretName: "clone-sec",
		image:      "alpine/git:latest",
		cfg:        &cloneConfig{ref: "main", depth: 1},
	})
	if job.Spec.Template.Spec.AutomountServiceAccountToken == nil || *job.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Fatalf("git_clone Pod 必须设置 AutomountServiceAccountToken=false，实际 %v", job.Spec.Template.Spec.AutomountServiceAccountToken)
	}
}

// P2-16: NotifyExecutor 截断超长中文消息按 rune 截断，不破坏 UTF-8 编码
func TestNotifyExecuteTruncatesUTF8Safely(t *testing.T) {
	server, bodyOf := startFakeWebhook(t, http.StatusOK, `{"errcode":0}`)
	longChinese := strings.Repeat("中", notifyMessageMaxLen+20)
	tc, _, _ := newTaskContext(model.JSONMap{
		"webhook_url": server.URL,
		"message":     longChinese,
		"format":      "wecom",
	}, nil)
	if err := (&NotifyExecutor{}).Execute(context.Background(), tc); err != nil {
		t.Fatalf("Execute 失败: %v", err)
	}
	body := bodyOf()
	textMap, _ := body["text"].(map[string]any)
	content, _ := textMap["content"].(string)
	if !utf8.ValidString(content) {
		t.Fatal("截断后的中文消息必须保持合法 UTF-8")
	}
	if len([]rune(content)) != notifyMessageMaxLen {
		t.Fatalf("截断后字符数 = %d, want %d", len([]rune(content)), notifyMessageMaxLen)
	}
}

// P1-6: jobPollGuard 连续查询失败达阈值后判死，偶发抖动成功后重置计数
func TestJobPollGuardResetAndThreshold(t *testing.T) {
	guard := &jobPollGuard{target: "buildkit-job-1"}
	errBoom := errors.New("job not found")
	for i := 0; i < jobPollMaxFailures-1; i++ {
		if err := guard.onErr(errBoom); err != nil {
			t.Fatalf("第 %d 次瞬态失败不应提前判死: %v", i+1, err)
		}
	}
	// 成功一次应清零计数
	guard.ok()
	for i := 0; i < jobPollMaxFailures-1; i++ {
		if err := guard.onErr(errBoom); err != nil {
			t.Fatalf("重置后第 %d 次失败不应提前判死: %v", i+1, err)
		}
	}
	if err := guard.onErr(errBoom); err == nil || !strings.Contains(err.Error(), "连续") {
		t.Fatalf("达到连续 %d 次失败必须返回错误，实际 %v", jobPollMaxFailures, err)
	}
}

// P1-5: ArgoCDDeployExecutor 强校验 TaskContext.EnvironmentID，阻断跨环境部署
func TestArgoCDDeployExecutorRejectsCrossEnvironmentDeploy(t *testing.T) {
	db := prodGateTestDB(t)
	tx := db.Begin()
	defer tx.Rollback()

	app := &model.Application{
		Name:      "wave2-cross-env-" + uuid.NewString()[:8],
		CreatedBy: "admin",
	}
	if err := tx.Create(app).Error; err != nil {
		t.Fatalf("创建测试应用失败: %v", err)
	}
	envBound := &model.Environment{
		Name:          "w2-uat-" + uuid.NewString()[:6],
		K8sClusterURL: "https://k8s-uat.local:6443",
		K8sKubeconfig: "apiVersion: v1\nkind: Config\n",
		ArgoCDURL:     "https://argo.local",
		ArgoCDToken:   "tok",
		IsActive:      true,
	}
	envOther := &model.Environment{
		Name:          "w2-prod-" + uuid.NewString()[:6],
		K8sClusterURL: "https://k8s-prod.local:6443",
		K8sKubeconfig: "apiVersion: v1\nkind: Config\n",
		ArgoCDURL:     "https://argo.local",
		ArgoCDToken:   "tok",
		IsActive:      true,
		IsProduction:  true,
	}
	if err := tx.Create(envBound).Error; err != nil {
		t.Fatalf("创建绑定环境失败: %v", err)
	}
	if err := tx.Create(envOther).Error; err != nil {
		t.Fatalf("创建目标环境失败: %v", err)
	}

	exec := &ArgoCDDeployExecutor{
		apps:         repository.NewApplicationRepository(tx),
		envs:         repository.NewEnvironmentRepository(tx),
		PollInterval: 5 * time.Millisecond,
	}
	tc := &pipeline.TaskContext{
		RunID:         uuid.New(),
		NodeRunID:     uuid.New(),
		ApplicationID: app.ID,
		EnvironmentID: envBound.ID,
		Node: &model.PipelineNode{
			NodeName: "deploy",
			NodeType: model.NodeTypeArgoCDDeploy,
			Config:   model.JSONMap{"app_name": app.Name, "env_name": envOther.Name},
		},
		Variables:      map[string]string{"IMAGE_REF": "harbor.example.com/team/demo-app:v1.0.0"},
		WriteLog:       func(string) {},
		SetExternalRef: func(string) {},
		ReportOutput:   func(string, string) {},
	}
	err := exec.Execute(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "跨环境") {
		t.Fatalf("期望拒绝跨环境部署，实际 err=%v", err)
	}
}
