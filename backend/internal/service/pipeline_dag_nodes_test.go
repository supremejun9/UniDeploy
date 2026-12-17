package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
)

func newPendingDAGRun(t *testing.T, repo *repository.PipelineRepository, pipelineID string) *model.PipelineRun {
	t.Helper()
	now := time.Now()
	run := &model.PipelineRun{
		PipelineID: pipelineID, Provider: model.PipelineProviderDAG, Status: model.PipelineRunStatusPending,
		TriggeredBy: "ut", Parameters: model.ParamMap{"BRANCH": "main"}, StartedAt: &now,
	}
	if err := repo.CreateRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	return run
}

// seedNodesFixture 迁移节点表并复用应用+流水线夹具
func seedNodesFixture(t *testing.T) (*repository.PipelineRepository, *PipelineService, *model.Pipeline) {
	t.Helper()
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.PipelineNode{}, &model.PipelineRunNode{}); err != nil {
		t.Fatalf("迁移节点表失败: %v", err)
	}
	repo := repository.NewPipelineRepository(db)
	_, pipeline := seedPipelineFixture(t, db, nil)
	return repo, NewPipelineService(nil, repo, nil), pipeline
}

func nodeInput(name string, nodeType string, deps []string, x float64) SaveNodesInput {
	timeout := 600
	return SaveNodesInput{
		NodeName:       name,
		NodeType:       nodeType,
		Config:         model.JSONMap{"script": "echo " + name},
		DependsOn:      deps,
		TimeoutSeconds: &timeout,
		PositionX:      &x,
		PositionY:      &x,
	}
}

// 合法 DAG 保存成功：返回定义带落库 ID，坐标取整落库，依赖保序
func TestSavePipelineNodesValid(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	result, err := svc.SavePipelineNodes(context.Background(), pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 120.7),
		nodeInput("deploy", model.NodeTypeArgoCDDeploy, []string{"build"}, 240.2),
	}, "")
	if err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	saved := result.Nodes
	if len(saved) != 2 {
		t.Fatalf("期望 2 个节点，实际 %d", len(saved))
	}
	byName := map[string]*model.PipelineNode{}
	for _, n := range saved {
		byName[n.NodeName] = n
	}
	if byName["build"].ID == "" || byName["deploy"].ID == "" {
		t.Fatal("保存后的节点应带落库 ID")
	}
	if byName["build"].PositionX == nil || *byName["build"].PositionX != 120 {
		t.Fatalf("坐标应取整落库，实际 %v", *byName["build"].PositionX)
	}
	if len(byName["deploy"].DependsOn) != 1 || byName["deploy"].DependsOn[0] != "build" {
		t.Fatalf("依赖应保序保存，实际 %v", byName["deploy"].DependsOn)
	}
	if result.UpdatedAt.IsZero() {
		t.Fatal("保存响应应携带新的编排版本号 updated_at")
	}
}

// 成环 / 幽灵依赖 / 重名 / 非法类型 / 非法节点名：整体拒绝，不落库
func TestSavePipelineNodesValidation(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	cases := []struct {
		name  string
		nodes []SaveNodesInput
	}{
		{"成环", []SaveNodesInput{
			nodeInput("a", model.NodeTypeShell, []string{"b"}, 0),
			nodeInput("b", model.NodeTypeShell, []string{"a"}, 0),
		}},
		{"幽灵依赖", []SaveNodesInput{
			nodeInput("a", model.NodeTypeShell, []string{"ghost"}, 0),
		}},
		{"重名", []SaveNodesInput{
			nodeInput("a", model.NodeTypeShell, nil, 0),
			nodeInput("a", model.NodeTypeShell, nil, 0),
		}},
		{"非法类型", []SaveNodesInput{
			nodeInput("a", "kubectl", nil, 0),
		}},
		{"非法节点名", []SaveNodesInput{
			nodeInput("a b!", model.NodeTypeShell, nil, 0),
		}},
		{"空编排", nil},
	}
	for _, tc := range cases {
		if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, tc.nodes, ""); err == nil {
			t.Fatalf("%s: 应拒绝保存", tc.name)
		} else if errx.Code(err) != 40001 {
			t.Fatalf("%s: 应为参数错误，实际 %v", tc.name, err)
		}
	}
	if nodes, err := svc.ListPipelineNodes(ctx, pipeline.ID); err != nil || len(nodes) != 0 {
		t.Fatalf("校验失败不应落库，实际 %d 个节点 (err=%v)", len(nodes), err)
	}
}

