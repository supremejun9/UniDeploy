package repository

import (
	"context"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// S4 统一待审批中心：PipelineApprovalRepository.List 仅返回运行中、当前轮次、未取消且未过期的
// pending 审批单，并严格执行 R01 应用成员隔离。
func TestPipelineApprovalRepositoryListPendingAndIsolation(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(
		&model.Application{},
		&model.ApplicationMember{},
		&model.Pipeline{},
		&model.PipelineRun{},
		&model.PipelineNode{},
		&model.PipelineRunNode{},
		&model.PipelineApproval{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewPipelineApprovalRepository(db)
	ctx := context.Background()

	suffix := model.NewUUID()[:8]
	app := &model.Application{Name: "ut-pa-list-" + suffix, CreatedBy: "admin"}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	memberID := model.NewUUID()
	strangerID := model.NewUUID()
	member := &model.ApplicationMember{ApplicationID: app.ID, UserID: memberID, Role: model.AppMemberRoleMember}
	if err := db.Create(member).Error; err != nil {
		t.Fatal(err)
	}
	pl := &model.Pipeline{ApplicationID: app.ID, Provider: model.PipelineProviderDAG}
	if err := db.Create(pl).Error; err != nil {
		t.Fatal(err)
	}
	nodeDef := &model.PipelineNode{PipelineID: pl.ID, NodeName: "prod-gate", NodeType: model.NodeTypeApproval}
	if err := db.Create(nodeDef).Error; err != nil {
		t.Fatal(err)
	}
	expiredNodeDef := &model.PipelineNode{PipelineID: pl.ID, NodeName: "expired-gate", NodeType: model.NodeTypeApproval}
	if err := db.Create(expiredNodeDef).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 活跃运行中的待审批节点（应命中）
	activeRun := &model.PipelineRun{
		PipelineID:      pl.ID,
		ApplicationName: app.Name,
		Provider:        model.PipelineProviderDAG,
		Status:          model.PipelineRunStatusRunning,
		TriggeredBy:     "alice",
	}
	if err := db.Create(activeRun).Error; err != nil {
		t.Fatal(err)
	}
	activeNodeRun := &model.PipelineRunNode{
		RunID:    activeRun.ID,
		NodeID:   nodeDef.ID,
		NodeName: "prod-gate",
		NodeType: model.NodeTypeApproval,
		Status:   model.NodeStatusRunning,
		Attempt:  1,
	}
	if err := db.Create(activeNodeRun).Error; err != nil {
		t.Fatal(err)
	}
	activeApproval := &model.PipelineApproval{
		RunID:     activeRun.ID,
		NodeRunID: activeNodeRun.ID,
		Attempt:   1,
		Status:    model.ApprovalStatusPending,
		Approvers: model.StringList{"bob"},
		ExpiresAt: time.Now().Add(2 * time.Hour),
	}
	if err := db.Create(activeApproval).Error; err != nil {
		t.Fatal(err)
	}

	// 2. 已过期审批单（同一运行中另一并行分支，status 仍是 pending 但 expires_at 已过，不应命中 pending 队列）
	expiredNodeRun := &model.PipelineRunNode{
		RunID:    activeRun.ID,
		NodeID:   expiredNodeDef.ID,
		NodeName: "expired-gate",
		NodeType: model.NodeTypeApproval,
		Status:   model.NodeStatusRunning,
		Attempt:  0,
	}
	if err := db.Create(expiredNodeRun).Error; err != nil {
		t.Fatal(err)
	}
	expiredApproval := &model.PipelineApproval{
		RunID:     activeRun.ID,
		NodeRunID: expiredNodeRun.ID,
		Attempt:   0,
		Status:    model.ApprovalStatusPending,
		Approvers: model.StringList{"bob"},
		ExpiresAt: time.Now().Add(-5 * time.Minute),
	}
	if err := db.Create(expiredApproval).Error; err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = db.Unscoped().Where("id IN ?", []string{activeApproval.ID, expiredApproval.ID}).Delete(&model.PipelineApproval{}).Error
		_ = db.Unscoped().Where("id IN ?", []string{activeNodeRun.ID, expiredNodeRun.ID}).Delete(&model.PipelineRunNode{}).Error
		_ = db.Unscoped().Delete(&model.PipelineRun{}, "id = ?", activeRun.ID).Error
		_ = db.Unscoped().Where("id IN ?", []string{nodeDef.ID, expiredNodeDef.ID}).Delete(&model.PipelineNode{}).Error
		_ = db.Unscoped().Delete(&model.Pipeline{}, "id = ?", pl.ID).Error
		_ = db.Unscoped().Delete(&model.ApplicationMember{}, "id = ?", member.ID).Error
		_ = db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID).Error
	})

	// 应用成员仅命中未过期的活跃待审批单
	memberPage, err := repo.List(ctx, PipelineApprovalFilter{
		Status:        model.ApprovalStatusPending,
		MemberUserID:  memberID,
		MemberIsAdmin: false,
		Page:          1,
		PageSize:      20,
	})
	if err != nil {
		t.Fatalf("成员查询待审批失败: %v", err)
	}
	if memberPage.Total != 1 || len(memberPage.Items) != 1 || memberPage.Items[0].ID != activeApproval.ID {
		t.Fatalf("应仅命中活跃未过期审批单，实际 total=%d items=%+v", memberPage.Total, memberPage.Items)
	}
	if memberPage.Items[0].ApplicationName != app.Name || memberPage.Items[0].NodeName != "prod-gate" || memberPage.Items[0].TriggeredBy != "alice" {
		t.Fatalf("关联上下文字段缺失: %+v", memberPage.Items[0])
	}

	// 非成员看不到该应用的审批单（R01）
	strangerPage, err := repo.List(ctx, PipelineApprovalFilter{
		Status:        model.ApprovalStatusPending,
		MemberUserID:  strangerID,
		MemberIsAdmin: false,
		Page:          1,
		PageSize:      20,
	})
	if err != nil {
		t.Fatalf("非成员查询失败: %v", err)
	}
	if strangerPage.Total != 0 {
		t.Fatalf("非成员不应看到他人应用的 DAG 审批单，实际 total=%d", strangerPage.Total)
	}
}
