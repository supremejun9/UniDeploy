package middleware

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/response"
	"go.uber.org/zap"
)

// PermissionChecker 权限校验的最小接口（由 service.PermissionService 实现）
type PermissionChecker interface {
	HasPermission(ctx context.Context, userID, perm string) (bool, error)
}

// PermissionGuard 基于细粒度权限的访问控制：
// RequirePermission(perm) 校验当前用户（有效角色权限并集）是否包含指定权限。
// admin 内置角色拥有全部权限；未分配自定义角色的用户回退 users.role 内置映射。
type PermissionGuard struct {
	svc PermissionChecker
}

func NewPermissionGuard(svc PermissionChecker) *PermissionGuard {
	return &PermissionGuard{svc: svc}
}

func (g *PermissionGuard) Require(perm string) gin.HandlerFunc {
	return func(c *gin.Context) {
		user := GetUser(c)
		ok, err := g.svc.HasPermission(c.Request.Context(), user.ID, perm)
		if err != nil {
			// 底层错误（DB 异常等）只记日志，不透传客户端
			logger.L.Error("权限校验失败",
				zap.String("user_id", user.ID), zap.String("perm", perm), zap.Error(err))
			response.Fail(c, errx.Internal("权限校验服务暂不可用，请稍后重试"))
			return
		}
		if ok {
			c.Next()
			return
		}
		response.Fail(c, errx.Forbidden("缺少权限: "+perm))
	}
}

// Has 非中断式权限检查（供 handler 内做条件授权，如 prod 环境 Pod exec）
func (g *PermissionGuard) Has(c *gin.Context, perm string) bool {
	user := GetUser(c)
	ok, err := g.svc.HasPermission(c.Request.Context(), user.ID, perm)
	return err == nil && ok
}

// RequireOpsOrPerm 运维工作台专用门禁：仅放行 admin、ops 或显式持有 fallbackPerm（如 environments:manage）的角色
func (g *PermissionGuard) RequireOpsOrPerm(fallbackPerm string) gin.HandlerFunc {
	return func(c *gin.Context) {
		user := GetUser(c)
		if user.IsOpsOrAdmin() {
			c.Next()
			return
		}
		ok, err := g.svc.HasPermission(c.Request.Context(), user.ID, fallbackPerm)
		if err != nil {
			logger.L.Error("权限校验失败",
				zap.String("user_id", user.ID), zap.String("perm", fallbackPerm), zap.Error(err))
			response.Fail(c, errx.Internal("权限校验服务暂不可用，请稍后重试"))
			return
		}
		if ok {
			c.Next()
			return
		}
		response.Fail(c, errx.Forbidden("该操作仅限运维、管理员或具备环境管理权限的角色执行"))
	}
}