// 乐观锁保存：expected_updated_at 不匹配返回 409；匹配或为空正常保存并返回新版本
func TestSavePipelineNodesOptimisticLock(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	first, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 0),
	}, "")
	if err != nil {
		t.Fatalf("首次保存失败: %v", err)
	}
	stale := first.UpdatedAt.Add(-time.Minute).Format(time.RFC3339Nano)
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 1),
	}, stale); errx.Code(err) != 40901 {
		t.Fatalf("过期版本应 409 冲突，实际 %v", err)
	}
	// 空 expected：跳过校验（旧客户端兼容），并取得当前最新版本
	current, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 2),
	}, "")
	if err != nil {
		t.Fatalf("空 expected 应回退为无锁保存: %v", err)
	}
	// 正确 expected：保存成功且版本推进
	second, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 3),
	}, current.UpdatedAt.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("携带最新版本应保存成功: %v", err)
	}
	if !second.UpdatedAt.After(first.UpdatedAt) {
		t.Fatalf("保存应推进编排版本: %v → %v", first.UpdatedAt, second.UpdatedAt)
	}
	// 刚返回的版本再保存仍有效（并发窗口外）
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 4),
	}, second.UpdatedAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("最新版本应可再次保存: %v", err)
	}
}

// ${VAR} 静态校验：不可达引用生成警告（保存不失败），合法来源不告警
func TestSavePipelineNodesVarWarnings(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	// pipeline.variables 预置全局变量 MY_VAR
	db := testServiceDB(t)
	if err := db.Model(&model.Pipeline{}).Where("id = ?", pipeline.ID).
		Update("variables", model.JSONMap{"MY_VAR": "x"}).Error; err != nil {
		t.Fatalf("预置全局变量失败: %v", err)
	}
	cfg := func(script string) model.JSONMap { return model.JSONMap{"script": script} }
	result, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		{NodeName: "clone", NodeType: model.NodeTypeGitClone, Config: cfg("git clone")},
		{NodeName: "build", NodeType: model.NodeTypeBuildKit, DependsOn: []string{"clone"}, Config: cfg("echo ${WORKSPACE_REF} ${BRANCH} ${MY_VAR}")},
		{NodeName: "deploy", NodeType: model.NodeTypeShell, DependsOn: []string{"build"}, Config: cfg("deploy ${IMAGE_REF} ${GHOST}")},
		{NodeName: "notify", NodeType: model.NodeTypeNotify, Config: cfg("msg ${BRANCH} ${ALONE}")},
	}, "")
	if err != nil {
		t.Fatalf("警告不应阻塞保存: %v", err)
	}
	joined := strings.Join(result.Warnings, "\n")
	// 合法来源：触发参数 BRANCH、全局变量 MY_VAR、直接/间接上游产出 WORKSPACE_REF、IMAGE_REF
	for _, ghost := range []string{"GHOST", "ALONE"} {
		if !strings.Contains(joined, "${"+ghost+"}") {
			t.Fatalf("应警告不可达变量 ${%s}，实际 %v", ghost, result.Warnings)
		}
		if !strings.Contains(joined, "节点 ") {
			t.Fatalf("警告应带节点名前缀，实际 %v", result.Warnings)
		}
	}
	if strings.Count(joined, "\n")+1 != 2 {
		t.Fatalf("应恰好 2 条警告（合法引用不告警），实际 %v", result.Warnings)
	}
}

