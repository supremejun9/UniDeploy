package model

// ArgoCD Application health/sync 状态常量（判定逻辑唯一权威，webhook 与轮询共用）
const (
	ArgoHealthHealthy     = "Healthy"
	ArgoHealthDegraded    = "Degraded"
	ArgoHealthProgressing = "Progressing"
	ArgoHealthSuspended   = "Suspended"
	ArgoHealthMissing     = "Missing"
	ArgoSyncSynced        = "Synced"
	ArgoStatusUnknown     = "Unknown"
)

// IsTerminal 判定 ArgoCD health/sync 组合是否对应部署终态：
// Healthy+Synced → 部署成功，Degraded → 部署失败；其余（Progressing 等）为非终态。
// 终态到部署状态的映射由 argocd.IsTerminalArgoStatus 提供
func IsTerminal(health, sync string) bool {
	return (health == ArgoHealthHealthy && sync == ArgoSyncSynced) || health == ArgoHealthDegraded
}
