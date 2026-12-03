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
// deploymentObservationTarget）是纯函数，依赖调用方先 ScopeAppToEnv/scopeAppToTargetEnv
// 就地改 app.GitOps——跨环境毕业环境在绑定表有独立行，不 scope 会读到他环境部署源串环境。
// 该约束没有编译期保护，本测试静态扫描 service 包非测试源码：任何 resolve* 调用所在
// 函数体内、调用点之前必须出现 scope 调用（内部转发函数白名单除外），
// 防止未来新增调用点漏 scope。
func TestDeploymentTargetResolveCallersAreScoped(t *testing.T) {
	guarded := map[string]bool{
		"resolveDeploymentTarget":     true,
		"deploymentTargetForRecord":   true,
		"deploymentObservationTarget": true,
	}
	// 内部转发链：这两个函数自身调用 resolve，由它们的调用方负责 scope
	internalForwarders := map[string]bool{
		"deploymentTargetForRecord":   true,
		"deploymentObservationTarget": true,
	}
	scopeSelectors := map[string]bool{
		"scopeAppToTargetEnv": true,
		"ScopeAppToEnv":       true,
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
					if scopeSelectors[fun.Sel.Name] {
						data.scopePos = append(data.scopePos, call.Pos())
					}
				}
			}
			return true
		})
	}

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
						"（"+fset.Position(call.pos).String()+"）前无 ScopeAppToEnv/scopeAppToTargetEnv，存在串环境风险")
			}
		}
	}
	if len(violations) > 0 {
		t.Fatalf("发现 %d 处未 scope 的部署目标解析调用：\n%s", len(violations), strings.Join(violations, "\n"))
	}
}