// 敏感字段打码：读路径掩码（编辑器加载 + 运行视图快照），写路径掩码回退库中原值
func TestSensitiveConfigMasking(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	sshNode := func(pw, key string) SaveNodesInput {
		return SaveNodesInput{
			NodeName: "ssh",
			NodeType: model.NodeTypeSSHDeploy,
			Config:   model.JSONMap{"host": "10.0.0.1", "password": pw, "private_key": key},
		}
	}
	// 首次保存真实凭证；响应即掩码
	first, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{sshNode("s3cret", "pk-1")}, "")
	if err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	if got := first.Nodes[0].Config["password"]; got != sensitiveMask {
		t.Fatalf("保存响应密码应掩码，实际 %v", got)
	}
	// 编辑器加载路径同样掩码
	nodes, err := svc.ListPipelineNodes(ctx, pipeline.ID)
	if err != nil {
		t.Fatalf("加载编排失败: %v", err)
	}
	if got := nodes[0].Config["password"]; got != sensitiveMask {
		t.Fatalf("列表密码应掩码，实际 %v", got)
	}
	if got := nodes[0].Config["host"]; got != "10.0.0.1" {
		t.Fatalf("非敏感键不应掩码，实际 %v", got)
	}
	// 运行视图的 config 快照掩码
	db := testServiceDB(t)
	run := newPendingDAGRun(t, repo, pipeline.ID)
	nodeRun := &model.PipelineRunNode{
		RunID: run.ID, NodeID: first.Nodes[0].ID, NodeName: "ssh", NodeType: model.NodeTypeSSHDeploy,
		ConfigSnapshot: model.JSONMap{"password": "s3cret"}, Status: model.NodeStatusSuccess,
	}
	if err := db.Create(nodeRun).Error; err != nil {
		t.Fatalf("初始化运行节点失败: %v", err)
	}
	views, err := svc.GetRunNodeViews(ctx, run.ID)
	if err != nil {
		t.Fatalf("运行视图查询失败: %v", err)
	}
	if got := views[0].ConfigSnapshot["password"]; got != sensitiveMask {
		t.Fatalf("运行视图密码应掩码，实际 %v", got)
	}
	// 写路径：掩码值回退库中原值（执行器拿到的仍是真实凭证）
	second, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{sshNode(sensitiveMask, "")}, "")
	if err != nil {
		t.Fatalf("掩码回写保存失败: %v", err)
	}
	if got := second.Nodes[0].Config["password"]; got != sensitiveMask {
		t.Fatalf("回写后响应仍应掩码，实际 %v", got)
	}
	raw, err := repo.FindNodesByPipeline(ctx, pipeline.ID)
	if err != nil {
		t.Fatalf("读库失败: %v", err)
	}
	if got := raw[0].Config["password"]; got != "s3cret" {
		t.Fatalf("库中密码应回退为原值，实际 %v", got)
	}
	// 原值为空（private_key 首存即掩码）时回退空串而非掩码字面量
	if got := raw[0].Config["private_key"]; got != "" {
		t.Fatalf("原值为空应存空串，实际 %v", got)
	}
}

// notify 节点 webhook_url 读路径掩码、回写掩码回退原值；shell 通知变体不掩码（脚本按明文 URL 合成）
func TestSensitiveConfigMaskingNotifyWebhook(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	notifyNode := SaveNodesInput{
		NodeName: "notify",
		NodeType: model.NodeTypeNotify,
		Config:   model.JSONMap{"webhook_url": "https://hook.example/send?key=hook-secret", "message": "done", "format": "wecom"},
	}
	first, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{notifyNode}, "")
	if err != nil {
		t.Fatalf("保存 notify 失败: %v", err)
	}
	if got := first.Nodes[0].Config["webhook_url"]; got != sensitiveMask {
		t.Fatalf("保存响应 webhook_url 应掩码，实际 %v", got)
	}
	nodes, err := svc.ListPipelineNodes(ctx, pipeline.ID)
	if err != nil {
		t.Fatalf("加载编排失败: %v", err)
	}
	if got := nodes[0].Config["webhook_url"]; got != sensitiveMask {
		t.Fatalf("列表 webhook_url 应掩码，实际 %v", got)
	}
	// 掩码回写：库中恢复真实 URL
	notifyNode.Config["webhook_url"] = sensitiveMask
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{notifyNode}, ""); err != nil {
		t.Fatalf("掩码回写保存失败: %v", err)
	}
	raw, err := repo.FindNodesByPipeline(ctx, pipeline.ID)
	if err != nil {
		t.Fatalf("读库失败: %v", err)
	}
	if got := raw[0].Config["webhook_url"]; got != "https://hook.example/send?key=hook-secret" {
		t.Fatalf("库中 webhook_url 应回退原值，实际 %v", got)
	}
	// shell 通知变体：不掩码 webhook_url
	shellNotify := SaveNodesInput{
		NodeName: "notify-shell",
		NodeType: model.NodeTypeShell,
		Config: model.JSONMap{
			"preset":      "notify",
			"webhook_url": "https://hook.example/send?key=shell-hook",
			"message":     "done",
			"script":      "curl https://hook.example/send?key=shell-hook",
		},
	}
	res, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{notifyNode, shellNotify}, "")
	if err != nil {
		t.Fatalf("保存 shell notify 失败: %v", err)
	}
	var shellSaved *model.PipelineNode
	for _, n := range res.Nodes {
		if n.NodeName == "notify-shell" {
			shellSaved = n
		}
	}
	if shellSaved == nil || shellSaved.Config["webhook_url"] != "https://hook.example/send?key=shell-hook" {
		t.Fatalf("shell 通知变体 webhook_url 不应掩码: %+v", shellSaved)
	}
}

