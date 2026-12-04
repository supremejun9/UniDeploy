package executors

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// T5/A6 部署节点恢复与创建幂等：
//   - 重启恢复（ResumeRef）：复用原部署记录等待终态，绝不新增第二条部署
//   - 崩溃窗口（创建成功、SetExternalRef 落库前进程死）：凭幂等键 dag:<node_run_id>:<attempt> 查回
//   - 归属校验：跨节点/跨应用/环境的引用拒绝复用
//   - 重试代次：attempt 递增 → 新幂等键 → 不复用上一代失败部署

// seedResumeDeployment 直落部署记录（绕过服务层，精确控制状态与幂等键）
func seedResumeDeployment(t *testing.T, db *gorm.DB, appID, envID, status, idemKey string) *model.DeploymentRecord {
	t.Helper()
	rec := &model.DeploymentRecord{
		ApplicationID: appID,
		EnvironmentID: envID,
		ImageTag:      "v1.0.0",
		Status:        status,
		Description:   "ut-resume",
		Operator:      "pipeline",
	}
	if idemKey != "" {
		rec.IdempotencyKey = &idemKey
	}
	if err := db.Create(rec).Error; err != nil {
		t.Fatalf("seed 部署记录失败: %v", err)
	}
	return rec
}

// resumeTaskContext 部署恢复节点上下文（ResumeRef / Attempt 可选注入）
func resumeTaskContext(nodeRunID uuid.UUID, appID, appName, envName string, resumeRef string, attempt int, setRef func(string)) *pipeline.TaskContext {
	cfg := model.JSONMap{
		"app_name":           appName,
		"env_name":           envName,
		"wait_timeout_hours": "0",
	}
	tc := &pipeline.TaskContext{
		RunID:          uuid.New(),
		NodeRunID:      nodeRunID,
		ApplicationID:  appID,
		Node:           &model.PipelineNode{NodeName: "deploy", NodeType: "argocd_deploy", Config: cfg},
		Variables:      map[string]string{"IMAGE_REF": "registry.example.com/ut/prodgate:v1.2.3"},
		ResumeRef:      resumeRef,
		Attempt:        attempt,
		SetExternalRef: setRef,
		WriteLog:       func(string) {},
		ReportOutput:   func(string, string) {},
	}
	return tc
}

// countEnvDeployments 环境名下的部署记录数（防新增重复部署的核心断言）
func countEnvDeployments(t *testing.T, db *gorm.DB, envID string) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&model.DeploymentRecord{}).Where("environment_id = ?", envID).Count(&n).Error; err != nil {
		t.Fatalf("统计部署记录失败: %v", err)
	}
	return n
}

