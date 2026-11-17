package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// 生产就绪第 12 项：构建凭证绑定在保存期即校验（与执行期解析同一事实来源）。
// 显式绑定发生在应用流水线配置内——开发者仅能触发（pipelines:trigger），
// 绑定/改绑须 pipelines:configure；直接 API 无法注入凭证（触发入参仅 parameters）。

func TestUpsertPipelineValidatesBuildCredentials(t *testing.T) {
	db := testServiceDB(t)
	tx := db.Begin()
	defer tx.Rollback()
	ctx := context.Background()

	app := model.Application{Name: fmt.Sprintf("cred-bind-%d", time.Now().UnixNano()), CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	cred := &model.BuildCredential{
		Name:   fmt.Sprintf("ut-bc-%d", time.Now().UnixNano()),
		Type:   model.BuildCredentialTypeNpmrc,
		Secret: "registry=https://npm.example.com",
	}
	if err := tx.Create(cred).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewPipelineService(repository.NewApplicationRepository(tx), repository.NewPipelineRepository(tx), newFakePipelineProvider())
	svc.SetBuildCredentials(repository.NewBuildCredentialRepository(tx))

	// 已存在凭证：保存成功
	p, created, err := svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{
		Provider:     model.PipelineProviderNative,
		NativeConfig: model.ParamMap{"build_credential_ids": cred.ID},
	})
	if err != nil || !created {
		t.Fatalf("绑定已存在凭证应保存成功: created=%v err=%v", created, err)
	}
	if p.NativeConfig["build_credential_ids"] != cred.ID {
		t.Fatalf("绑定未持久化: %v", p.NativeConfig)
	}

	// 混入不存在凭证：拒绝（校验错误指名缺失 ID），不落半成品配置
	missing := "00000000-0000-0000-0000-000000000000"
	_, _, err = svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{
		Provider:     model.PipelineProviderNative,
		NativeConfig: model.ParamMap{"build_credential_ids": cred.ID + "," + missing},
	})
	if errx.Code(err) != errx.Code(errx.Validation("")) {
		t.Fatalf("绑定不存在凭证应拒绝(422)，实际: %v", err)
	}
	var kept model.Pipeline
	if err := tx.Where("application_id = ?", app.ID).First(&kept).Error; err != nil {
		t.Fatal(err)
	}
	if kept.NativeConfig["build_credential_ids"] != cred.ID {
		t.Fatalf("被拒保存不得污染存量绑定: %v", kept.NativeConfig)
	}

	// 凭证被删除后再次保存同样拒绝（撤权即失效，与执行期一致）
	if err := tx.Delete(cred).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{
		Provider:     model.PipelineProviderNative,
		NativeConfig: model.ParamMap{"build_credential_ids": cred.ID},
	}); errx.Code(err) != errx.Code(errx.Validation("")) {
		t.Fatalf("绑定已删凭证应拒绝(422)，实际: %v", err)
	}

	// 未装配凭证库：fail-closed，不得静默放行
	bare := NewPipelineService(repository.NewApplicationRepository(tx), repository.NewPipelineRepository(tx), newFakePipelineProvider())
	if _, _, err := bare.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{
		Provider:     model.PipelineProviderNative,
		NativeConfig: model.ParamMap{"build_credential_ids": missing},
	}); errx.Code(err) != errx.Code(errx.ServiceUnavailable("")) {
		t.Fatalf("凭证库未装配应 fail-closed(503)，实际: %v", err)
	}
}
