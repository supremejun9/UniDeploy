package model

import "testing"

func TestCanTransition(t *testing.T) {
	cases := []struct {
		name string
		from string
		to   string
		want bool
	}{
		// 审批流
		{"审批放行", DeploymentStatusPendingApproval, DeploymentStatusApproved, true},
		{"审批驳回", DeploymentStatusPendingApproval, DeploymentStatusRejected, true},
		{"审批中不可直接执行", DeploymentStatusPendingApproval, DeploymentStatusPending, false},
		// 审批执行与收敛
		{"审批通过后执行", DeploymentStatusApproved, DeploymentStatusPending, true},
		{"审批通过后手动同步", DeploymentStatusApproved, DeploymentStatusRunning, true},
		{"审批执行失败收敛", DeploymentStatusApproved, DeploymentStatusFailed, true},
		{"审批通过不可直接成功", DeploymentStatusApproved, DeploymentStatusSuccess, false},
		// 执行中推进与终态
		{"pending 开始执行", DeploymentStatusPending, DeploymentStatusRunning, true},
		{"pending 达成成功", DeploymentStatusPending, DeploymentStatusSuccess, true},
		{"running 手动同步自环", DeploymentStatusRunning, DeploymentStatusRunning, true},
		{"running 达成成功", DeploymentStatusRunning, DeploymentStatusSuccess, true},
		{"success 被回滚撤销", DeploymentStatusSuccess, DeploymentStatusRollback, true},
		{"终态不可复为成功", DeploymentStatusSuccess, DeploymentStatusSuccess, false},
		{"rejected 无出边", DeploymentStatusRejected, DeploymentStatusPending, false},
		{"rollback 无出边", DeploymentStatusRollback, DeploymentStatusSuccess, false},
		{"未知状态不可进入执行", "unknown", DeploymentStatusRunning, false},
		// 兜底：任意 → failed 收敛
		{"success 超时收敛", DeploymentStatusSuccess, DeploymentStatusFailed, true},
		{"rejected 收敛", DeploymentStatusRejected, DeploymentStatusFailed, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := CanTransition(DeploymentStatus(c.from), DeploymentStatus(c.to)); got != c.want {
				t.Fatalf("CanTransition(%s, %s) = %v，期望 %v", c.from, c.to, got, c.want)
			}
		})
	}
}
