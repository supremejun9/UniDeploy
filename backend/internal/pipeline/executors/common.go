// Package executors DAG 流水线的节点执行器实现：
// 每种 node_type 一个执行器，统一经 internal/pipeline 的 TaskExecutor 契约
// 接入调度引擎。集群执行复用 internal/native（K8s Job 生命周期与日志），
// 部署复用 service.DeploymentService（EnsureApplicationSafe 全链路），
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

// requireConfig 必填字段缺失报配置错误
func requireConfig(cfg model.JSONMap, key string) (string, error) {
	v := configStr(cfg, key)
	if v == "" {
		return "", fmt.Errorf("节点 config 缺少必填字段 %q", key)
	}
	return v, nil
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
