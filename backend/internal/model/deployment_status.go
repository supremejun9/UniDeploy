package model

import "errors"

// DeploymentStatus 部署状态类型：状态机转移表的键类型。
// 状态字面量常量保持无类型 string（与 DeploymentRecord.Status string 字段、
// JSON/DB 序列化及既有调用点兼容），进入状态机时隐式转为 DeploymentStatus
type DeploymentStatus string

// 部署状态常量（权威定义；deployment_record.go 中不再另行定义）：
// pending_approval → approved/rejected 为审批流，pending/running 为执行中，
// approved 为审批已通过待执行，success/failed/rollback/rejected 为终态
const (
	DeploymentStatusPending         = "pending"
	DeploymentStatusRunning         = "running"
	DeploymentStatusSuccess         = "success"
	DeploymentStatusFailed          = "failed"
	DeploymentStatusRollback        = "rollback"
	DeploymentStatusPendingApproval = "pending_approval"
	DeploymentStatusApproved        = "approved"
	DeploymentStatusRejected        = "rejected"
)

// ErrIllegalDeploymentTransition 状态机校验失败（repository CAS 原语拒绝非法转移）
var ErrIllegalDeploymentTransition = errors.New("非法的部署状态转移")

// deploymentTransitions 部署状态机唯一权威转移表（合法 from → 可达 to 集合）。
// 归并自既有 4 处准入判断，语义不放宽不收紧：
//   - pending_approval → approved/rejected：审批放行/驳回（含审批超时收敛）
//   - approved → pending/running/failed：审批执行（approved→pending）、
//     手动同步准入（approved→running）、审批执行失败收敛（→failed）
//   - pending → running/success/failed/rollback：执行中推进、Webhook/轮询终态、
//     回滚失败收敛、回滚记录（pending）被后续撤销
//   - running → running/success/failed/rollback：手动同步自环（在途记录可再次同步）、
//     轮询/Webhook 终态、被回滚撤销
//   - success → rollback：回滚时被撤销的历史成功部署（MarkLaterSuccessAsRolledBack）
//
// 另有兜底规则「任意状态 → failed」（超时/恢复等异常收敛），见 CanTransition
var deploymentTransitions = map[DeploymentStatus][]DeploymentStatus{
	DeploymentStatusPendingApproval: {DeploymentStatusApproved, DeploymentStatusRejected},
	DeploymentStatusApproved:        {DeploymentStatusPending, DeploymentStatusRunning, DeploymentStatusFailed},
	DeploymentStatusPending:         {DeploymentStatusRunning, DeploymentStatusSuccess, DeploymentStatusRollback},
	DeploymentStatusRunning:         {DeploymentStatusRunning, DeploymentStatusSuccess, DeploymentStatusRollback},
	DeploymentStatusSuccess:         {DeploymentStatusRollback},
}

// CanTransition 判定部署状态 from → to 是否合法（转移表唯一权威入口）。
// 兜底：任意状态可收敛为 failed（执行超时、恢复收敛、外部故障补偿）；
// 终态（success 除外）与未知状态没有出边，仅可走 failed 收敛兜底
func CanTransition(from, to DeploymentStatus) bool {
	if to == DeploymentStatusFailed {
		return true
	}
	for _, t := range deploymentTransitions[from] {
		if t == to {
			return true
		}
	}
	return false
}
