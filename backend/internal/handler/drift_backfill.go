package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/middleware"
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
	out, err := h.svc.DriftBackfillPreview(c.Request.Context(), in)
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
	commit, err := h.svc.DriftBackfillCommit(c.Request.Context(), in, middleware.GetUser(c).Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"commit_id": commit})
}
