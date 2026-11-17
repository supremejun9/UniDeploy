package integration

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
)

// TestFrontendContractDrift 前后端契约漂移门禁（轻量版，替代完整 codegen）：
// 后端 model 的 json tag 键集合必须与前端 types 的 interface 顶层键集合一致，
// 权限键表必须与前端 PERM 一致。任何一侧漂移都会让本测试（与 CI）失败。
// 维护约定：后端增删 model 字段 / 权限键时，同步更新 frontend/src/types 与
// frontend/src/auth/permissions.ts，并按需扩展下方 contractCases 映射。
//
// 覆盖策略：只锁定「前端直接消费」的核心列表/详情契约（见 contractCases），
// 请求体与嵌套明细（如 PipelineFailureDetail）由消费方编译期与运行时兜底，
// 不在本门禁范围——避免为低风险面维护高成本映射。

// repoRootFromTester 以本文件位置推导仓库根（go test cwd 为包目录，跨包相对路径不稳）
func repoRootFromTester(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("无法定位测试文件路径")
	}
	// 本文件位于 <root>/backend/tests/integration/contract_drift_test.go，上溯四级到仓库根
	return filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(thisFile))))
}

func readRepoFile(t *testing.T, root, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatalf("读取前端源文件失败 %s: %v", rel, err)
	}
	return string(data)
}

func sortStrings(s []string) { sort.Strings(s) }

type contractCase struct {
	name        string
	model       any
	frontendRel string // 相对仓库根的 types 文件
	iface       string // 前端 interface 名
	// subsetOnly 单向校验（前端键 ⊆ 后端键）：用于视图/响应类型——后端可多给字段（前端不消费不报），
	// 前端消费的键必须存在；false 为编辑往返契约的双向严格比对
	subsetOnly bool
	// extraFrontendOK 允许前端多出的键白名单（后端由 handler 层 DTO 聚合而非 model 本体，注明来源）
	extraFrontendOK map[string]struct{}
}

func contractCases() []contractCase {
	return []contractCase{
		{"Pipeline", model.Pipeline{}, "frontend/src/types/pipeline.ts", "Pipeline", false, nil},
		{"PipelineRun", model.PipelineRun{}, "frontend/src/types/pipeline.ts", "PipelineRun", false, nil},
		// 运行节点视图：响应多给 created_at/updated_at 属正常，单向校验
		{"PipelineRunNodeView", service.RunNodeView{}, "frontend/src/types/pipeline.ts", "PipelineRunNodeView", true, nil},
		{"PipelineNodeApproval", model.PipelineApproval{}, "frontend/src/types/pipeline.ts", "PipelineNodeApproval", false, nil},
		{"Environment", model.Environment{}, "frontend/src/types/environment.ts", "Environment", false, nil},
		{"DeploymentRecord", model.DeploymentRecord{}, "frontend/src/types/deployment.ts", "DeploymentRecord", false, nil},
		{"Application", model.Application{}, "frontend/src/types/application.ts", "Application", false, nil},
		// roles 由 user_handler.go userWithRoles DTO 聚合（显式分配优先，回退主角色），不在 model.User 本体
		{"User", model.User{}, "frontend/src/types/user.ts", "User", false, map[string]struct{}{"roles": {}}},
	}
}

// jsonKeys 反射提取 struct 顶层 json tag（跳过 `-`；匿名嵌入展平其键）
func jsonKeys(v any) map[string]struct{} {
	keys := map[string]struct{}{}
	rt := reflect.TypeOf(v)
	if rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if f.Anonymous && f.Tag.Get("json") == "" {
			for k := range jsonKeys(reflect.New(f.Type).Interface()) {
				keys[k] = struct{}{}
			}
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		keys[name] = struct{}{}
	}
	return keys
}

// 前端 interface 顶层字段行：两空格缩进 + 标识符 + 可选 `?` + 冒号
var (
	tsFieldRe   = regexp.MustCompile(`^  ([A-Za-z][A-Za-z0-9_]*)(\?)?: `)
	tsCommentRe = regexp.MustCompile(`^\s*(//|\*|/\*\**)`)
)