// 类型白名单错误文案：列出全部 7 种合法类型（由 allNodeTypes 生成，不漂移）
func TestSavePipelineNodesTypeMessage(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	_, err := svc.SavePipelineNodes(context.Background(), pipeline.ID, []SaveNodesInput{
		nodeInput("a", "kubectl", nil, 0),
	}, "")
	if err == nil {
		t.Fatal("非法类型应拒绝保存")
	}
	for _, want := range allNodeTypes {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误文案应包含类型 %q，实际 %v", want, err)
		}
	}
}

// 全量保存的替换语义：同名节点沿用旧 ID；无引用的删除节点物理消失
func TestSavePipelineNodesReplaceSemantics(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	first, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 0),
		nodeInput("old-deploy", model.NodeTypeArgoCDDeploy, []string{"build"}, 0),
	}, "")
	if err != nil {
		t.Fatalf("首次保存失败: %v", err)
	}
	oldID := map[string]string{}
	for _, n := range first.Nodes {
		oldID[n.NodeName] = n.ID
	}

	second, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 50),                   // 同名：ID 不变
		nodeInput("deploy", model.NodeTypeArgoCDDeploy, []string{"build"}, 0), // 新增
		// old-deploy 消失：无运行节点引用 → 物理删除
	}, "")
	if err != nil {
		t.Fatalf("二次保存失败: %v", err)
	}
	byName := map[string]*model.PipelineNode{}
	for _, n := range second.Nodes {
		byName[n.NodeName] = n
	}
	if byName["build"].ID != oldID["build"] {
		t.Fatalf("同名节点应沿用旧 ID：%s → %s", oldID["build"], byName["build"].ID)
	}
	if _, exists := byName["old-deploy"]; exists {
		t.Fatal("无引用的删除节点应物理消失")
	}
	nodes, err := svc.ListPipelineNodes(ctx, pipeline.ID)
	if err != nil || len(nodes) != 2 {
		t.Fatalf("替换后应只剩 2 个节点，实际 %d (err=%v)", len(nodes), err)
	}
}

// 运行节点视图：状态 + 定义侧 depends_on/坐标一次返回；NodeID 对不上时回退同名匹配
func TestGetRunNodeViews(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 10),
		nodeInput("deploy", model.NodeTypeArgoCDDeploy, []string{"build"}, 20),
	}, ""); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	run := newPendingDAGRun(t, repo, pipeline.ID)
	defs, err := repo.FindNodesByPipeline(ctx, pipeline.ID)
	if err != nil {
		t.Fatalf("加载节点定义失败: %v", err)
	}
	// 模拟引擎初始化 run_nodes 快照
	created := make([]*model.PipelineRunNode, 0, len(defs))
	for _, def := range defs {
		created = append(created, &model.PipelineRunNode{
			RunID: run.ID, NodeID: def.ID, NodeName: def.NodeName, NodeType: def.NodeType,
			ConfigSnapshot: def.Config, Status: model.NodeStatusSuccess,
		})
	}
	if err := db.Create(&created).Error; err != nil {
		t.Fatalf("初始化运行节点失败: %v", err)
	}

	views, err := svc.GetRunNodeViews(ctx, run.ID)
	if err != nil {
		t.Fatalf("节点视图查询失败: %v", err)
	}
	if len(views) != 2 {
		t.Fatalf("期望 2 个节点视图，实际 %d", len(views))
	}
	byName := map[string]RunNodeView{}
	for _, v := range views {
		byName[v.NodeName] = v
	}
	if byName["build"].Status != model.NodeStatusSuccess {
		t.Fatalf("视图应携带运行状态，实际 %s", byName["build"].Status)
	}
	if len(byName["deploy"].DependsOn) != 1 || byName["deploy"].DependsOn[0] != "build" {
		t.Fatalf("视图应携带定义侧依赖，实际 %v", byName["deploy"].DependsOn)
	}
	if byName["deploy"].PositionX == nil || *byName["deploy"].PositionX != 20 {
		t.Fatalf("视图应携带画布坐标，实际 %v", byName["deploy"].PositionX)
	}
}

