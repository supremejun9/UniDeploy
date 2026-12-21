package service

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 部署目标解析三函数（resolveDeploymentTarget / deploymentTargetForRecord /
// deploymentObservationTarget）是纯函数，目标环境的 GitOps 绑定由调用方显式解析
// （envBinding / gitopsBindingForEnv / GitOpsBindingForEnv）后作为独立参数传入。
// 历史实现靠 scopeAppToTargetEnv 就地变异 app.GitOps，隐式变异无法靠编译器防护；
// 本测试静态扫描 service 包非测试源码，双护栏：
//  1. 任何 resolve* 调用所在函数体内、调用点之前必须出现绑定解析调用
//     （内部转发函数白名单除外），防止未来新增调用点漏传绑定串环境；
//  2. 禁止对 app.GitOps 就地变异（写点仅允许 application_gitops_init.go 的
//     创建应用主绑定初始化），防止变异式 scope 回潮。
func TestDeploymentTargetResolveCallersAreScoped(t *testing.T) {
	guarded := map[string]bool{
		"resolveDeploymentTarget":     true,
		"deploymentTargetForRecord":   true,
		"deploymentObservationTarget": true,
	}
	// 内部转发链：这两个函数自身调用 resolve，由它们的调用方负责解析绑定
	internalForwarders := map[string]bool{
		"deploymentTargetForRecord":   true,
		"deploymentObservationTarget": true,
	}
	bindingResolvers := map[string]bool{
		"envBinding":          true,
		"gitopsBindingForEnv": true,
		"GitOpsBindingForEnv": true,
		"scopeAppToTargetEnv": true,
		"ScopeAppToEnv":       true,
	}
	// gitops 主绑定的唯一合法写点（创建应用时初始化 applications.gitops）
	gitopsMutationAllowlist := map[string]bool{
		"application_gitops_init.go": true,
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	type funcKey struct {
		name string
		pos  token.Pos
	}
	type fnData struct {
		name     string
		scopePos []token.Pos
		guarded  []struct {
			pos    token.Pos
			callee string
		}
	}
	collect := map[funcKey]*fnData{}
	ensure := func(k funcKey) *fnData {
		if collect[k] == nil {
			collect[k] = &fnData{name: k.name}
		}
		return collect[k]
	}

	var walk func(n ast.Node, key funcKey)
	walk = func(n ast.Node, key funcKey) {
		ast.Inspect(n, func(child ast.Node) bool {
			if child != n {
				// 嵌套函数自成作用域，独立收集
				switch fn := child.(type) {
				case *ast.FuncDecl:
					nk := funcKey{fn.Name.Name, fn.Pos()}
					ensure(nk)
					walk(fn, nk)
					return false
				case *ast.FuncLit:
					nk := funcKey{"funcLit@" + fset.Position(fn.Pos()).String(), fn.Pos()}
					ensure(nk)
					walk(fn, nk)
					return false
				}
				return true
			}
			if call, ok := n.(*ast.CallExpr); ok {
				data := ensure(key)
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					if guarded[fun.Name] {
						data.guarded = append(data.guarded, struct {
							pos    token.Pos
							callee string
						}{call.Pos(), fun.Name})
					}
				case *ast.SelectorExpr:
					if bindingResolvers[fun.Sel.Name] {
						data.scopePos = append(data.scopePos, call.Pos())
					}
				}
			}
			return true
		})
	}

	mutations := []string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, file, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		walk(f, funcKey{"<file>", f.Pos()})
		if !gitopsMutationAllowlist[filepath.Base(file)] {
			ast.Inspect(f, func(n ast.Node) bool {
				if assign, ok := n.(*ast.AssignStmt); ok {
					for _, lhs := range assign.Lhs {
						if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "GitOps" {
							mutations = append(mutations,
								fset.Position(assign.Pos()).String()+" 禁止就地变异 .GitOps（显式传绑定参数，禁止 scope 式回潮）")
						}
					}
				}
				return true
			})
		}
	}

	violations := []string{}
	for key, data := range collect {
		if len(data.guarded) == 0 || internalForwarders[data.name] {
			continue
		}
		for _, call := range data.guarded {
			scopedBefore := false
			for _, sp := range data.scopePos {
				if sp < call.pos {
					scopedBefore = true
					break
				}
			}
			if !scopedBefore {
				violations = append(violations,
					fset.Position(key.pos).String()+" 函数 "+data.name+" 中调用 "+call.callee+
						"（"+fset.Position(call.pos).String()+"）前无绑定解析（envBinding/gitopsBindingForEnv/GitOpsBindingForEnv），存在串环境风险")
			}
		}
	}
	violations = append(violations, mutations...)
	if len(violations) > 0 {
		t.Fatalf("发现 %d 处部署目标解析护栏违规：\n%s", len(violations), strings.Join(violations, "\n"))
	}
}
