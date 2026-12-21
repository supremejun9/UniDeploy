package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/pipeline/sshtest"
	"github.com/unideploy/unideploy/pkg/response"
)

// PipelineSSHHandler ssh_deploy 节点连通性测试：编辑器「测试连接」入口，
// 集群内探测目标机 ssh 可达性（按操作人限流，写入审计）
type PipelineSSHHandler struct {
	svc *sshtest.Service
}

func NewPipelineSSHHandler(svc *sshtest.Service) *PipelineSSHHandler {
	return &PipelineSSHHandler{svc: svc}
}

// TestConnection
//
//	@Summary		ssh_deploy 节点连通性测试
//	@Description	集群内拉起一次性探测 Job 验证 ssh 凭证能否连上目标机，同步返回结果
//	@Tags			流水线
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		sshtest.SSHTestRequest	true	"ssh 连接配置"
//	@Success		200		{object}	response.Envelope		"连接成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"配置非法"
//	@Failure		500		{object}	response.ErrorEnvelope	"连接失败或探测超时"
//	@Router			/api/v1/pipelines/ssh/test [post]
func (h *PipelineSSHHandler) TestConnection(c *gin.Context) {
	var req sshtest.SSHTestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, err)
		return
	}
	if err := h.svc.Test(c.Request.Context(), middleware.GetUser(c).ID, req); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"success": true})
}