// 运行视图依赖边取运行时冻结快照：运行后编辑定义（改连线）不得改写历史运行的画布边
func TestGetRunNodeViewsPreferFrozenSnapshot(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 10),
		nodeInput("deploy", model.NodeTypeArgoCDDeploy, []string{"build"}, 20),
	}, ""); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	run := newPendingDAGRun(t, repo, pipeline.ID)
	defs, err := repo.FindNodesByPipeline(ctx, pipeline.ID)
	if err != nil {
		t.Fatalf("加载节点定义失败: %v", err)
	}
	// 运行时的真实依赖：deploy 依赖 build（冻结快照）
	snap := model.StringSlice{"build"}
	created := make([]*model.PipelineRunNode, 0, len(defs))
	for _, def := range defs {
		rn := &model.PipelineRunNode{
			RunID: run.ID, NodeID: def.ID, NodeName: def.NodeName, NodeType: def.NodeType,
			ConfigSnapshot: def.Config, Status: model.NodeStatusSuccess,
			DependsOnSnapshot: &model.StringSlice{},
		}
		if def.NodeName == "deploy" {
			rn.DependsOnSnapshot = &snap
		}
		created = append(created, rn)
	}
	if err := db.Create(&created).Error; err != nil {
		t.Fatalf("初始化运行节点失败: %v", err)
	}
	// 运行后编辑定义：deploy 改为依赖空（根节点）——模拟编排被改动
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 10),
		nodeInput("deploy", model.NodeTypeArgoCDDeploy, nil, 20),
	}, ""); err != nil {
		t.Fatalf("编辑编排失败: %v", err)
	}
	views, err := svc.GetRunNodeViews(ctx, run.ID)
	if err != nil {
		t.Fatalf("节点视图查询失败: %v", err)
	}
	for _, v := range views {
		if v.NodeName != "deploy" {
			continue
		}
		if len(v.DependsOn) != 1 || v.DependsOn[0] != "build" {
			t.Fatalf("依赖边应取冻结快照（build），被活定义改写: %v", v.DependsOn)
		}
		return
	}
	t.Fatal("未找到 deploy 视图")
}

// 非 DAG 运行（run_nodes 为空）返回空数组而非 404；不存在的运行返回 404
func TestGetRunNodeViewsEmptyAndMissing(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	run := newPendingDAGRun(t, repo, pipeline.ID)
	views, err := svc.GetRunNodeViews(ctx, run.ID)
	if err != nil {
		t.Fatalf("run_nodes 为空应返回空数组，实际 err=%v", err)
	}
	if len(views) != 0 {
		t.Fatalf("期望空数组，实际 %d", len(views))
	}
	if _, err := svc.GetRunNodeViews(ctx, "00000000-0000-0000-0000-000000000000"); errx.Code(err) != 40401 {
		t.Fatalf("不存在的运行应 404，实际 %v", err)
	}
}

// rawNodeConfig 绕过模型钩子直查节点行原始 config（断言落库密文用）
func rawNodeConfig(t *testing.T, query string, id string) model.JSONMap {
	t.Helper()
	db := testServiceDB(t)
	var raw string
	if err := db.Raw(query, id).Scan(&raw).Error; err != nil {
		t.Fatalf("直查原始行失败: %v", err)
	}
	cfg := model.JSONMap{}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("解析原始 config 失败: %v", err)
	}
	return cfg
}

