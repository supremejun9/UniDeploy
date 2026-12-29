package handler

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model" // Swagger response types
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

// PreviewDriftBackfill 漂移回填预览：以集群 live 反推目标 values 并与仓库 diff（只读）
//
//	@Summary		漂移回填预览
//	@Description	按环境名 + ArgoCD 应用名解析平台接管绑定，反推集群 live 为目标 values，附管辖/渲染护栏结论与行级 diff
//	@Tags			仪表盘
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body	service.DriftBackfillRequest	true	"回填预览请求"
//	@Success		200		{object}	response.Envelope{data=service.DriftBackfillPreview}	"成功"
//	@Failure		401		{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/drift/backfill/preview [post]
func (h *ApplicationHandler) PreviewDriftBackfill(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	var in service.DriftBackfillRequest
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("请求参数无效"))
		return
	}
	out, err := h.svc.DriftBackfillPreview(c.Request.Context(), in, middleware.GetUser(c).ID, middleware.GetUser(c).IsAdmin())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, out)
}

// CommitDriftBackfill 漂移回填提交：把预览确认过的目标 values 写回 Git（乐观锁 + 双重门禁）
//
//	@Summary		漂移回填提交
//	@Description	以集群为准回填 Git：重算目标 values 与预览内容比对一致后，经审批门禁、应用写互斥、仓库锁与乐观锁提交
//	@Tags			仪表盘
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body	service.DriftBackfillRequest	true	"回填提交请求（target_content 为预览返回的目标 values 原文）"
//	@Success		200		{object}	response.Envelope{data=map[string]string}	"commit_id"
//	@Failure		401		{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/drift/backfill [post]
func (h *ApplicationHandler) CommitDriftBackfill(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	var in service.DriftBackfillRequest
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("请求参数无效或内容过大"))
		return
	}
	user := middleware.GetUser(c)
	res, err := h.svc.DriftBackfillCommit(c.Request.Context(), in, user.Username, user.ID, user.IsAdmin())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// GetDriftAttribution 漂移归因：按 managedFields 分析漂移应用工作负载的写入者（只读）
//
//	@Summary		漂移归因
//	@Description	解析 ArgoCD 应用对应的 live Deployment，按 managedFields 字段所有权归因写入来源，旁路写入命中给出嫌疑写入者与改动字段
//	@Tags			仪表盘
//	@Produce		json
//	@Security		BearerAuth
//	@Param			environment	query		string	true	"环境名"
//	@Param			application	query		string	true	"ArgoCD 应用名"
//	@Success		200			{object}	response.Envelope{data=service.DriftAttributionResult}	"成功"
//	@Failure		401			{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/dashboard/drift/attribution [get]
func (h *ApplicationHandler) GetDriftAttribution(c *gin.Context) {
	environment := strings.TrimSpace(c.Query("environment"))
	application := strings.TrimSpace(c.Query("application"))
	if environment == "" || application == "" {
		response.Fail(c, errx.Validation("environment 与 application 必填"))
		return
	}
	out, err := h.svc.DriftAttribution(c.Request.Context(), environment, application, middleware.GetUser(c).ID, middleware.GetUser(c).IsAdmin())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, out)
}

// PutTakeoverIgnoreFields 接管设置：更新免管字段列表（合并 checksum 免管后透传 ArgoCD ignoreDifferences）
//
//	@Summary		更新接管免管字段
//	@Description	校验 JSON Pointer 字段列表，合并 checksum/* 注解免管后写入 ArgoCD Application spec.ignoreDifferences 并持久化接管绑定；这些字段不再参与漂移检测
//	@Tags			应用管理
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path	string						true	"应用 ID"
//	@Param			request	body	service.TakeoverIgnoreFieldsRequest	true	"免管字段列表（整体覆写）"
//	@Success		200		{object}	response.Envelope{data=model.GitOpsBinding}	"更新后的 GitOps 绑定"
//	@Failure		401		{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/applications/{id}/takeover/ignore-fields [put]
func (h *ApplicationHandler) PutTakeoverIgnoreFields(c *gin.Context) {
	h.PutGitOpsIgnoreFields(c)
}

// GetGitOpsIgnoreFields 读取应用在指定环境的 ArgoCD 免管字段列表（支持接管与已毕业 GitOps 应用）
func (h *ApplicationHandler) GetGitOpsIgnoreFields(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	out, err := h.svc.GetGitOpsIgnoreFields(c.Request.Context(), c.Param("id"), c.Query("environment_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, out)
}

// PutGitOpsIgnoreFields 更新应用在指定环境的 ArgoCD 免管字段列表（支持接管与已毕业 GitOps 应用）
func (h *ApplicationHandler) PutGitOpsIgnoreFields(c *gin.Context) {
	if !h.requireManageable(c, c.Param("id")) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	var in service.TakeoverIgnoreFieldsRequest
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("请求参数无效"))
		return
	}
	envID := strings.TrimSpace(in.EnvironmentID)
	if envID == "" {
		envID = strings.TrimSpace(c.Query("environment_id"))
	}
	user := middleware.GetUser(c)
	if err := h.svc.CheckEnvPermission(c.Request.Context(), c.Param("id"), envID, user, service.EnvActionEditConfig); err != nil {
		response.Fail(c, err)
		return
	}
	out, err := h.svc.UpdateGitOpsIgnoreFields(c.Request.Context(), c.Param("id"), envID, in.Fields, false)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, out)
}

// AppendDriftIgnoreFields 漂移抽屉一键将指定字段追加到 ArgoCD ignoreDifferences
func (h *ApplicationHandler) AppendDriftIgnoreFields(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	var in service.DriftIgnoreFieldsRequest
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("请求参数无效"))
		return
	}
	user := middleware.GetUser(c)
	if err := h.svc.CheckDriftEnvPermission(c.Request.Context(), in.Environment, in.Application, user, service.EnvActionEditConfig); err != nil {
		response.Fail(c, err)
		return
	}
	out, err := h.svc.AppendDriftIgnoreFields(c.Request.Context(), in, user.ID, user.IsAdmin())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, out)
}
