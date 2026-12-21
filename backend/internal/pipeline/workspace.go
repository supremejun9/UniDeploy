package pipeline

import (
	"context"

	"github.com/google/uuid"
)

// WorkspaceObjectKey git_clone 工作区对象键（runs/<runID>/ws-<nodeRunID>.tar.gz）：
// 上传（执行器）与回收（引擎/补偿 GC）必须同源，避免键约定漂移。
// 单 run 可含多个 git_clone 节点：键含 nodeRunID，否则后执行的节点会覆盖
// 先执行的产物，多个 buildkit(upstream) 节点将下载到错误的源码包
func WorkspaceObjectKey(runID, nodeRunID uuid.UUID) string {
	return "runs/" + runID.String() + "/ws-" + nodeRunID.String() + ".tar.gz"
}

// WorkspaceRunPrefix run 工作区对象前缀：回收按前缀删除本次运行全部节点的产物
func WorkspaceRunPrefix(runID uuid.UUID) string {
	return "runs/" + runID.String() + "/"
}

// WorkspaceReleaser 运行成功终态后立即回收工作区对象（生产就绪第 19e 项）。
// 可选注入：对象存储未配置时为 nil，引擎跳过回收。
// 实现须幂等（对象不存在视为成功）且自带短超时；失败不得影响 run 终态，
// 由周期补偿 GC 重试。回收范围为整个 runs/<runID>/ 前缀（含多 git_clone 节点产物）
type WorkspaceReleaser interface {
	ReleaseWorkspace(ctx context.Context, runID uuid.UUID) error
}
