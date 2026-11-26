package handler

import (
	"github.com/gin-gonic/gin"

	_ "github.com/unideploy/unideploy/internal/model" // Swagger response types
	"github.com/unideploy/unideploy/pkg/response"
)

// CancelRun
//
//	@Summary		取消 DAG 运行
//	@Description	取消进行中的 DAG 流水线运行：在跑节点转 aborted，未跑节点级联 skipped；仅 provider=dag 且 pending/running 可取消
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string									true	"运行 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=model.PipelineRun}	"已请求取消"
//	@Failure		400	{object}	response.ErrorEnvelope	"非 DAG 运行或已结束"
//	@Failure		404	{object}	response.ErrorEnvelope	"运行记录不存在"
//	@Router			/api/v1/pipeline-runs/{id}/cancel [post]
func (h *PipelineHandler) CancelRun(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	run, err := h.svc.CancelDAGRun(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, run)
}

// RetryRun
//
//	@Summary		重试失败的 DAG 运行
//	@Description	断点续跑重试：已成功节点复用产出跳过，仅重跑失败分支及其下游；仅 provider=dag 且 failed/aborted 可重试
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string									true	"运行 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=model.PipelineRun}	"已触发重试"
//	@Failure		400	{object}	response.ErrorEnvelope	"非 DAG 运行或状态不可重试"
//	@Failure		404	{object}	response.ErrorEnvelope	"运行记录不存在"
//	@Router			/api/v1/pipeline-runs/{id}/retry [post]
func (h *PipelineHandler) RetryRun(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	run, err := h.svc.RetryDAGRun(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, run)
}
