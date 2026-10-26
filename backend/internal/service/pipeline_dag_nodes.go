package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

// nodeNamePattern 节点名白名单：画布连线生成 depends_on 的键、Job/日志标签的来源，
// 限制为安全字符集（对比 K8s Job 名派生时的清洗成本，源头收紧）
var nodeNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// SaveNodesInput 画布全量保存请求：nodes 即画布上的全部节点
type SaveNodesInput struct {
	NodeName       string        `json:"node_name"`
	NodeType       string        `json:"node_type"`
	Config         model.JSONMap `json:"config"`
	DependsOn      []string      `json:"depends_on"`
	TimeoutSeconds *int          `json:"timeout_seconds"`
	PositionX      *float64      `json:"position_x"` // 画布坐标为浮点，落库取整（int 精度对像素坐标足够）
	PositionY      *float64      `json:"position_y"`
}

// ListPipelineNodes 返回流水线的节点编排（画布初始化数据源）
func (s *PipelineService) ListPipelineNodes(ctx context.Context, pipelineID string) ([]*model.PipelineNode, error) {
	return s.pipelines.FindNodesByPipeline(ctx, pipelineID)
}

// SavePipelineNodes 全量保存画布编排：请求体为唯一事实源。
// 校验顺序：结构合法（名字/类型/依赖去重）→ BuildGraph 拓扑校验（存在性/成环）→
// 事务落库。返回保存后的全量定义（含落库生成的 ID）。
// 运行中/历史运行读 run_nodes 快照，保存不影响进行中的运行
func (s *PipelineService) SavePipelineNodes(ctx context.Context, pipelineID string, inputs []SaveNodesInput) ([]*model.PipelineNode, error) {
	if _, err := s.pipelines.FindByID(ctx, pipelineID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, model.ErrPipelineNotFound) {
			return nil, errx.NotFound("流水线不存在")
		}
		return nil, err
	}
	if len(inputs) == 0 {
		return nil, errx.Validation("编排至少需要一个节点")
	}
	if len(inputs) > 100 {
		return nil, errx.Validation("节点数量超过上限（100）")
	}
	seen := make(map[string]struct{}, len(inputs))
	defs := make([]*model.PipelineNode, 0, len(inputs))
	for i := range inputs {
		in := inputs[i]
		name := strings.TrimSpace(in.NodeName)
		if name == "" {
			return nil, errx.Validation(fmt.Sprintf("第 %d 个节点缺少 node_name", i+1))
		}
		if !nodeNamePattern.MatchString(name) {
			return nil, errx.Validation(fmt.Sprintf("节点名 %q 非法（仅允许字母、数字与 . _ -，字母或数字开头）", name))
		}
		if _, dup := seen[name]; dup {
			return nil, errx.Validation(fmt.Sprintf("节点名 %q 重复", name))
		}
		seen[name] = struct{}{}
		if !model.IsValidNodeType(in.NodeType) {
			return nil, errx.Validation(fmt.Sprintf("节点 %q 的类型 %q 非法（仅支持 shell/buildkit/argocd_deploy/ssh_deploy/git_clone）", name, in.NodeType))
		}
		// 依赖去空去重保序：画布重复连线不应造成脏数据
		deps := make([]string, 0, len(in.DependsOn))
		depSeen := make(map[string]struct{}, len(in.DependsOn))
		for _, dep := range in.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				continue
			}
			if _, dup := depSeen[dep]; dup {
				continue
			}
			depSeen[dep] = struct{}{}
			deps = append(deps, dep)
		}
		def := &model.PipelineNode{
			PipelineID:     pipelineID,
			NodeName:       name,
			NodeType:       in.NodeType,
			Config:         in.Config,
			DependsOn:      model.StringSlice(deps),
			TimeoutSeconds: in.TimeoutSeconds,
		}
		if in.PositionX != nil {
			x := int(*in.PositionX)
			def.PositionX = &x
		}
		if in.PositionY != nil {
			y := int(*in.PositionY)
			def.PositionY = &y
		}
		if def.Config == nil {
			def.Config = model.JSONMap{}
		}
		defs = append(defs, def)
	}
	// 拓扑校验与引擎执行共用同一实现：保存合法 ⇔ 触发可执行
	if _, err := pipeline.BuildGraph(defs); err != nil {
		return nil, errx.Validation("流水线编排非法: " + err.Error())
	}
	if err := s.pipelines.ReplaceNodes(ctx, pipelineID, defs); err != nil {
		return nil, err
	}
	saved, err := s.pipelines.FindNodesByPipeline(ctx, pipelineID)
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// RunNodeView 运行节点视图：运行时行 + 定义侧的 depends_on 与画布坐标，
// 前端单次请求即可初始化运行画布（节点、连线、布局）
type RunNodeView struct {
	model.PipelineRunNode
	// DependsOn 定义侧依赖（按 node_id 关联；定义已被编辑对不上时回退按名匹配，
	// 仍对不上为 nil——前端回退自动布局）
	DependsOn model.StringSlice `json:"depends_on"`
	PositionX *int              `json:"position_x"`
	PositionY *int              `json:"position_y"`
}

// GetRunNodeViews 运行节点视图查询：run 存在性校验 + 运行节点行 + 定义关联。
// run_nodes 为空（DAG 触发前/非 DAG 运行）返回空数组而非 404
func (s *PipelineService) GetRunNodeViews(ctx context.Context, runID string) ([]RunNodeView, error) {
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return nil, errx.NotFound("流水线运行记录不存在")
		}
		return nil, err
	}
	runNodes, err := s.pipelines.FindRunNodesByRun(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	defs, err := s.pipelines.FindNodesByPipeline(ctx, run.PipelineID)
	if err != nil {
		return nil, err
	}
	// 定义索引：node_id 优先（运行时快照的精确锚点），同名回退（定义被全量重排后 ID 变更的历史运行）
	byID := make(map[string]*model.PipelineNode, len(defs))
	byName := make(map[string]*model.PipelineNode, len(defs))
	for _, def := range defs {
		byID[def.ID] = def
		byName[def.NodeName] = def
	}
	views := make([]RunNodeView, 0, len(runNodes))
	for _, rn := range runNodes {
		view := RunNodeView{PipelineRunNode: rn}
		def := byID[rn.NodeID]
		if def == nil {
			def = byName[rn.NodeName]
		}
		if def != nil {
			view.DependsOn = def.DependsOn
			view.PositionX = def.PositionX
			view.PositionY = def.PositionY
		}
		views = append(views, view)
	}
	return views, nil
}

// GetRunNode 定位单个运行节点（节点日志 WS 用）；不存在返回 NotFound
func (s *PipelineService) GetRunNode(ctx context.Context, nodeRunID string) (*model.PipelineRunNode, error) {
	node, err := s.pipelines.FindRunNodeByID(ctx, nodeRunID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("运行节点不存在")
		}
		return nil, err
	}
	return node, nil
}