// 落库加密：保存后直查 DB，config 中 password/private_key 为密文（恰一层前缀），
// 非敏感键明文原样；掩码回退后的原值不得二次加密；读取接口掩码不变
func TestSavePipelineNodesEncryptedAtRest(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	sshNode := func(pw, key string) SaveNodesInput {
		return SaveNodesInput{
			NodeName: "ssh",
			NodeType: model.NodeTypeSSHDeploy,
			Config:   model.JSONMap{"host": "10.0.0.1", "password": pw, "private_key": key, "webhook_url": "https://hook.example/send?key=hook-secret"},
		}
	}
	first, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{sshNode("s3cret", "pk-1")}, "")
	if err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	nodeID := first.Nodes[0].ID
	cfg := rawNodeConfig(t, "SELECT config FROM pipeline_nodes WHERE id = ?", nodeID)
	for _, key := range []string{"password", "private_key", "webhook_url"} {
		s, _ := cfg[key].(string)
		if !strings.HasPrefix(s, "enc:v1:") {
			t.Fatalf("库中 %s 应为密文，实际 %q", key, s)
		}
		if strings.Count(s, "enc:v1:") != 1 {
			t.Fatalf("库中 %s 应恰一层密文前缀，实际 %q", key, s)
		}
	}
	want := map[string]string{"password": "s3cret", "private_key": "pk-1", "webhook_url": "https://hook.example/send?key=hook-secret"}
	for key, plain := range want {
		got, err := crypto.DecryptIfEncrypted(cfg[key].(string))
		if err != nil || got != plain {
			t.Fatalf("库中 %s 解密应得原值 %q，实际 %q (err=%v)", key, plain, got, err)
		}
	}
	if cfg["host"] != "10.0.0.1" {
		t.Fatalf("非敏感键应明文原样，实际 %v", cfg["host"])
	}

	// 掩码回退保存：password 带 ****** 回退原值，库中不得出现双重加密
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{sshNode(sensitiveMask, "")}, ""); err != nil {
		t.Fatalf("掩码回写保存失败: %v", err)
	}
	cfg = rawNodeConfig(t, "SELECT config FROM pipeline_nodes WHERE id = ?", nodeID)
	pwd, _ := cfg["password"].(string)
	if !strings.HasPrefix(pwd, "enc:v1:") || strings.Count(pwd, "enc:v1:") != 1 {
		t.Fatalf("掩码回退后库中密码应保持单层密文，实际 %q", pwd)
	}
	if got, err := crypto.DecryptIfEncrypted(pwd); err != nil || got != "s3cret" {
		t.Fatalf("掩码回退后库中密码解密应得原值，实际 %q (err=%v)", got, err)
	}
	if got := cfg["private_key"]; got != "" {
		t.Fatalf("原值为空应存空串，实际 %v", got)
	}
	hook, _ := cfg["webhook_url"].(string)
	if !strings.HasPrefix(hook, "enc:v1:") || strings.Count(hook, "enc:v1:") != 1 {
		t.Fatalf("掩码回退后库中 webhook_url 应保持单层密文，实际 %q", hook)
	}
	if got, err := crypto.DecryptIfEncrypted(hook); err != nil || got != "https://hook.example/send?key=hook-secret" {
		t.Fatalf("掩码回退后库中 webhook_url 解密应得原值，实际 %q (err=%v)", got, err)
	}
}

// 执行链路：LoadRunGraph 的 defs 与 run_nodes 均为解密明文（executor 消费），
// 而 run_nodes.config_snapshot 落库为密文
func TestLoadRunGraphSnapshotPlaintextForExecutor(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	in := SaveNodesInput{
		NodeName: "ssh",
		NodeType: model.NodeTypeSSHDeploy,
		Config:   model.JSONMap{"host": "10.0.0.1", "password": "s3cret"},
	}
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{in}, ""); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	run := newPendingDAGRun(t, repo, pipeline.ID)
	runUUID, err := uuid.Parse(run.ID)
	if err != nil {
		t.Fatalf("运行 ID 非法: %v", err)
	}
	_, defs, runNodes, err := repo.LoadRunGraph(ctx, runUUID)
	if err != nil {
		t.Fatalf("加载运行图失败: %v", err)
	}
	if got := defs[0].Config["password"]; got != "s3cret" {
		t.Fatalf("executor 读 defs 应得明文密码，实际 %v", got)
	}
	if got := runNodes[0].ConfigSnapshot["password"]; got != "s3cret" {
		t.Fatalf("executor 读快照应得明文密码，实际 %v", got)
	}
	cfg := rawNodeConfig(t, "SELECT config_snapshot FROM pipeline_run_nodes WHERE id = ?", runNodes[0].ID)
	pwd, _ := cfg["password"].(string)
	if !strings.HasPrefix(pwd, "enc:v1:") {
		t.Fatalf("库中 config_snapshot 密码应为密文，实际 %q", pwd)
	}
	if got, err := crypto.DecryptIfEncrypted(pwd); err != nil || got != "s3cret" {
		t.Fatalf("库中 config_snapshot 解密应得原值，实际 %q (err=%v)", got, err)
	}
}

