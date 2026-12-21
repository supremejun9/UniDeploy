package service

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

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

const builtinJavaMavenMultiStageDockerfile = `ARG BUILD_BASE_IMAGE
ARG RUNTIME_BASE_IMAGE

FROM ${BUILD_BASE_IMAGE} AS builder
ARG MAVEN_CMD="mvn clean package -Dmaven.test.skip=true -U"
WORKDIR /workspace
COPY . .
RUN sh -c "${MAVEN_CMD}"

FROM ${RUNTIME_BASE_IMAGE}
USER root

ENV JAVA_OPTS="-Xms512m -Xmx1024m"
ENV JVM_TUNING="-XX:+UseG1GC -XX:-OmitStackTraceInFastThrow"
ENV SPRING_OPTS="-Djava.security.egd=file:/dev/./urandom"

RUN addgroup -g 10000 appgroup && \
    adduser -u 10000 -G appgroup -D -s /sbin/nologin appuser

WORKDIR /app
ARG MODULE_PATH=target
ARG JAR_NAME=app
COPY --from=builder /workspace/${MODULE_PATH}/${JAR_NAME}.jar /app/app.jar
RUN chown -R appuser:appgroup /app

USER appuser
EXPOSE 8080/tcp
ENTRYPOINT ["sh", "-c", "exec java $JAVA_OPTS $JVM_TUNING $SPRING_OPTS -jar /app/app.jar"]`

// SeedBuiltin 启动期幂等初始化常用内置构建模板（按名称查找，已存在则跳过）
func (s *BuildTemplateService) SeedBuiltin(ctx context.Context) error {
	seeds := []model.BuildTemplate{
		{
			Name:     "Java Maven 多阶段构建（自定义 JAR）",
			Category: "java",
			Version:  1,
			ParamsSchema: []model.BuildTemplateParam{
				{
					Name:        "MODULE_PATH",
					Description: "Maven 产物目录（多模块填如 hongkong-finance-business/target，单模块默认 target）",
					Default:     "target",
					Required:    false,
				},
				{
					Name:        "JAR_NAME",
					Description: "产物 JAR 文件名（不含 .jar 后缀，如 hongkong-finance-business-1.0.0-SNAPSHOT）",
					Default:     "app",
					Required:    true,
				},
				{
					Name:        "MAVEN_CMD",
					Description: "Maven 编译打包命令",
					Default:     "mvn clean package -Dmaven.test.skip=true -U",
					Required:    false,
				},
			},
			Content:   builtinJavaMavenMultiStageDockerfile,
			IsBuiltin: true,
			Remarks:   "Maven 编译镜像 + Alpine JDK 运行镜像两阶段构建，非 root appuser(10000) 运行，支持按环境环境变量覆盖 JAVA_OPTS / SPRING_OPTS",
			CreatedBy: "system",
		},
	}
	for i := range seeds {
		exists, err := s.templates.ExistsByName(ctx, seeds[i].Name, "")
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		tmpl := seeds[i]
		if err := s.templates.CreateWithSnapshot(ctx, &tmpl); err != nil {
			return err
		}
	}
	return nil
}

// BuildTemplateVersionOption 模板版本快照选项：应用表单按钉住版本渲染参数表单用
type BuildTemplateVersionOption struct {
	Version      int                        `json:"version"`
	ParamsSchema []model.BuildTemplateParam `json:"params_schema"`
	Remarks      string                     `json:"remarks,omitempty"`
	CreatedAt    time.Time                  `json:"created_at"`
}

// BuildTemplateOption 应用表单模板下拉选项：不含正文（正文经 Preview 按需取），
// 带参数 schema 供前端渲染动态参数表单；versions 提供各历史版本参数 schema
// 供按钉住版本渲染（缺省时前端回退当前 params_schema）
type BuildTemplateOption struct {
	ID           string                       `json:"id"`
	Name         string                       `json:"name"`
	Category     string                       `json:"category"`
	Version      int                          `json:"version"`
	IsBuiltin    bool                         `json:"is_builtin"`
	ParamsSchema []model.BuildTemplateParam   `json:"params_schema"`
	Versions     []BuildTemplateVersionOption `json:"versions,omitempty"`
}

