package dashboard

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/pkg/response"
)

// Handler 仪表盘只读聚合接口（登录即可访问）
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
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
	items, err := h.svc.Activity(c.Request.Context())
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
	items, err := h.svc.Environments(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

// Trends
//
//	@Summary		部署/构建趋势
//	@Description	近 7 天部署与构建数量按天分组，无数据日期补 0
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=dashboard.TrendsResult}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/trends [get]
func (h *Handler) Trends(c *gin.Context) {
	result, err := h.svc.Trends(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}
