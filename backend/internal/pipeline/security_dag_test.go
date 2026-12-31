package pipeline

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func nodeStatusOf(f *fixture, name string) string {
	for _, rn := range f.store.runNodes[f.runID] {
		if rn.NodeName == name {
			return rn.Status
		}
	}
	return ""
}

func TestEngineAdvisoryWarningPreservesOutputsAndContinues(t *testing.T) {
	defs := []*model.PipelineNode{
		def("codeql-1", model.NodeTypeCodeQLScan),
		def("sonar-1", model.NodeTypeSonarQubeScan, "codeql-1"),
	}
	var downstreamSawSarif string
	f := newFixture(defs, nil)
	f.store.runs[f.runID].Parameters = model.ParamMap{"ENABLE_CODEQL_SCAN": "true"}

	f.engine.RegisterExecutor(&mockExecutor{
		typ: model.NodeTypeCodeQLScan,
		tr:  f.tr,
		run: func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("SARIF_ARTIFACT_KEY", "runs/"+f.runID.String()+"/sarif-test.sarif")
			tc.ReportOutput("CODEQL_ISSUE_COUNT", "3")
			return NewAdvisoryWarning("CodeQL 检出 3 项安全风险", nil)
		},
	})
	f.engine.RegisterExecutor(&mockExecutor{
		typ: model.NodeTypeSonarQubeScan,
		tr:  f.tr,
		run: func(_ context.Context, tc *TaskContext) error {
			downstreamSawSarif = tc.Variables["SARIF_ARTIFACT_KEY"]
			return nil
		},
	})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	run := f.store.runs[f.runID]
	if run.Status != model.PipelineRunStatusSuccess {
		t.Fatalf("run.Status = %q, want %q", run.Status, model.PipelineRunStatusSuccess)
	}
	if !run.HasWarning || run.WarningCount != 1 {
		t.Fatalf("run warning flags = (%v, %d), want (true, 1)", run.HasWarning, run.WarningCount)
	}
	if st := nodeStatusOf(f, "codeql-1"); st != model.NodeStatusWarning {
		t.Fatalf("codeql-1 status = %q, want %q", st, model.NodeStatusWarning)
	}
	if st := nodeStatusOf(f, "sonar-1"); st != model.NodeStatusSuccess {
		t.Fatalf("sonar-1 status = %q, want %q", st, model.NodeStatusSuccess)
	}
	if downstreamSawSarif == "" {
		t.Fatalf("downstream sonar-1 did not receive SARIF_ARTIFACT_KEY from warning node")
	}
}

func TestEnginePassThroughSkipUnblocksConvergingSonarQube(t *testing.T) {
	defs := []*model.PipelineNode{
		def("javac-1", model.NodeTypeJavaCompile),
		{
			NodeName:  "murphy-1",
			NodeType:  model.NodeTypeMurphySecScan,
			DependsOn: model.StringSlice{"javac-1"},
			Config:    model.JSONMap{"default_enabled": true},
		},
		{
			NodeName:  "codeql-1",
			NodeType:  model.NodeTypeCodeQLScan,
			DependsOn: model.StringSlice{"javac-1"},
			Config:    model.JSONMap{"auto_enable_branches": "release/*,master"},
		},
		def("sonar-1", model.NodeTypeSonarQubeScan, "murphy-1", "codeql-1"),
	}
	f := newFixture(defs, nil)
	// feature/login 未命中 release/*,master，且本次也关掉组件扫描：测试双路不同跳过原因汇聚时不发生 __skip_reason 变量冲突
	f.store.runs[f.runID].Parameters = model.ParamMap{
		"GIT_REF":            "feature/login",
		"RUN_COMPONENT_SCAN": "false",
	}

	sonarExecuted := false
	f.engine.RegisterExecutor(&mockExecutor{
		typ: model.NodeTypeJavaCompile,
		tr:  f.tr,
		run: func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("COMPILED_WORKSPACE_REF", "runs/"+f.runID.String()+"/compiled.tar.gz")
			return nil
		},
	})
	f.engine.RegisterExecutor(&mockExecutor{
		typ: model.NodeTypeMurphySecScan,
		tr:  f.tr,
		run: func(_ context.Context, _ *TaskContext) error {
			t.Fatal("murphy-1 should have been condition-skipped")
			return nil
		},
	})
	f.engine.RegisterExecutor(&mockExecutor{
		typ: model.NodeTypeCodeQLScan,
		tr:  f.tr,
		run: func(_ context.Context, _ *TaskContext) error {
			t.Fatal("codeql-1 should have been condition-skipped")
			return nil
		},
	})
	f.engine.RegisterExecutor(&mockExecutor{
		typ: model.NodeTypeSonarQubeScan,
		tr:  f.tr,
		run: func(_ context.Context, tc *TaskContext) error {
			sonarExecuted = true
			if _, leaked := tc.Variables["__skip_reason"]; leaked {
				t.Fatal("internal __skip_reason metadata leaked into downstream Variables")
			}
			if tc.Variables["COMPILED_WORKSPACE_REF"] == "" {
				t.Fatal("expected COMPILED_WORKSPACE_REF to traverse through pass-through skipped nodes")
			}
			return nil
		},
	})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !sonarExecuted {
		t.Fatal("expected converging sonar-1 to execute when upstream scans were pass-through skipped")
	}
	if nodeStatusOf(f, "murphy-1") != model.NodeStatusSkipped || nodeStatusOf(f, "codeql-1") != model.NodeStatusSkipped {
		t.Fatalf("expected murphy-1 & codeql-1 to be skipped, got %s / %s", nodeStatusOf(f, "murphy-1"), nodeStatusOf(f, "codeql-1"))
	}
	if nodeStatusOf(f, "sonar-1") != model.NodeStatusSuccess {
		t.Fatalf("sonar-1 status = %s, want success", nodeStatusOf(f, "sonar-1"))
	}
}

