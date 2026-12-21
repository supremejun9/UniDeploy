package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type DeployHostHandler struct {
	svc *service.DeployHostService
}

func NewDeployHostHandler(svc *service.DeployHostService) *DeployHostHandler {
	return &DeployHostHandler{svc: svc}
}

type CreateDeployHostRequest struct {
	Name       string   `json:"name" binding:"required"`
	Host       string   `json:"host" binding:"required"`
	Port       int      `json:"port"`
	Username   string   `json:"username" binding:"required"`
	AuthType   string   `json:"auth_type"`
	Password   string   `json:"password"`
	PrivateKey string   `json:"private_key"`
	KnownHosts string   `json:"known_hosts"`
	Tags       []string `json:"tags"`
	Remarks    string   `json:"remarks"`
}

type UpdateDeployHostRequest struct {
	Name       *string   `json:"name"`
	Host       *string   `json:"host"`
	Port       *int      `json:"port"`
	Username   *string   `json:"username"`
	AuthType   *string   `json:"auth_type"`
	Password   *string   `json:"password"`
	PrivateKey *string   `json:"private_key"`
	KnownHosts *string   `json:"known_hosts"`
	Tags       *[]string `json:"tags"`
	Remarks    *string   `json:"remarks"`
}

func (h *DeployHostHandler) List(c *gin.Context) {
	hosts, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, hosts)
}

func (h *DeployHostHandler) ListOptions(c *gin.Context) {
	options, err := h.svc.ListOptions(c.Request.Context(), c.Query("env_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, options)
}

func (h *DeployHostHandler) Create(c *gin.Context) {
	var req CreateDeployHostRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	host, err := h.svc.Create(c.Request.Context(), service.SaveDeployHostInput{
		Name:       req.Name,
		Host:       req.Host,
		Port:       req.Port,
		Username:   req.Username,
		AuthType:   req.AuthType,
		Password:   req.Password,
		PrivateKey: req.PrivateKey,
		KnownHosts: req.KnownHosts,
		Tags:       req.Tags,
		Remarks:    req.Remarks,
	}, c.GetString(middleware.CtxUserID))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, host)
}

func (h *DeployHostHandler) Update(c *gin.Context) {
	var req UpdateDeployHostRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	host, err := h.svc.Update(c.Request.Context(), c.Param("id"), service.UpdateDeployHostInput{
		Name:       req.Name,
		Host:       req.Host,
		Port:       req.Port,
		Username:   req.Username,
		AuthType:   req.AuthType,
		Password:   req.Password,
		PrivateKey: req.PrivateKey,
		KnownHosts: req.KnownHosts,
		Tags:       req.Tags,
		Remarks:    req.Remarks,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, host)
}

func (h *DeployHostHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *DeployHostHandler) TestConnection(c *gin.Context) {
	res, err := h.svc.TestConnection(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}
