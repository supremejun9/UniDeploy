// Package executors DAG 流水线的节点执行器实现：
// 每种 node_type 一个执行器，统一经 internal/pipeline 的 TaskExecutor 契约
// 接入调度引擎。集群执行复用 internal/native（K8s Job 生命周期与日志），
// 部署复用 service.DeploymentService（CreateDeployment 全链路），
// 不引入宿主机 Docker。
package executors

import (
	"fmt"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
)

// configStr 读取节点 config 的字符串字段（trim 后返回）
func configStr(cfg model.JSONMap, key string) string {
	v, _ := cfg[key].(string)
	return strings.TrimSpace(v)
}

// jobPollMaxFailures Job/记录状态轮询连续失败容忍上限：
// 阈值内视为对象传播延迟或瞬时抖动继续等待，连续超阈值判节点失败，防无限悬挂
const jobPollMaxFailures = 5

// jobPollGuard 轮询查询连续失败计数器（shell/git_clone/ssh_deploy/argocd 共用）
type jobPollGuard struct {
	target string // 排查定位用：Job 名或部署记录 ID
	count  int
}

// onErr 记一次查询失败：连续达到阈值返回带最后误差的错误（节点据此报 failed），
// 未达阈值返回 nil 继续等待
func (g *jobPollGuard) onErr(err error) error {
	g.count++
	if g.count >= jobPollMaxFailures {
		return fmt.Errorf("查询 %s 连续 %d 次失败，最后误差: %v，放弃等待", g.target, g.count, err)
	}
	return nil
}

// ok 查询成功时清零计数（偶发抖动不累计）
func (g *jobPollGuard) ok() { g.count = 0 }

// requireConfig 必填字段缺失报配置错误
func requireConfig(cfg model.JSONMap, key string) (string, error) {
	v := configStr(cfg, key)
	if v == "" {
		return "", fmt.Errorf("节点 config 缺少必填字段 %q", key)
	}
	return v, nil
}

// configBool 读取节点 config 的布尔字段（字符串 "true"/"false"，缺省 false）；
// 其他取值报配置错误，不静默当真/假
func configBool(cfg model.JSONMap, key string) (bool, error) {
	switch configStr(cfg, key) {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("节点 config 字段 %q 须为 \"true\" 或 \"false\"", key)
	}
}

// imageTagOf 从完整镜像引用提取 tag（harbor.local/dist/app:v1 → v1）。
// 无 tag 段视为配置/上游产出错误，拒绝静默回退 latest——
// 部署节点把 latest 当产物是事故源
func imageTagOf(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("镜像引用为空")
	}
	i := strings.LastIndex(ref, ":")
	if i < 0 || i == len(ref)-1 {
		return "", fmt.Errorf("镜像引用缺少 tag: %s", ref)
	}
	// 仓库端口（host:port/path）不是 tag：tag 分隔符必须在最后一段路径内
	if strings.Contains(ref[i+1:], "/") {
		return "", fmt.Errorf("镜像引用缺少 tag: %s", ref)
	}
	return ref[i+1:], nil
}

// imageRepoOf 镜像引用的仓库部分（不含 tag），用于部署受理时核对
// values 镜像仓库与构建推送仓库一致
func imageRepoOf(ref string) (string, error) {
	tag, err := imageTagOf(ref)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSpace(ref), ":"+tag), nil
}