// tsInterfaceKeys 解析前端 TS 文件中指定 interface 的顶层键集合（嵌套类型不展开，
// 体边界以顶层 `}` 收口——否则 body 会吞掉文件中后续 interface 的字段）
func tsInterfaceKeys(t *testing.T, content, iface string) map[string]struct{} {
	t.Helper()
	lines := strings.Split(content, "\n")
	declRe := regexp.MustCompile(`^export interface ([A-Za-z0-9_]+) \{`)
	inTarget := false
	keys := map[string]struct{}{}
	for _, line := range lines {
		if !inTarget {
			if m := declRe.FindStringSubmatch(line); m != nil && m[1] == iface {
				inTarget = true
			}
			continue
		}
		if strings.TrimRight(line, " \t\r") == "}" {
			return keys
		}
		if tsCommentRe.MatchString(line) {
			continue
		}
		if m := tsFieldRe.FindStringSubmatch(line); m != nil {
			keys[m[1]] = struct{}{}
		}
	}
	if !inTarget {
		t.Fatalf("前端类型文件中未找到 interface %s", iface)
	}
	return keys
}

func TestFrontendContractDrift(t *testing.T) {
	root := repoRootFromTester(t)
	for _, tc := range contractCases() {
		t.Run(tc.name, func(t *testing.T) {
			goKeys := jsonKeys(tc.model)
			content := readRepoFile(t, root, tc.frontendRel)
			tsKeys := tsInterfaceKeys(t, content, tc.iface)

			var missingInTS, missingInGO []string
			for k := range goKeys {
				if _, ok := tsKeys[k]; !ok {
					missingInTS = append(missingInTS, k)
				}
			}
			for k := range tsKeys {
				if _, ok := goKeys[k]; !ok {
					if _, allowed := tc.extraFrontendOK[k]; allowed {
						continue
					}
					missingInGO = append(missingInGO, k)
				}
			}
			if tc.subsetOnly {
				// 视图/响应类型：后端多给字段前端不消费属正常，只查前端消费键存在
				missingInTS = nil
			}
			if len(missingInTS) > 0 || len(missingInGO) > 0 {
				sortStrings(missingInTS)
				sortStrings(missingInGO)
				t.Fatalf("契约漂移 [%s ↔ %s]：\n  后端有前端缺: %v\n  前端有后端缺: %v\n  同步 frontend/src/types 或核对 json tag",
					tc.name, tc.iface, missingInTS, missingInGO)
			}
		})
	}
}

func TestFrontendPermissionKeysDrift(t *testing.T) {
	root := repoRootFromTester(t)
	content := readRepoFile(t, root, "frontend/src/auth/permissions.ts")
	goPerms := map[string]struct{}{}
	for _, p := range model.AllPermissions {
		goPerms[p] = struct{}{}
	}
	// 前端 PERM 表条目形态：Key: 'module:action'
	permValueRe := regexp.MustCompile(`(?m)^\s+[A-Za-z][A-Za-z0-9_]*: '([a-z]+:[a-z]+)'`)
	tsPerms := map[string]struct{}{}
	for _, m := range permValueRe.FindAllStringSubmatch(content, -1) {
		tsPerms[m[1]] = struct{}{}
	}
	var missingInTS, missingInGO []string
	for p := range goPerms {
		if _, ok := tsPerms[p]; !ok {
			missingInTS = append(missingInTS, p)
		}
	}
	for p := range tsPerms {
		if _, ok := goPerms[p]; !ok {
			missingInGO = append(missingInGO, p)
		}
	}
	if len(missingInTS) > 0 || len(missingInGO) > 0 {
		t.Fatalf("权限键漂移：\n  后端有前端缺: %v\n  前端有后端缺: %v\n  同步 frontend/src/auth/permissions.ts 或 model.AllPermissions",
			missingInTS, missingInGO)
	}
}
