package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// 流水线全局变量经配置接口持久化（P1-3）：Variables 为 nil 时保留存量
// （向后兼容不带 variables 字段的旧调用方），非 nil 时全量覆盖
func TestUpsertPipelineVariables(t *testing.T) {
	db := testServiceDB(t)
	tx := db.Begin()
	defer tx.Rollback()
	app := model.Application{Name: fmt.Sprintf("var-pipeline-%d", time.Now().UnixNano()), CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewPipelineService(repository.NewApplicationRepository(tx), repository.NewPipelineRepository(tx), newFakePipelineProvider())
	ctx := context.Background()

	// 创建时写入变量
	vars := model.ParamMap{"IMAGE_REF": "harbor.local/app:v1", "DEPLOY_HOST": "192.168.1.10"}
	p1, created, err := svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{Provider: model.PipelineProviderDAG, Variables: &vars})
	if err != nil || !created {
		t.Fatalf("带变量创建流水线失败: created=%v err=%v", created, err)
	}
	if p1.Variables["IMAGE_REF"] != "harbor.local/app:v1" || p1.Variables["DEPLOY_HOST"] != "192.168.1.10" {
		t.Fatalf("创建时变量未持久化: %v", p1.Variables)
	}

	// 更新不带 variables（nil）：保留存量变量（旧客户端兼容）
	p2, created2, err := svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{Provider: model.PipelineProviderDAG})
	if err != nil || created2 {
		t.Fatalf("无变量更新失败: created=%v err=%v", created2, err)
	}
	if p2.Variables["IMAGE_REF"] != "harbor.local/app:v1" {
		t.Fatalf("nil variables 误清空存量: %v", p2.Variables)
	}

	// 更新显式空 map：全量清空
	empty := model.ParamMap{}
	p3, _, err := svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{Provider: model.PipelineProviderDAG, Variables: &empty})
	if err != nil {
		t.Fatalf("空变量更新失败: %v", err)
	}
	if len(p3.Variables) != 0 {
		t.Fatalf("显式空 map 未清空变量: %v", p3.Variables)
	}

	// 变量覆盖：提交新集合全量替换
	next := model.ParamMap{"ONLY": "new"}
	p4, _, err := svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{Provider: model.PipelineProviderDAG, Variables: &next})
	if err != nil {
		t.Fatalf("变量覆盖更新失败: %v", err)
	}
	if len(p4.Variables) != 1 || p4.Variables["ONLY"] != "new" {
		t.Fatalf("变量未按全量覆盖语义更新: %v", p4.Variables)
	}

	// 空 key 拒绝
	bad := model.ParamMap{"": "x"}
	if _, _, err := svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{Provider: model.PipelineProviderDAG, Variables: &bad}); err == nil {
		t.Fatal("空变量名被接受")
	}
}
