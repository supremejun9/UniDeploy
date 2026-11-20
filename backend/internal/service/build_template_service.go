package service

import (
	"context"
	"errors"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// BuildTemplateService 平台托管 Dockerfile 模板管理（settings:manage）
type BuildTemplateService struct {
	templates *repository.BuildTemplateRepository
}

func NewBuildTemplateService(templates *repository.BuildTemplateRepository) *BuildTemplateService {
	return &BuildTemplateService{templates: templates}
}

// List 返回模板列表
func (s *BuildTemplateService) List(ctx context.Context) ([]model.BuildTemplate, error) {
	return s.templates.List(ctx)
}

// BuildTemplateOption 应用表单模板下拉选项：不含正文（正文经 Preview 按需取），
// 带参数 schema 供前端渲染动态参数表单
type BuildTemplateOption struct {
	ID           string                     `json:"id"`
	Name         string                     `json:"name"`
	Category     string                     `json:"category"`
	Version      int                        `json:"version"`
	IsBuiltin    bool                       `json:"is_builtin"`
	ParamsSchema []model.BuildTemplateParam `json:"params_schema"`
}

// ListOptions 应用表单下拉（登录即可读取）
func (s *BuildTemplateService) ListOptions(ctx context.Context) ([]BuildTemplateOption, error) {
	templates, err := s.templates.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]BuildTemplateOption, 0, len(templates))
	for _, t := range templates {
		out = append(out, BuildTemplateOption{
			ID:           t.ID,
			Name:         t.Name,
			Category:     t.Category,
			Version:      t.Version,
			IsBuiltin:    t.IsBuiltin,
			ParamsSchema: t.ParamsSchema,
		})
	}
	return out, nil
}

// SaveBuildTemplateInput 创建输入；Update 复用（指针字段见 UpdateBuildTemplateInput）
type SaveBuildTemplateInput struct {
	Name         string
	Category     string
	ParamsSchema []model.BuildTemplateParam
	Content      string
	Remarks      string
}

// normalizeParams 清洗参数清单：去空白、按名称去重保序
func normalizeParams(params []model.BuildTemplateParam) []model.BuildTemplateParam {
	out := make([]model.BuildTemplateParam, 0, len(params))
	seen := map[string]bool{}
	for _, p := range params {
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" || seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		p.Description = strings.TrimSpace(p.Description)
		p.Default = strings.TrimSpace(p.Default)
		out = append(out, p)
	}
	return out
}

func validateBuildTemplateInput(in SaveBuildTemplateInput) error {
	if in.Name == "" {
		return errx.Validation("模板名称不能为空")
	}
	params := normalizeParams(in.ParamsSchema)
	if err := ValidateTemplateContent(in.Content, params); err != nil {
		return errx.Validation(err.Error())
	}
	if declared := declaredArgs(in.Content); len(params) > 0 {
		for _, p := range params {
			if !declared[p.Name] {
				return errx.Validation("参数 " + p.Name + " 未在模板正文声明 ARG")
			}
		}
	}
	return nil
}

// Create 新建模板（版本从 1 起）
func (s *BuildTemplateService) Create(ctx context.Context, in SaveBuildTemplateInput, createdBy string) (*model.BuildTemplate, error) {
	in.Name = trim(in.Name)
	in.Category = trim(in.Category)
	in.Remarks = trim(in.Remarks)
	in.ParamsSchema = normalizeParams(in.ParamsSchema)
	if err := validateBuildTemplateInput(in); err != nil {
		return nil, err
	}
	if exists, err := s.templates.ExistsByName(ctx, in.Name, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("模板名称已存在: " + in.Name)
	}
	tmpl := &model.BuildTemplate{
		Name:         in.Name,
		Category:     in.Category,
		Version:      1,
		ParamsSchema: in.ParamsSchema,
		Content:      in.Content,
		Remarks:      in.Remarks,
		CreatedBy:    createdBy,
	}
	if err := s.templates.Create(ctx, tmpl); err != nil {
		return nil, err
	}
	return tmpl, nil
}