// TestArgoCDResumeReusesOriginalRecord 恢复路径四状态：创建次数为 0，
// 等待原记录并产出原 DEPLOYMENT_ID。success/failed/rejected 直接按终态收敛；
// pending_approval（审批中崩溃）翻转 DB 状态后按原记录收敛 success
func TestArgoCDResumeReusesOriginalRecord(t *testing.T) {
	cases := []struct {
		name      string
		status    string
		flipTo    string // 非空：先以该状态起跑，随后 DB 翻转为此状态
		wantErr   bool
		errSubstr string
	}{
		{name: "success 终态直接收敛", status: model.DeploymentStatusSuccess},
		{name: "failed 终态节点失败", status: model.DeploymentStatusFailed, wantErr: true, errSubstr: "failed"},
		{name: "rejected 终态节点失败", status: model.DeploymentStatusRejected, wantErr: true, errSubstr: "rejected"},
		{name: "审批中恢复等待原记录", status: model.DeploymentStatusPendingApproval, flipTo: model.DeploymentStatusSuccess},
		{name: "零等待恢复不能跳过审批", status: model.DeploymentStatusPendingApproval, wantErr: true, errSubstr: "wait_timeout_hours"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := prodGateTestDB(t)
			app, env := seedProdGateAppEnv(t, db, false, false)
			rec := seedResumeDeployment(t, db, app.ID, env.ID, c.status, "")

			var flips int
			var mu sync.Mutex
			e := newProdGateExecutor(db)
			base := e.queryRecord
			e.queryRecord = func(ctx context.Context, id string) (*model.DeploymentRecord, error) {
				mu.Lock()
				needFlip := c.flipTo != "" && flips == 0
				mu.Unlock()
				if needFlip {
					if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", rec.ID).
						Update("status", c.flipTo).Error; err != nil {
						t.Errorf("翻转状态失败: %v", err)
					}
					mu.Lock()
					flips++
					mu.Unlock()
				}
				return base(ctx, id)
			}

			setRef := ""
			tc := resumeTaskContext(uuid.New(), app.ID, app.Name, env.Name, rec.ID, 0, func(ref string) { setRef = ref })
			if c.flipTo != "" {
				tc.Node.Config["wait_timeout_hours"] = "1"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := e.Execute(ctx, tc)

			if c.wantErr {
				if err == nil || !strings.Contains(err.Error(), c.errSubstr) {
					t.Fatalf("恢复终态 %s 应失败并含状态: %v", c.status, err)
				}
			} else if err != nil {
				t.Fatalf("恢复 %s 不应报错: %v", c.status, err)
			}
			if setRef != rec.ID {
				t.Errorf("SetExternalRef = %q, want 原记录 %s", setRef, rec.ID)
			}
			if got := countEnvDeployments(t, db, env.ID); got != 1 {
				t.Errorf("部署记录数 = %d, want 1（恢复不得新增部署）", got)
			}
		})
	}
}

// TestArgoCDResumeRejectsForeignRef 跨归属拒绝：ResumeRef 指向他人应用的记录不得复用
func TestArgoCDResumeRejectsForeignRef(t *testing.T) {
	db := prodGateTestDB(t)
	app, env := seedProdGateAppEnv(t, db, false, false)
	foreignApp, foreignEnv := seedProdGateAppEnv(t, db, false, false)
	rec := seedResumeDeployment(t, db, foreignApp.ID, foreignEnv.ID, model.DeploymentStatusSuccess, "")

	e := newProdGateExecutor(db)
	tc := resumeTaskContext(uuid.New(), app.ID, app.Name, env.Name, rec.ID, 0, func(string) {})
	err := e.Execute(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "归属不符") {
		t.Fatalf("跨归属引用应拒绝: %v", err)
	}
	if got := countEnvDeployments(t, db, env.ID); got != 0 {
		t.Errorf("目标环境不得产生任何部署, got %d", got)
	}
}

// TestArgoCDCrashWindowFindsByIdempotencyKey 崩溃窗口：创建成功但 SetExternalRef
// 未落库进程即死——重跑无 ResumeRef，凭幂等键查回原记录，不新增部署
func TestArgoCDCrashWindowFindsByIdempotencyKey(t *testing.T) {
	db := prodGateTestDB(t)
	app, env := seedProdGateAppEnv(t, db, false, false)
	nodeRunID := uuid.New()
	rec := seedResumeDeployment(t, db, app.ID, env.ID, model.DeploymentStatusSuccess,
		fmt.Sprintf("dag:%s:0", nodeRunID))

	e := newProdGateExecutor(db)
	setRef := ""
	tc := resumeTaskContext(nodeRunID, app.ID, app.Name, env.Name, "", 0, func(ref string) { setRef = ref })
	if err := e.Execute(context.Background(), tc); err != nil {
		t.Fatalf("崩溃窗口恢复不应报错: %v", err)
	}
	if setRef != rec.ID {
		t.Errorf("SetExternalRef = %q, want 崩溃前原记录 %s", setRef, rec.ID)
	}
	if got := countEnvDeployments(t, db, env.ID); got != 1 {
		t.Errorf("部署记录数 = %d, want 1（幂等键查回，不得新增）", got)
	}
}

