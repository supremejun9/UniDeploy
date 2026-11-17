package pipeline

import (
	"errors"
	"reflect"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func mkNode(name string, deps ...string) *model.PipelineNode {
	return &model.PipelineNode{
		NodeName:  name,
		NodeType:  "shell",
		DependsOn: model.StringSlice(deps),
	}
}

func names(nodes []*model.PipelineNode) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.NodeName)
	}
	return out
}

// 菱形：a → (b, c) → d，覆盖正常无环图的核心断言
func TestBuildGraphDiamond(t *testing.T) {
	g, err := BuildGraph([]*model.PipelineNode{
		mkNode("a"),
		mkNode("b", "a"),
		mkNode("c", "a"),
		mkNode("d", "b", "c"),
	})
	if err != nil {
		t.Fatalf("BuildGraph() error = %v", err)
	}
	if got, want := names(g.Roots), []string{"a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Roots = %v, want %v", got, want)
	}
	if got := g.Indegree["d"]; got != 2 {
		t.Errorf("Indegree[d] = %d, want 2", got)
	}
	if got, want := g.Children["a"], []string{"b", "c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Children[a] = %v, want %v", got, want)
	}
	if n, ok := g.Node("d"); !ok || n.NodeName != "d" {
		t.Errorf("Node(d) = (%v, %v), want 命中", n, ok)
	}
	if _, ok := g.Node("ghost"); ok {
		t.Error("Node(ghost) 不应命中")
	}
}

// 多根并发：两个无依赖节点 + 一个挂在其中之一的下游
func TestBuildGraphMultipleRoots(t *testing.T) {
	g, err := BuildGraph([]*model.PipelineNode{
		mkNode("test"),
		mkNode("lint"),
		mkNode("build", "test"),
	})
	if err != nil {
		t.Fatalf("BuildGraph() error = %v", err)
	}
	if got, want := names(g.Roots), []string{"test", "lint"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Roots = %v, want %v（应保持定义顺序）", got, want)
	}
	if got := len(g.Nodes); got != 3 {
		t.Errorf("len(Nodes) = %d, want 3", got)
	}
}

// 环形依赖：三节点环与自依赖均报 ErrCycleDetected
func TestBuildGraphCycle(t *testing.T) {
	t.Run("三节点环", func(t *testing.T) {
		_, err := BuildGraph([]*model.PipelineNode{
			mkNode("a", "c"),
			mkNode("b", "a"),
			mkNode("c", "b"),
		})
		if !errors.Is(err, ErrCycleDetected) {
			t.Fatalf("error = %v, want ErrCycleDetected", err)
		}
	})
	t.Run("自依赖", func(t *testing.T) {
		_, err := BuildGraph([]*model.PipelineNode{mkNode("a", "a")})
		if !errors.Is(err, ErrCycleDetected) {
			t.Fatalf("error = %v, want ErrCycleDetected", err)
		}
	})
}

// 依赖不存在的节点：报 ErrUnknownDependency
func TestBuildGraphUnknownDependency(t *testing.T) {
	_, err := BuildGraph([]*model.PipelineNode{
		mkNode("build"),
		mkNode("deploy", "ghost"),
	})
	if !errors.Is(err, ErrUnknownDependency) {
		t.Fatalf("error = %v, want ErrUnknownDependency", err)
	}
}

func TestBuildGraphValidation(t *testing.T) {
	t.Run("重复节点名", func(t *testing.T) {
		_, err := BuildGraph([]*model.PipelineNode{mkNode("build"), mkNode("build")})
		if !errors.Is(err, ErrDuplicateNode) {
			t.Fatalf("error = %v, want ErrDuplicateNode", err)
		}
	})
	t.Run("空节点名", func(t *testing.T) {
		_, err := BuildGraph([]*model.PipelineNode{mkNode("")})
		if !errors.Is(err, ErrInvalidNode) {
			t.Fatalf("error = %v, want ErrInvalidNode", err)
		}
	})
	t.Run("空定义列表", func(t *testing.T) {
		g, err := BuildGraph(nil)
		if err != nil {
			t.Fatalf("BuildGraph(nil) error = %v, want nil", err)
		}
		if len(g.Roots) != 0 || len(g.Nodes) != 0 {
			t.Errorf("空图 Roots/Nodes 应为空，got %v / %d", g.Roots, len(g.Nodes))
		}
	})
	t.Run("重复依赖去重", func(t *testing.T) {
		g, err := BuildGraph([]*model.PipelineNode{
			mkNode("a"),
			mkNode("b", "a", "a"),
		})
		if err != nil {
			t.Fatalf("BuildGraph() error = %v", err)
		}
		if got := g.Indegree["b"]; got != 1 {
			t.Errorf("Indegree[b] = %d, want 1（重复依赖应去重）", got)
		}
		if got := len(g.Children["a"]); got != 1 {
			t.Errorf("len(Children[a]) = %d, want 1", got)
		}
	})
}