// S2-C：保存 DAG buildkit 节点时校验 context_dir 路径穿越与 build_credential_ids 存在性
func TestSavePipelineNodesBuildKitConfigValidation(t *testing.T) {
	_, svc, pl := seedNodesFixture(t)
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.BuildCredential{}); err != nil {
		t.Fatal(err)
	}
	credRepo := repository.NewBuildCredentialRepository(db)
	svc.SetBuildCredentials(credRepo)
	ctx := context.Background()

	cred := &model.BuildCredential{
		Name:      "ut-dag-bk-" + model.NewUUID()[:8],
		Type:      model.BuildCredentialTypeMavenSettings,
		Secret:    "<settings/>",
		CreatedBy: "ut",
	}
	if err := credRepo.Create(ctx, cred); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(cred) })

	// 1. context_dir 含 .. 路径段被拒
	if _, err := svc.SavePipelineNodes(ctx, pl.ID, []SaveNodesInput{{
		NodeName: "build",
		NodeType: model.NodeTypeBuildKit,
		Config:   model.JSONMap{"context_dir": "../secret"},
	}}, ""); errx.Code(err) != 40001 {
		t.Fatalf("context_dir 含 .. 应返回 40001，实际: %v", err)
	}

	// 2. 不存在的 build_credential_ids 被拒
	if _, err := svc.SavePipelineNodes(ctx, pl.ID, []SaveNodesInput{{
		NodeName: "build",
		NodeType: model.NodeTypeBuildKit,
		Config:   model.JSONMap{"build_credential_ids": []any{"00000000-0000-0000-0000-000000000001"}},
	}}, ""); errx.Code(err) != 40001 {
		t.Fatalf("不存在的 build_credential_ids 应返回 40001，实际: %v", err)
	}

	// 3. 合法 context_dir + 存在的 build_credential_ids 保存成功
	res, err := svc.SavePipelineNodes(ctx, pl.ID, []SaveNodesInput{{
		NodeName: "build",
		NodeType: model.NodeTypeBuildKit,
		Config: model.JSONMap{
			"context_dir":          "services/api",
			"build_credential_ids": []any{cred.ID},
		},
	}}, "")
	if err != nil {
		t.Fatalf("合法 buildkit 配置保存应成功: %v", err)
	}
	if len(res.Nodes) != 1 || res.Nodes[0].Config["context_dir"] != "services/api" {
		t.Fatalf("保存结果不符合预期: %+v", res.Nodes)
	}
}

// S8：SSH_DEPLOY_ENABLED=false 时禁止新增 ssh_deploy 节点，同时保留历史 ssh_deploy 节点可继续保存
func TestSavePipelineNodesSSHDeployFeatureFlag(t *testing.T) {
	_, svc, pl := seedNodesFixture(t)
	ctx := context.Background()

	// 1. 先在开启状态下落库一个历史 ssh_deploy 节点
	svc.SetSSHDeployEnabled(true)
	if _, err := svc.SavePipelineNodes(ctx, pl.ID, []SaveNodesInput{{
		NodeName: "legacy-ssh",
		NodeType: model.NodeTypeSSHDeploy,
		Config:   model.JSONMap{"host": "10.0.0.10", "container_name": "demo"},
	}}, ""); err != nil {
		t.Fatalf("开启开关时应允许保存 ssh_deploy: %v", err)
	}

	// 2. 关闭开关后：保留历史同名节点允许保存（如调整其他节点）
	svc.SetSSHDeployEnabled(false)
	if _, err := svc.SavePipelineNodes(ctx, pl.ID, []SaveNodesInput{
		{
			NodeName: "legacy-ssh",
			NodeType: model.NodeTypeSSHDeploy,
			Config:   model.JSONMap{"host": "10.0.0.10", "container_name": "demo"},
		},
		nodeInput("notify", model.NodeTypeNotify, []string{"legacy-ssh"}, 100),
	}, ""); err != nil {
		t.Fatalf("关闭开关后历史 ssh_deploy 节点应可保留保存: %v", err)
	}

	// 3. 关闭开关后：新增 ssh_deploy 节点必须返回 403
	if _, err := svc.SavePipelineNodes(ctx, pl.ID, []SaveNodesInput{
		{
			NodeName: "legacy-ssh",
			NodeType: model.NodeTypeSSHDeploy,
			Config:   model.JSONMap{"host": "10.0.0.10", "container_name": "demo"},
		},
		{
			NodeName: "new-ssh",
			NodeType: model.NodeTypeSSHDeploy,
			Config:   model.JSONMap{"host": "10.0.0.11", "container_name": "demo2"},
		},
	}, ""); errx.Code(err) != 40301 {
		t.Fatalf("关闭开关后新增 ssh_deploy 应返回 40301，实际: %v (code=%d)", err, errx.Code(err))
	}
}