// TestArgoCDCreatesWithIdempotencyKey 全新创建：幂等键随记录落库
func TestArgoCDCreatesWithIdempotencyKey(t *testing.T) {
	db := prodGateTestDB(t)
	app, env := seedProdGateAppEnv(t, db, false, false)
	nodeRunID := uuid.New()

	e := newProdGateExecutor(db)
	tc := resumeTaskContext(nodeRunID, app.ID, app.Name, env.Name, "", 0, func(string) {})
	tc.Node.Config["wait_timeout_hours"] = "1"
	seedRunningDeployNode(t, db, app.ID, tc)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := e.Execute(ctx, tc); err != nil {
		t.Fatalf("创建不应报错: %v", err)
	}
	var rec model.DeploymentRecord
	if err := db.Where("environment_id = ?", env.ID).First(&rec).Error; err != nil {
		t.Fatalf("回读部署记录失败: %v", err)
	}
	want := fmt.Sprintf("dag:%s:0", nodeRunID)
	if rec.IdempotencyKey == nil || *rec.IdempotencyKey != want {
		t.Errorf("idempotency_key = %v, want %s", rec.IdempotencyKey, want)
	}
}

// TestArgoCDAttemptChangesIdempotencyKey 重试代次：attempt=1 的重跑查不到
// 上一代（attempt=0）的记录，生成新幂等键新建部署（不复用失败部署）
func TestArgoCDAttemptChangesIdempotencyKey(t *testing.T) {
	db := prodGateTestDB(t)
	app, env := seedProdGateAppEnv(t, db, false, false)
	nodeRunID := uuid.New()
	seedResumeDeployment(t, db, app.ID, env.ID, model.DeploymentStatusFailed,
		fmt.Sprintf("dag:%s:0", nodeRunID))

	e := newProdGateExecutor(db)
	tc := resumeTaskContext(nodeRunID, app.ID, app.Name, env.Name, "", 1, func(string) {})
	tc.Node.Config["wait_timeout_hours"] = "1"
	seedRunningDeployNode(t, db, app.ID, tc)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := e.Execute(ctx, tc); err != nil {
		t.Fatalf("重试创建不应报错: %v", err)
	}
	if got := countEnvDeployments(t, db, env.ID); got != 2 {
		t.Fatalf("部署记录数 = %d, want 2（重试生成新部署，不复用上一代失败记录）", got)
	}
	var fresh model.DeploymentRecord
	if err := db.Where("environment_id = ? AND idempotency_key = ?", env.ID,
		fmt.Sprintf("dag:%s:1", nodeRunID)).First(&fresh).Error; err != nil {
		t.Fatalf("重试新记录应携带 attempt=1 幂等键: %v", err)
	}
}

// TestArgoCDResumeAttemptStableAfterRestart 恢复重放不改代次：attempt 不变的
// 幂等键在重启前后指向同一记录（恢复≠重试）
func TestArgoCDResumeAttemptStableAfterRestart(t *testing.T) {
	db := prodGateTestDB(t)
	app, env := seedProdGateAppEnv(t, db, false, false)
	nodeRunID := uuid.New()
	rec := seedResumeDeployment(t, db, app.ID, env.ID, model.DeploymentStatusSuccess,
		fmt.Sprintf("dag:%s:0", nodeRunID))

	e := newProdGateExecutor(db)
	tc := resumeTaskContext(nodeRunID, app.ID, app.Name, env.Name, "", 0, func(string) {})
	if err := e.Execute(context.Background(), tc); err != nil {
		t.Fatalf("恢复不应报错: %v", err)
	}
	if got := countEnvDeployments(t, db, env.ID); got != 1 || rec.Status != model.DeploymentStatusSuccess {
		t.Fatalf("恢复重放应复用原记录（count=1），实际 %d", got)
	}
}
