package takeover

import (
	"fmt"
	"sort"
	"strings"
)

// checksum 注解免管指针前缀（Check 前缀含 ~1 转义后的 "checksum/"）
const checksumPointerPrefix = "/spec/template/metadata/annotations/checksum~1"

// MaxIgnoreFields 单应用免管字段上限：防误粘贴大列表把整个工作负载免管成盲区
const MaxIgnoreFields = 32

// ValidateIgnoreFields 校验用户配置的免管字段（JSON Pointer 格式）：
// 必须以 / 开头、不得含空段与空白字符、单条 ≤200 字符、总数 ≤ MaxIgnoreFields
func ValidateIgnoreFields(fields []string) error {
	if len(fields) > MaxIgnoreFields {
		return fmt.Errorf("免管字段最多 %d 条，当前 %d 条", MaxIgnoreFields, len(fields))
	}
	for i, p := range fields {
		if !strings.HasPrefix(p, "/") {
			return fmt.Errorf("第 %d 条免管字段 %q 不是合法 JSON Pointer：必须以 / 开头（如 /spec/template/metadata/annotations）", i+1, p)
		}
		if strings.Contains(p, "//") {
			return fmt.Errorf("第 %d 条免管字段 %q 含空路径段", i+1, p)
		}
		if strings.ContainsAny(p, " \t\n\r") {
			return fmt.Errorf("第 %d 条免管字段 %q 含空白字符", i+1, p)
		}
		if len(p) > 200 {
			return fmt.Errorf("第 %d 条免管字段超过 200 字符", i+1)
		}
	}
	return nil
}

// MergeIgnoreDifferences 把用户免管字段合并进 ArgoCD Application 清单的
// spec.ignoreDifferences（原地修改 manifest）：登记时生成的 checksum/* 注解免管
// 必须保留（其余字段重排去重），hpaManaged=true 时强制保留 /spec/replicas，非 apps/Deployment 的条目原样不动；
// 合并后为空则删除该键（与模板「len>0 才渲染」口径一致）
func MergeIgnoreDifferences(manifest map[string]any, userFields []string, hpaManaged ...bool) error {
	spec, _ := manifest["spec"].(map[string]any)
	if spec == nil {
		return fmt.Errorf("ArgoCD 应用清单缺少 spec")
	}
	rawList, _ := spec["ignoreDifferences"].([]any)
	kept := make([]any, 0, len(rawList))
	var systemPointers []string
	if len(hpaManaged) > 0 && hpaManaged[0] {
		systemPointers = append(systemPointers, "/spec/replicas")
	}
	for _, raw := range rawList {
		entry, ok := raw.(map[string]any)
		if !ok || entry["group"] != "apps" || entry["kind"] != "Deployment" {
			kept = append(kept, raw)
			continue
		}
		// 保留 checksum 注解免管
		switch pointers := entry["jsonPointers"].(type) {
		case []any:
			for _, p := range pointers {
				if s, _ := p.(string); s != "" && strings.HasPrefix(s, checksumPointerPrefix) {
					systemPointers = append(systemPointers, s)
				}
			}
		case []string:
			for _, s := range pointers {
				if s != "" && strings.HasPrefix(s, checksumPointerPrefix) {
					systemPointers = append(systemPointers, s)
				}
			}
		}
	}
	merged := mergePointerSet(systemPointers, userFields)
	if len(merged) == 0 {
		delete(spec, "ignoreDifferences")
		return nil
	}
	out := make([]any, 0, len(merged)+len(kept))
	ptrs := make([]any, len(merged))
	for i, p := range merged {
		ptrs[i] = p
	}
	out = append(out, map[string]any{
		"group":        "apps",
		"kind":         "Deployment",
		"jsonPointers": ptrs,
	})
	out = append(out, kept...)
	spec["ignoreDifferences"] = out
	return nil
}

// mergePointerSet 去重 + 排序（checksum 与用户字段合并为单一 Deployment 条目）
func mergePointerSet(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, p := range a {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range b {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}