// 方案 A：同一应用可为 dev / uat 分别建立独立流水线，互不覆盖且部署节点受目标环境强约束
func TestPipelinePerEnvironmentIsolation(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.Pipeline{}, &model.PipelineNode{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	plRepo := repository.NewPipelineRepository(db)
	svc := NewPipelineService(appRepo, plRepo, nil)
	svc.SetEnvironments(envRepo)
	ctx := context.Background()

	app := &model.Application{Name: "app-env-iso-" + model.NewUUID()[:8], GitRepo: "https://git.local/a.git"}
	if err := appRepo.Create(ctx, app); err != nil {
		t.Fatal(err)
	}
	devEnv := &model.Environment{Name: "dev-" + model.NewUUID()[:6], K8sClusterURL: "https://k8s-dev", ArgoCDURL: "https://argo-dev"}
	uatEnv := &model.Environment{Name: "uat-" + model.NewUUID()[:6], K8sClusterURL: "https://k8s-uat", ArgoCDURL: "https://argo-uat"}
	if err := envRepo.Create(ctx, devEnv); err != nil {
		t.Fatal(err)
	}
	if err := envRepo.Create(ctx, uatEnv); err != nil {
		t.Fatal(err)
	}

	plDev, createdDev, err := svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{
		EnvironmentID: devEnv.ID,
		Provider:      model.PipelineProviderDAG,
	})
	if err != nil || !createdDev || plDev.EnvID() != devEnv.ID {
		t.Fatalf("创建 dev 流水线失败: pl=%+v created=%v err=%v", plDev, createdDev, err)
	}
	plUat, createdUat, err := svc.UpsertForApplication(ctx, app.ID, UpsertPipelineInput{
		EnvironmentID: uatEnv.ID,
		Provider:      model.PipelineProviderDAG,
	})
	if err != nil || !createdUat || plUat.EnvID() != uatEnv.ID || plUat.ID == plDev.ID {
		t.Fatalf("创建 uat 流水线应与 dev 独立: dev=%s uat=%s err=%v", plDev.ID, plUat.ID, err)
	}

	// dev 流水线里只能部署到 dev，误配 uat 必须拒绝
	if _, err := svc.SavePipelineNodes(ctx, plDev.ID, []SaveNodesInput{{
		NodeName: "deploy",
		NodeType: model.NodeTypeArgoCDDeploy,
		Config:   model.JSONMap{"app_name": app.Name, "env_name": uatEnv.Name},
	}}, ""); errx.Code(err) != 40001 {
		t.Fatalf("dev 流水线部署节点越界指向 uat 应被拒绝 (40001)，实际: %v", err)
	}
	// dev / uat 分别保存各自目标环境均成功且互不干扰
	if _, err := svc.SavePipelineNodes(ctx, plDev.ID, []SaveNodesInput{{
		NodeName: "deploy-dev",
		NodeType: model.NodeTypeArgoCDDeploy,
		Config:   model.JSONMap{"app_name": app.Name, "env_name": devEnv.Name},
	}}, ""); err != nil {
		t.Fatalf("保存 dev 编排失败: %v", err)
	}
	if _, err := svc.SavePipelineNodes(ctx, plUat.ID, []SaveNodesInput{{
		NodeName: "deploy-uat",
		NodeType: model.NodeTypeArgoCDDeploy,
		Config:   model.JSONMap{"app_name": app.Name, "env_name": uatEnv.Name},
	}}, ""); err != nil {
		t.Fatalf("保存 uat 编排失败: %v", err)
	}

	gotDev, err := svc.GetForApplicationEnv(ctx, app.ID, devEnv.ID)
	if err != nil || gotDev.ID != plDev.ID {
		t.Fatalf("按 dev 查询应返回 dev 流水线: got=%+v err=%v", gotDev, err)
	}
	gotUat, err := svc.GetForApplicationEnv(ctx, app.ID, uatEnv.ID)
	if err != nil || gotUat.ID != plUat.ID {
		t.Fatalf("按 uat 查询应返回 uat 流水线: got=%+v err=%v", gotUat, err)
	}
}