// UpdateBuildTemplateInput 部分更新；内容变更时版本号 +1
type UpdateBuildTemplateInput struct {
	Name         *string
	Category     *string
	ParamsSchema *[]model.BuildTemplateParam
	Content      *string
	Remarks      *string
}

// Update 更新模板：Content 或 ParamsSchema 变更即升版本（应用按「ID+版本」快照，
// 升版本后应用侧可感知需要跟随）。名称/备注等元数据变更不升版本
func (s *BuildTemplateService) Update(ctx context.Context, id string, in UpdateBuildTemplateInput) (*model.BuildTemplate, error) {
	tmpl, err := s.findTemplate(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		tmpl.Name = trim(*in.Name)
	}
	if in.Category != nil {
		tmpl.Category = trim(*in.Category)
	}
	if in.Content != nil {
		tmpl.Content = *in.Content
	}
	if in.ParamsSchema != nil {
		tmpl.ParamsSchema = normalizeParams(*in.ParamsSchema)
	}
	if in.Remarks != nil {
		tmpl.Remarks = trim(*in.Remarks)
	}
	if err := validateBuildTemplateInput(SaveBuildTemplateInput{
		Name:         tmpl.Name,
		Category:     tmpl.Category,
		ParamsSchema: tmpl.ParamsSchema,
		Content:      tmpl.Content,
		Remarks:      tmpl.Remarks,
	}); err != nil {
		return nil, err
	}
	if exists, err := s.templates.ExistsByName(ctx, tmpl.Name, id); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("模板名称已存在: " + tmpl.Name)
	}
	if in.Content != nil || in.ParamsSchema != nil {
		tmpl.Version++
	}
	if err := s.templates.Update(ctx, tmpl); err != nil {
		return nil, err
	}
	return tmpl, nil
}

// Delete 删除模板；内置模板不可删，被应用绑定时拒绝
func (s *BuildTemplateService) Delete(ctx context.Context, id string) error {
	tmpl, err := s.findTemplate(ctx, id)
	if err != nil {
		return err
	}
	if tmpl.IsBuiltin {
		return errx.Conflict("内置模板不可删除，可在编辑中调整内容出 v2")
	}
	bound, err := s.templates.CountBoundApplications(ctx, id)
	if err != nil {
		return err
	}
	if bound > 0 {
		return errx.Conflict("模板已被应用构建配置引用，请先在应用中更换 Dockerfile 来源")
	}
	if err := s.templates.Delete(ctx, id); err != nil {
		if errors.Is(err, model.ErrBuildTemplateNotFound) {
			return errx.NotFound("构建模板不存在")
		}
		return err
	}
	return nil
}

// TemplatePreview 模板试渲染预览：正文 + 将注入的 build-arg 键值
type TemplatePreview struct {
	Content   string            `json:"content"`
	BuildArgs map[string]string `json:"build_args"`
}

// Preview 按「模板正文 + 参数」做构建预演校验并返回注入的 build-arg
func (s *BuildTemplateService) Preview(ctx context.Context, id string, params map[string]string) (*TemplatePreview, error) {
	tmpl, err := s.findTemplate(ctx, id)
	if err != nil {
		return nil, err
	}
	resolved, err := ResolveTemplateParams(tmpl, params)
	if err != nil {
		return nil, errx.Validation(err.Error())
	}
	return &TemplatePreview{Content: tmpl.Content, BuildArgs: resolved}, nil
}

func (s *BuildTemplateService) findTemplate(ctx context.Context, id string) (*model.BuildTemplate, error) {
	tmpl, err := s.templates.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrBuildTemplateNotFound) {
			return nil, errx.NotFound("构建模板不存在")
		}
		return nil, err
	}
	return tmpl, nil
}