// ListOptions 应用表单下拉（登录即可读取）
func (s *BuildTemplateService) ListOptions(ctx context.Context) ([]BuildTemplateOption, error) {
	templates, err := s.templates.List(ctx)
	if err != nil {
		return nil, err
	}
	allVersions, err := s.templates.ListAllVersions(ctx)
	if err != nil {
		return nil, err
	}
	versionsByTemplate := make(map[string][]BuildTemplateVersionOption, len(templates))
	for _, v := range allVersions {
		versionsByTemplate[v.TemplateID] = append(versionsByTemplate[v.TemplateID], BuildTemplateVersionOption{
			Version:      v.Version,
			ParamsSchema: v.ParamsSchema,
			Remarks:      v.Remarks,
			CreatedAt:    v.CreatedAt,
		})
	}
	out := make([]BuildTemplateOption, 0, len(templates))
	for _, t := range templates {
		versions := versionsByTemplate[t.ID]
		hasCurrent := false
		for _, v := range versions {
			if v.Version == t.Version {
				hasCurrent = true
				break
			}
		}
		// 历史/直建模板缺少当前版本快照时用模板当前字段兜底，保证参数表单可取
		if !hasCurrent {
			versions = append(versions, BuildTemplateVersionOption{
				Version:      t.Version,
				ParamsSchema: t.ParamsSchema,
				Remarks:      t.Remarks,
				CreatedAt:    t.UpdatedAt,
			})
		}
		sort.Slice(versions, func(i, j int) bool { return versions[i].Version > versions[j].Version })
		out = append(out, BuildTemplateOption{
			ID:           t.ID,
			Name:         t.Name,
			Category:     t.Category,
			Version:      t.Version,
			IsBuiltin:    t.IsBuiltin,
			ParamsSchema: t.ParamsSchema,
			Versions:     versions,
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
	if err := s.templates.CreateWithSnapshot(ctx, tmpl); err != nil {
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
	bump := in.Content != nil || in.ParamsSchema != nil
	if bump {
		tmpl.Version++
	}
	if err := s.templates.UpdateWithSnapshot(ctx, tmpl, bump); err != nil {
		return nil, err
	}
	return tmpl, nil
}

// ListVersions 模板版本快照历史（新版本在前），设置页版本记录用
func (s *BuildTemplateService) ListVersions(ctx context.Context, id string) ([]model.BuildTemplateVersion, error) {
	if _, err := s.findTemplate(ctx, id); err != nil {
		return nil, err
	}
	versions, err := s.templates.ListVersions(ctx, id)
	if err != nil {
		return nil, err
	}
	if versions == nil {
		versions = []model.BuildTemplateVersion{}
	}
	return versions, nil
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

// resolveBuildTemplate 按「模板 ID + 钉住版本号」解析模板快照：
//   - pinnedVersion <= 0：兼容历史数据/旧客户端回退当前模板（保存路径会回写当前版本号钉住）
//   - pinnedVersion > 0：优先取版本快照（模板后续升级不影响）；快照缺失时仅允许
//     「模板仍存在且当前版本号一致」兜底（迁移前直建/测试夹具），否则返回版本不存在
//
// 返回的错误为 model.ErrBuildTemplateNotFound / ErrBuildTemplateVersionNotFound 哨兵，
// 或仓储层原始错误
func resolveBuildTemplate(ctx context.Context, repo *repository.BuildTemplateRepository, templateID string, pinnedVersion int) (*model.BuildTemplate, error) {
	if pinnedVersion < 0 {
		return nil, model.ErrBuildTemplateVersionNotFound
	}
	current, curErr := repo.FindByID(ctx, templateID)
	if curErr != nil {
		if !errors.Is(curErr, model.ErrBuildTemplateNotFound) {
			return nil, curErr
		}
		current = nil
	}
	if pinnedVersion == 0 {
		if current == nil {
			return nil, model.ErrBuildTemplateNotFound
		}
		return current, nil
	}
	snap, snapErr := repo.FindVersion(ctx, templateID, pinnedVersion)
	if snapErr == nil {
		out := &model.BuildTemplate{
			ID:           templateID,
			Version:      snap.Version,
			ParamsSchema: snap.ParamsSchema,
			Content:      snap.Content,
			Remarks:      snap.Remarks,
			CreatedBy:    snap.CreatedBy,
		}
		if current != nil {
			out.Name = current.Name
			out.Category = current.Category
			out.IsBuiltin = current.IsBuiltin
		}
		return out, nil
	}
	if !errors.Is(snapErr, model.ErrBuildTemplateVersionNotFound) {
		return nil, snapErr
	}
	if current != nil && current.Version == pinnedVersion {
		return current, nil
	}
	if current == nil {
		return nil, model.ErrBuildTemplateNotFound
	}
	return nil, model.ErrBuildTemplateVersionNotFound
}
