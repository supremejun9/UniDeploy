package takeover

import (
	"strings"
	"testing"
)

func TestValidateIgnoreFields(t *testing.T) {
	valid := []string{
		"/spec/template/metadata/annotations",
		"/spec/template/metadata/annotations/cattle.io~1timestamp",
		"/metadata/labels",
	}
	if err := ValidateIgnoreFields(valid); err != nil {
		t.Fatalf("valid fields rejected: %v", err)
	}
	cases := []struct {
		name   string
		fields []string
	}{
		{"no leading slash", []string{"spec.replicas"}},
		{"empty segment", []string{"/spec//replicas"}},
		{"whitespace", []string{"/spec/replicas "}},
		{"too long", []string{"/" + strings.Repeat("a", 201)}},
	}
	for _, c := range cases {
		if err := ValidateIgnoreFields(c.fields); err == nil {
			t.Fatalf("%s: expected error, got nil", c.name)
		}
	}
	many := make([]string, MaxIgnoreFields+1)
	for i := range many {
		many[i] = "/f"
	}
	if err := ValidateIgnoreFields(many); err == nil {
		t.Fatal("over-cap list should be rejected")
	}
	if err := ValidateIgnoreFields(nil); err != nil {
		t.Fatalf("nil list should pass: %v", err)
	}
}

func ignoreList(t *testing.T, manifest map[string]any) []map[string]any {
	t.Helper()
	spec := manifest["spec"].(map[string]any)
	list, _ := spec["ignoreDifferences"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, raw := range list {
		e, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("non-map ignoreDifferences entry: %v", raw)
		}
		out = append(out, e)
	}
	return out
}

func TestMergeIgnoreDifferencesKeepsChecksumAndMerges(t *testing.T) {
	manifest := map[string]any{"spec": map[string]any{
		"ignoreDifferences": []any{
			map[string]any{
				"group":        "apps",
				"kind":         "Deployment",
				"jsonPointers": []any{"/spec/template/metadata/annotations/checksum~1config", "/metadata/labels/legacy"},
			},
			map[string]any{"group": "", "kind": "Service", "jsonPointers": []any{"/spec/clusterIP"}},
		},
	}}
	// 用户列表整体覆写旧的非 checksum 字段（legacy 被替换），checksum 免管保留
	if err := MergeIgnoreDifferences(manifest, []string{
		"/spec/template/metadata/annotations/cattle.io~1timestamp",
		"/spec/template/metadata/annotations/checksum~1config",
	}); err != nil {
		t.Fatalf("merge failed: %v", err)
	}
	list := ignoreList(t, manifest)
	if len(list) != 2 {
		t.Fatalf("entries = %d, want 2 (Deployment merged + Service kept)", len(list))
	}
	deployEntry := list[0]
	if deployEntry["kind"] != "Deployment" {
		t.Fatalf("first entry kind = %v, want Deployment", deployEntry["kind"])
	}
	ptrs := deployEntry["jsonPointers"].([]any)
	want := []string{
		"/spec/template/metadata/annotations/cattle.io~1timestamp",
		"/spec/template/metadata/annotations/checksum~1config",
	}
	if len(ptrs) != len(want) {
		t.Fatalf("pointers = %v, want %v", ptrs, want)
	}
	for i := range want {
		if ptrs[i] != want[i] {
			t.Fatalf("pointers[%d] = %v, want %v", i, ptrs[i], want[i])
		}
	}
	svc := list[1]
	if svc["kind"] != "Service" {
		t.Fatalf("service entry overwritten: %v", svc)
	}
}

func TestMergeIgnoreDifferencesClearRemovesKey(t *testing.T) {
	manifest := map[string]any{"spec": map[string]any{
		"ignoreDifferences": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "jsonPointers": []any{"/metadata/labels/x"}},
		},
	}}
	if err := MergeIgnoreDifferences(manifest, nil); err != nil {
		t.Fatalf("merge failed: %v", err)
	}
	spec := manifest["spec"].(map[string]any)
	if _, ok := spec["ignoreDifferences"]; ok {
		t.Fatal("empty merge result should remove ignoreDifferences key")
	}
}

func TestMergeIgnoreDifferencesNilSpec(t *testing.T) {
	if err := MergeIgnoreDifferences(map[string]any{}, []string{"/a"}); err == nil {
		t.Fatal("missing spec should error")
	}
}
