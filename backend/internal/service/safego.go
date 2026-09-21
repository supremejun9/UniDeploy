package service

import "github.com/unideploy/unideploy/pkg/safego"

// goSafe 以带 panic recovery 的 goroutine 运行 fn（pkg/safego.Go 的服务层别名）：
// 后台 goroutine（轮询/通知/快照）不在 Gin Recovery 中间件的覆盖范围内，
// 任何 panic 都会导致整个进程崩溃，这里统一兜底转为错误日志。
func goSafe(name string, fn func()) {
	safego.Go(name, fn)
}
