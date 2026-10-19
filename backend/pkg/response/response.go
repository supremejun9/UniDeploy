package response

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

type Envelope struct {
	Code      int         `json:"code"`
	Message   string      `json:"message"`
	Data      interface{} `json:"data,omitempty"`
	Timestamp string      `json:"timestamp"`
}

type ErrorEnvelope struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	Detail    any    `json:"detail,omitempty"`
	Timestamp string `json:"timestamp"`
}

func now() string {
	return time.Now().UTC().Format(time.RFC3339)
}

func OK(c *gin.Context, data interface{}) {
	c.JSON(http.StatusOK, Envelope{Code: 0, Message: "success", Data: data, Timestamp: now()})
}

func Created(c *gin.Context, data interface{}) {
	c.JSON(http.StatusCreated, Envelope{Code: 0, Message: "success", Data: data, Timestamp: now()})
}

func Fail(c *gin.Context, err error) {
	var appErr *errx.AppError
	if !errors.As(err, &appErr) {
		logger.L.Error("internal error", zap.Error(err))
		appErr = errx.Internal("服务器内部错误")
	}
	c.AbortWithStatusJSON(appErr.HTTPStatus, ErrorEnvelope{Code: appErr.Code, Message: appErr.Message, Detail: appErr.Detail, Timestamp: now()})
}

// FailWithData 错误响应附带安全的数据负载（如失败诊断与追踪编号），
// 数据由调用方保证已脱敏，不走内部错误隐藏逻辑
func FailWithData(c *gin.Context, err error, data interface{}) {
	var appErr *errx.AppError
	if !errors.As(err, &appErr) {
		logger.L.Error("internal error", zap.Error(err))
		appErr = errx.Internal("服务器内部错误")
	}
	c.AbortWithStatusJSON(appErr.HTTPStatus, Envelope{Code: appErr.Code, Message: appErr.Message, Data: data, Timestamp: now()})
}