func TestShouldEnableCodeQLBranchRules(t *testing.T) {
	cfg := model.JSONMap{"auto_enable_branches": "release/*,hotfix/*,master,main"}

	if ok, _ := ShouldEnableCodeQL(cfg, map[string]string{"GIT_REF": "feature/ui-polish"}); ok {
		t.Fatal("expected feature/ui-polish to default to false")
	}
	if ok, _ := ShouldEnableCodeQL(cfg, map[string]string{"GIT_REF": "release/2026.12.30"}); !ok {
		t.Fatal("expected release/2026.12.30 to match release/*")
	}
	if ok, _ := ShouldEnableCodeQL(cfg, map[string]string{"GIT_REF": "release/2026.12.30", "SKIP_SECURITY_SCAN": "true"}); ok {
		t.Fatal("expected SKIP_SECURITY_SCAN=true to override branch rule")
	}
	if ok, _ := ShouldEnableCodeQL(cfg, map[string]string{"GIT_REF": "feature/ui", "ENABLE_CODEQL_SCAN": "true"}); !ok {
		t.Fatal("expected explicit ENABLE_CODEQL_SCAN=true to enable on feature branch")
	}
}

func TestEnforcingSecurityGateCannotBeBypassedWithoutActor(t *testing.T) {
	enforcingMurphy := &model.PipelineNode{
		NodeName: "murphy-enforcing",
		NodeType: model.NodeTypeMurphySecScan,
		Config:   model.JSONMap{"policy": "enforcing"},
	}
	enforcingCodeQL := &model.PipelineNode{
		NodeName: "codeql-enforcing",
		NodeType: model.NodeTypeCodeQLScan,
		Config:   model.JSONMap{"policy": "enforcing", "auto_enable_branches": "release/*"},
	}
	enforcingSonar := &model.PipelineNode{
		NodeName: "sonar-enforcing",
		NodeType: model.NodeTypeSonarQubeScan,
		Config:   model.JSONMap{"policy": "enforcing"},
	}
	advisoryMurphy := &model.PipelineNode{
		NodeName: "murphy-advisory",
		NodeType: model.NodeTypeMurphySecScan,
		Config:   model.JSONMap{"policy": "advisory"},
	}

	// 1. 识别所有试图跳过的 enforcing 节点
	got := EnforcingNodesRequestedToSkip(
		[]*model.PipelineNode{enforcingMurphy, enforcingCodeQL, enforcingSonar, advisoryMurphy},
		map[string]string{ParamSkipSecurityScan: "true"},
	)
	if len(got) != 3 {
		t.Fatalf("EnforcingNodesRequestedToSkip(skipAll) = %v, want 3 nodes", got)
	}

	// 2. 无合法 bypass actor 时，enforcing 节点禁止被 SKIP_SECURITY_SCAN 或单节点关闭开关跳过
	if skip, _ := evaluateNodeSkipCondition(enforcingMurphy, map[string]string{ParamSkipSecurityScan: "true"}); skip {
		t.Fatal("enforcing murphysec_scan must not be skipped without bypass actor")
	}
	if skip, _ := evaluateNodeSkipCondition(enforcingMurphy, map[string]string{ParamRunComponentScan: "false"}); skip {
		t.Fatal("enforcing murphysec_scan must not be skipped by RUN_COMPONENT_SCAN=false without bypass actor")
	}
	if skip, _ := evaluateNodeSkipCondition(enforcingSonar, map[string]string{ParamRunSonarQubeScan: "false"}); skip {
		t.Fatal("enforcing sonarqube_scan must not be skipped by RUN_SONARQUBE_SCAN=false without bypass actor")
	}
	if ok, _ := ShouldEnableCodeQL(enforcingCodeQL.Config, map[string]string{"GIT_REF": "release/v1", ParamSkipSecurityScan: "true"}); !ok {
		t.Fatal("enforcing codeql_scan on matching branch must not be disabled without bypass actor")
	}

	// 3. 合法 bypass actor（服务端校验 ops/admin 后签发）允许紧急豁免并在原因中留痕
	if skip, reason := evaluateNodeSkipCondition(enforcingMurphy, map[string]string{
		ParamSkipSecurityScan:        "true",
		ParamSecurityGateBypassActor: "ops-alice",
	}); !skip || reason == "" {
		t.Fatalf("expected enforcing murphysec_scan to skip with bypass actor, got skip=%v reason=%q", skip, reason)
	}
	if ok, _ := ShouldEnableCodeQL(enforcingCodeQL.Config, map[string]string{
		"GIT_REF":                    "release/v1",
		ParamSkipSecurityScan:        "true",
		ParamSecurityGateBypassActor: "admin-bob",
	}); ok {
		t.Fatal("expected enforcing codeql_scan to allow bypass with bypass actor")
	}

	// 4. advisory 节点仍允许直接跳过
	if skip, _ := evaluateNodeSkipCondition(advisoryMurphy, map[string]string{ParamSkipSecurityScan: "true"}); !skip {
		t.Fatal("advisory murphysec_scan should still allow SKIP_SECURITY_SCAN=true")
	}
}
