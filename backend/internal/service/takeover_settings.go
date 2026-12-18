package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
)

// 漂移治理配套：接管设置的差异免管（ignoreDifferences）。
// 用户在应用详情按应用显式配置 JSON Pointer 字段列表（默认空），平台合并
// checksum/* 注解免管后透传 ArgoCD Application spec.ignoreDifferences；
// 这些字段不再参与漂移检测（Rancher live-only 元数据等）。

// TakeoverIgnoreFieldsRequest 免管字段整体覆写请求（空列表 = 清空免管）
type TakeoverIgnoreFieldsRequest struct {
	Fields []string `json:"fields"`
}

// UpdateTakeoverIgnoreFields 更新接管应用的免管字段列表：
// 校验 → 应用写互斥 → 合并清单写 ArgoCD（行为生效）→ 落库（配置留痕，审计由路由层记录）。
// ArgoCD 写入失败时数据库不动，保证「配置了即已生效」
func (s *ApplicationService) UpdateTakeoverIgnoreFields(ctx context.Context, appID string, fields []string) (*model.TakeoverBinding, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, errx.Validation("应用 ID 必填")
	}
	fields = normalizeIgnoreFields(fields)
	if err := takeover.ValidateIgnoreFields(fields); err != nil {
		return nil, errx.Validation(err.Error())
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	b := app.Takeover
	if b == nil || b.Status != model.TakeoverBindingStatusRegistered {
		return nil, errx.Validation("该应用不是已登记接管状态，不能配置免管字段")
	}
	env, err := s.envs.FindByID(ctx, b.EnvironmentID)
	if err != nil {
		return nil, err
	}
	if env == nil {
		return nil, errx.NotFound("接管绑定的环境不存在")
	}
	deadline := time.Now().Add(60 * time.Second)
	_, release, err := claimApplicationWrite(ctx, s.apps, app.ID, deadline, false)
	if err != nil {
		return nil, err
	}
	defer release()

	client, err := s.driftArgoClient(env)
	if err != nil {
		return nil, err
	}
	name := b.ArgoCDApplication
	// 读-合并-写带冲突重试：409 表示他人已先写入（resourceVersion 过期），
	// 重取最新清单再次合并；跨副本/外部修改靠重试收敛
	var pushErr error
	for i := 0; i < 3; i++ {
		// 项目域 Token 读应用必须带 project 参数，否则 ArgoCD 恒返 403
		// （且缺失应用也返 403 而非 404，ErrApplicationNotFound 分支会失效）
		var manifest map[string]any
		if b.Project != "" {
			manifest, err = client.GetApplicationInProject(ctx, name, b.Project)
		} else {
			manifest, err = client.GetApplication(ctx, name)
		}
		if err != nil {
			// ErrApplicationAbsent 包装了 ErrApplicationNotFound，errors.Is 两者均命中
			if errors.Is(err, argocd.ErrApplicationNotFound) {
				return nil, errx.Conflict("ArgoCD 接管应用不存在或已被删除，请先核实应用归属")
			}
			return nil, errx.ServiceUnavailableDetail("无法读取 ArgoCD 应用清单: ", err)
		}
		if err := takeover.MergeIgnoreDifferences(manifest, fields); err != nil {
			return nil, errx.Validation(err.Error())
		}
		pushErr = client.PutApplication(ctx, name, manifest)
		if pushErr == nil || !errors.Is(pushErr, argocd.ErrConflict) {
			break
		}
	}
	if pushErr != nil {
		return nil, errx.ServiceUnavailableDetail("写入 ArgoCD 应用清单失败: ", pushErr)
	}
	return s.takeovers.UpdateTakeoverIgnoreFields(ctx, app.ID, fields)
}

// normalizeIgnoreFields 去空白、去空项；不排序去重（MergeIgnoreDifferences 统一处理）
func normalizeIgnoreFields(fields []string) []string {
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}
