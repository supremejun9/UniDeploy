package service

import (
	"context"
	"errors"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
)

// validateDockerfileSource 应用 Dockerfile 三选一来源校验与归一化：
//   - repo（默认，空值归一化为 repo）：仅保留 dockerfile_path，清空模板与 inline
//   - template：模板必须存在且参数通过 schema 校验（保存时前置拦截，构建期不报参数错）
//   - inline：内容非空且含 FROM；清空模板字段
//
// 直接修改 app 字段（含清空动作），调用方保存即可落库
func (s *ApplicationService) validateDockerfileSource(ctx context.Context, app *model.Application) error {
	source := strings.TrimSpace(app.DockerfileSource)
	switch source {
	case "", model.DockerfileSourceRepo:
		app.DockerfileSource = model.DockerfileSourceRepo
		app.BuildTemplateID = ""
		app.BuildTemplateVersion = 0
		// 归一化为空 map 而非 nil：build_template_params 列 NOT NULL，nil 落库触发 23502
		app.BuildTemplateParams = map[string]string{}
		app.DockerfileInline = ""
		// 空路径归一化为默认值（对齐 BeforeCreate 兜底，存量应用零迁移）
		if strings.TrimSpace(app.DockerfilePath) == "" {
			app.DockerfilePath = "/Dockerfile"
		}
		return nil
	case model.DockerfileSourceTemplate:
		if s.buildTemplates == nil {
			return errx.Validation("构建模板功能未装配，无法使用平台模板")
		}
		if app.BuildTemplateID == "" {
			return errx.Validation("请选择构建模板")
		}
		if app.BuildTemplateVersion < 0 {
			return errx.Validation("构建模板版本非法")
		}
		tmpl, err := resolveBuildTemplate(ctx, s.buildTemplates, app.BuildTemplateID, app.BuildTemplateVersion)
		if err != nil {
			if errors.Is(err, model.ErrBuildTemplateVersionNotFound) {
				return errx.Validation("所选构建模板版本不存在，请重新选择模板版本")
			}
			if errors.Is(err, model.ErrBuildTemplateNotFound) {
				return errx.Validation("所选构建模板不存在，请重新选择")
			}
			return err
		}
		params := app.BuildTemplateParams
		if params == nil {
			params = map[string]string{}
		}
		if _, err := ResolveTemplateParams(tmpl, params); err != nil {
			return errx.Validation("模板参数校验失败: " + err.Error())
		}
		app.DockerfileSource = model.DockerfileSourceTemplate
		// 版本 0（新绑定/旧客户端缺省）按当前版本解析后回写钉住；显式版本保留
		app.BuildTemplateVersion = tmpl.Version
		app.DockerfileInline = ""
		return nil
	case model.DockerfileSourceInline:
		if strings.TrimSpace(app.DockerfileInline) == "" {
			return errx.Validation("自定义 Dockerfile 内容不能为空")
		}
		if !strings.Contains(app.DockerfileInline, "FROM") {
			return errx.Validation("自定义 Dockerfile 缺少 FROM 指令")
		}
		app.DockerfileSource = model.DockerfileSourceInline
		app.BuildTemplateID = ""
		app.BuildTemplateVersion = 0
		// 同上：nil 违反 build_template_params NOT NULL
		app.BuildTemplateParams = map[string]string{}
		return nil
	default:
		return errx.Validation("Dockerfile 来源非法（repo/template/inline）: " + source)
	}
}
