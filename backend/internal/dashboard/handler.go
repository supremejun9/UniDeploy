package dashboard

import (
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

// Handler 仪表盘只读聚合接口（登录即可访问）
type Handler struct {
	svc       *Service
	resources *resourceSampler
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc, resources: newResourceSampler()}
}

// Health
//
//	@Summary		交付健康度
//	@Description	四维加权合成 0-100 健康分（构建稳定性/部署成功率/审批时效 4h SLA/GitOps 一致性），权重为平台运行参数；附上一窗口分数
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=dashboard.HealthResult}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/health [get]
func (h *Handler) Health(c *gin.Context) {
	result, err := h.svc.Health(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// FailureReasons
//
//	@Summary		失败原因分布
//	@Description	近 N 小时构建与部署失败原因归一化合并计数（默认 24h，上限 720h）
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hours	query	int	false	"统计小时数（默认 24，范围 1-720）"
//	@Success		200		{object}	response.Envelope{data=dashboard.FailureReasonsResult}	"成功"
//	@Failure		401		{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/failure-reasons [get]
func (h *Handler) FailureReasons(c *gin.Context) {
	hours := 0
	if raw := c.Query("hours"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			response.Fail(c, errx.Validation("hours 必须为正整数"))
			return
		}
		hours = n
	}
	result, err := h.svc.FailureReasons(c.Request.Context(), hours)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Heatmap
//
//	@Summary		发布时段热力图
//	@Description	部署记录按 4 小时 × 星期分桶计数（默认 14 天，范围 1-30）
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Param			days	query	int	false	"统计天数（默认 14，范围 1-30）"
//	@Success		200		{object}	response.Envelope{data=dashboard.HeatmapResult}	"成功"
//	@Failure		401		{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/heatmap [get]
func (h *Handler) Heatmap(c *gin.Context) {
	days := 0
	if raw := c.Query("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			response.Fail(c, errx.Validation("days 必须为正整数"))
			return
		}
		days = n
	}
	result, err := h.svc.Heatmap(c.Request.Context(), days)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Overview
//
//	@Summary		仪表盘全局概览
//	@Description	应用总数、今日部署/构建数量与成功率、近 30 天平均耗时
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=dashboard.OverviewResult}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/overview [get]
func (h *Handler) Overview(c *gin.Context) {
	result, err := h.svc.Overview(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Activity
//
//	@Summary		最近活动
//	@Description	合并部署与构建记录，按时间倒序返回最近 20 条
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]dashboard.ActivityItem}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/activity [get]
func (h *Handler) Activity(c *gin.Context) {
	user := middleware.GetUser(c)
	items, err := h.svc.ActivityForUser(c.Request.Context(), user.ID, user.IsAdmin())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

// Environments
//
//	@Summary		环境健康摘要
//	@Description	各环境集群状态（复用连通性测试结果）、Pod 总数、24h 部署数与成功率、Degraded 应用数
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]dashboard.EnvironmentHealth}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/environments [get]
func (h *Handler) Environments(c *gin.Context) {
	user := middleware.GetUser(c)
	items, err := h.svc.EnvironmentsForUser(c.Request.Context(), user.ID, user.IsAdmin())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

// Trends
//
//	@Summary		部署/构建趋势
//	@Description	近 N 天部署与构建数量按天分组，无数据日期补 0（默认 7 天，范围 1-30）
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Param			days	query	int	false	"统计天数（默认 7，范围 1-30）"
//	@Success		200	{object}	response.Envelope{data=dashboard.TrendsResult}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/trends [get]
func (h *Handler) Trends(c *gin.Context) {
	days := defaultTrendDays
	if raw := c.Query("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			response.Fail(c, errx.Validation("days 必须为正整数"))
			return
		}
		days = n
	}
	result, err := h.svc.Trends(c.Request.Context(), days)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// DORA
//
//	@Summary		DORA 四指标
//	@Description	部署频率、变更前置时长（lead time，近似口径见响应 methodology 字段）、MTTR、变更失败率，附逐日趋势
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Param			days	query	int	false	"统计天数（默认 30，范围 1-90）"
//	@Success		200		{object}	response.Envelope{data=dashboard.DORAResult}	"成功"
//	@Failure		401		{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/dora [get]
func (h *Handler) DORA(c *gin.Context) {
	days := 30
	if raw := c.Query("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			response.Fail(c, errx.Validation("days 必须为正整数"))
			return
		}
		days = n
	}
	result, err := h.svc.DORA(c.Request.Context(), days)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Drift
//
//	@Summary		ArgoCD 漂移检测
//	@Description	聚合全部环境的 OutOfSync 应用列表（60s 缓存）
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=dashboard.DriftSummary}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/drift [get]
func (h *Handler) Drift(c *gin.Context) {
	user := middleware.GetUser(c)
	result, err := h.svc.GetDriftSummaryForUser(c.Request.Context(), user.ID, user.IsAdmin())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Resources
//
// @Summary 程序资源使用情况
// @Description 当前后端进程的 CPU 使用率（100% = 1 核）与 RSS 内存，5 秒采样缓存；不支持或采样失败的指标为 null
// @Tags 仪表盘
// @Produce json
// @Security BearerAuth
// @Success 200 {object} response.Envelope{data=dashboard.ResourceUsage} "成功"
// @Failure 401 {object} response.ErrorEnvelope "未认证"
// @Failure 403 {object} response.ErrorEnvelope "无权访问"
// @Router /api/v1/dashboard/resources [get]
func (h *Handler) Resources(c *gin.Context) {
	response.OK(c, h.resources.sample())
}
