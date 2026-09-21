package safego

import (
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// Go 以带 panic recovery 的 goroutine 运行 fn：
// 后台 goroutine（轮询/通知/定时器/派发器）不在 Gin Recovery 中间件的覆盖范围内，
// 任何 panic 都会导致整个进程崩溃，这里统一兜底转为错误日志。
func Go(name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logger.L.Error("后台任务 panic 已恢复",
					zap.String("task", name),
					zap.Any("panic", r),
					zap.Stack("stack"),
				)
			}
		}()
		fn()
	}()
}
