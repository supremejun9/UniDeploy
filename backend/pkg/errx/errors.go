package errx

import (
	"net/http"
	"strings"

	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

type AppError struct {
	Code       int    `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"-"`
	// Detail 附加结构化信息（如工作负载差异详情），随错误响应透传客户端；
	// 内容由调用方保证已脱敏
	Detail any `json:"-"`
	cause  error
}

// WithDetail 附加结构化详情（链式）
func (e *AppError) WithDetail(detail any) *AppError {
	e.Detail = detail
	return e
}

func (e *AppError) Error() string {
	if e.cause != nil {
		return e.Message + ": " + e.cause.Error()
	}
	return e.Message
}

func (e *AppError) Unwrap() error {
	return e.cause
}

func New(code int, message string, httpStatus int) *AppError {
	return &AppError{Code: code, Message: message, HTTPStatus: httpStatus}
}

func Wrap(code int, message string, httpStatus int, cause error) *AppError {
	return &AppError{Code: code, Message: message, HTTPStatus: httpStatus, cause: cause}
}

func Validation(message string) *AppError {
	return New(40001, message, http.StatusBadRequest)
}

func Unauthorized(message string) *AppError {
	return New(40101, message, http.StatusUnauthorized)
}

func Forbidden(message string) *AppError {
	return New(40301, message, http.StatusForbidden)
}

func NotFound(message string) *AppError {
	return New(40401, message, http.StatusNotFound)
}

func Conflict(message string) *AppError {
	return New(40901, message, http.StatusConflict)
}

// TooManyRequests 请求过于频繁（如登录限流锁定）
func TooManyRequests(message string) *AppError {
	return New(42901, message, http.StatusTooManyRequests)
}

// Code 取业务错误码；非 AppError 返回 0
func Code(err error) int {
	var appErr *AppError
	if As(err, &appErr) {
		return appErr.Code
	}
	return 0
}

// As errors.As 的轻封装（避免调用方重复 import errors 与 errx 判断）
func As(err error, target **AppError) bool {
	for err != nil {
		if e, ok := err.(*AppError); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// IsUnauthorized 判断是否为认证失败类错误（登录限流计数用）
func IsUnauthorized(err error) bool {
	var appErr *AppError
	return As(err, &appErr) && appErr.Code == 40101
}

func Internal(message string) *AppError {
	return New(50001, message, http.StatusInternalServerError)
}

func ServiceUnavailable(message string) *AppError {
	return New(50301, message, http.StatusServiceUnavailable)
}

// clientMessage 规范化脱敏文案：调用点 message 常以冒号空格结尾（供日志引出细节），
// 拼接兜底文案前去掉，避免"调用失败: ，请稍后重试"式破相
func clientMessage(message string) string {
	return strings.TrimRight(message, ":： ")
}

// InternalDetail 记录内部错误细节到日志，返回不含细节的脱敏 500 消息。
// 内部实现细节（连接串/存储键/第三方响应等）只进日志，不透传客户端。
func InternalDetail(message string, err error) *AppError {
	logger.L.Error(message, zap.Error(err))
	return New(50001, clientMessage(message)+"，请稍后重试或联系管理员", http.StatusInternalServerError)
}

// ServiceUnavailableDetail 同 InternalDetail，用于下游依赖不可用（503）
func ServiceUnavailableDetail(message string, err error) *AppError {
	logger.L.Warn(message, zap.Error(err))
	return New(50301, clientMessage(message)+"，请稍后重试或联系管理员", http.StatusServiceUnavailable)
}
