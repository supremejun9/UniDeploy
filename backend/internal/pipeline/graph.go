package pipeline

import (
	"fmt"

	"github.com/unideploy/unideploy/internal/model"
)

// Graph 编排定义解析出的 DAG，字段对调度主循环只读：
// Indegree/Children 保持构建时的初始值（运行态请自行拷贝后消费），
// Roots 为入度 0 的可立即并发节点，均按定义顺序排列保证决定性。
type Graph struct {
	Nodes    []*model.PipelineNode // 全部节点，保持定义顺序
	Roots    []*model.PipelineNode // 入度 0 的初始可调度节点
	Children map[string][]string   // 节点名 → 直接后继名列表（保序去重）
	Indegree map[string]int        // 节点名 → 前置节点数（初始值）
	byName   map[string]*model.PipelineNode
}

// Node 按节点名取定义；不存在时第二返回值为 false
func (g *Graph) Node(name string) (*model.PipelineNode, bool) {
	n, ok := g.byName[name]
	return n, ok
}

// BuildGraph 校验并解析节点定义为 DAG。
// 校验顺序：节点名合法且唯一 → depends_on 引用存在 → Kahn 剥离检测成环。
// 任一步失败返回包装后的哨兵错误（ErrInvalidNode / ErrDuplicateNode /
// ErrUnknownDependency / ErrCycleDetected），调用方以 errors.Is 判别。
func BuildGraph(defs []*model.PipelineNode) (*Graph, error) {
	g := &Graph{
		Children: make(map[string][]string, len(defs)),
		Indegree: make(map[string]int, len(defs)),
		byName:   make(map[string]*model.PipelineNode, len(defs)),
	}
	// 1. 注册节点：名字非空、不重复
	for _, n := range defs {
		if n == nil || n.NodeName == "" {
			return nil, fmt.Errorf("%w: 存在空节点名", ErrInvalidNode)
		}
		if _, dup := g.byName[n.NodeName]; dup {
			return nil, fmt.Errorf("%w: 节点 %q 重复定义", ErrDuplicateNode, n.NodeName)
		}
		g.byName[n.NodeName] = n
		g.Nodes = append(g.Nodes, n)
		g.Indegree[n.NodeName] = 0
	}
	// 2. 建边：依赖必须存在，禁止自依赖，重复依赖去重
	for _, n := range g.Nodes {
		seen := make(map[string]bool, len(n.DependsOn))
		for _, dep := range n.DependsOn {
			if _, ok := g.byName[dep]; !ok {
				return nil, fmt.Errorf("%w: 节点 %q 依赖未定义的节点 %q", ErrUnknownDependency, n.NodeName, dep)
			}
			if dep == n.NodeName {
				return nil, fmt.Errorf("%w: 节点 %q 依赖自身", ErrCycleDetected, n.NodeName)
			}
			if seen[dep] {
				continue
			}
			seen[dep] = true
			g.Children[dep] = append(g.Children[dep], n.NodeName)
			g.Indegree[n.NodeName]++
		}
	}
	// 3. Kahn 剥离：入度归零入队，能剥离的节点数 == 总数则无环。
	// 用入度副本剥离，Graph.Indegree 保留初始值供调度主循环使用
	queue := make([]string, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		if g.Indegree[n.NodeName] == 0 {
			queue = append(queue, n.NodeName)
			g.Roots = append(g.Roots, n)
		}
	}
	remaining := make(map[string]int, len(g.Indegree))
	for name, deg := range g.Indegree {
		remaining[name] = deg
	}
	visited := 0
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		visited++
		for _, succ := range g.Children[name] {
			remaining[succ]--
			if remaining[succ] == 0 {
				queue = append(queue, succ)
			}
		}
	}
	if visited != len(g.Nodes) {
		stuck := make([]string, 0)
		for _, n := range g.Nodes { // 定义顺序输出，错误信息可读且决定性
			if remaining[n.NodeName] > 0 {
				stuck = append(stuck, n.NodeName)
			}
		}
		return nil, fmt.Errorf("%w: 环路涉及节点 %v", ErrCycleDetected, stuck)
	}
	return g, nil
}
