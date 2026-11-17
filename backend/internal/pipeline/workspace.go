package pipeline

import (
	"context"

	"github.com/google/uuid"
)

// WorkspaceObjectKey git_clone 工作区对象键（runs/<runID>/ws.tar.gz）：
// 上传（执行器）与回收（引擎/补偿 GC）必须同源，避免键约定漂移
func WorkspaceObjectKey(runID uuid.UUID) string {
	return "runs/" + runID.String() + "/ws.tar.gz"
}

// WorkspaceReleaser 运行成功终态后立即回收工作区对象（生产就绪第 19e 项）。
// 可选注入：对象存储未配置时为 nil，引擎跳过回收。
// 实现须幂等（对象不存在视为成功）且自带短超时；失败不得影响 run 终态，
// 由周期补偿 GC 重试
type WorkspaceReleaser interface {
	ReleaseWorkspace(ctx context.Context, runID uuid.UUID) error
}
