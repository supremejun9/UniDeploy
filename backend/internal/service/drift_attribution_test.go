package service

import (
	"sort"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1 "k8s.io/api/apps/v1"
)

func TestClassifyDriftManager(t *testing.T) {
	cases := []struct {
		manager string
		want    string
	}{
		{"argocd-controller", DriftManagerArgoCD},
		{"argocd-notifications", DriftManagerArgoCD},
		{"kubectl-client-side-apply", DriftManagerKubectl},
		{"kubectl-edit", DriftManagerKubectl},
		{"kubectl-rollout", DriftManagerKubectl},
		{"rancher", DriftManagerRancher},
		{"rancher-provisioner", DriftManagerRancher},
		{"deployment-controller", DriftManagerSystem},
		{"kube-controller-manager", DriftManagerSystem},
		{"replicaset-controller", DriftManagerSystem},
		{"helm", DriftManagerOther},
		{"terraform", DriftManagerOther},
		{"some-operator", DriftManagerOther},
	}
	for _, c := range cases {
		if got := classifyDriftManager(c.manager); got != c.want {
			t.Errorf("classifyDriftManager(%q) = %q, want %q", c.manager, got, c.want)
		}
	}
}

func fieldsV1(t *testing.T, raw string) *metav1.FieldsV1 {
	t.Helper()
	return &metav1.FieldsV1{Raw: []byte(raw)}
}

func TestExtractFieldPaths(t *testing.T) {
	fv := fieldsV1(t, `{"f:metadata":{"f:annotations":{"f:cattle.io/timestamp":{}},"f:labels":{"f:app":{}}},"f:spec":{"f:replicas":{},"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"main\"}":{"f:image":{}}}}}}}`)
	got := extractFieldPaths(fv, 20)
	want := []string{
		"metadata.annotations.cattle.io/timestamp",
		"metadata.labels.app",
		"spec.replicas",
		"spec.template.spec.containers.[main].image",
	}
	// 同层字段顺序取决于 Go map 遍历，随机：排序后比较
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("extractFieldPaths = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("path[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestExtractFieldPathsLimits(t *testing.T) {
	fv := fieldsV1(t, `{"f:a":{"f:b":{"f:c":{"f:d":{"f:e":{"f:f":{"f:g":{}}}}}}}}`)
	got := extractFieldPaths(fv, 20)
	if len(got) == 0 || len(got) > 20 {
		t.Fatalf("deep path extraction out of bounds: %v", got)
	}
	many := `{"f:x1":{},"f:x2":{},"f:x3":{},"f:x4":{},"f:x5":{},"f:x6":{},"f:x7":{},"f:x8":{},"f:x9":{},"f:x10":{},"f:x11":{},"f:x12":{},"f:x13":{},"f:x14":{},"f:x15":{},"f:x16":{},"f:x17":{},"f:x18":{},"f:x19":{},"f:x20":{},"f:x21":{}}`
	if got := extractFieldPaths(fieldsV1(t, many), 20); len(got) != 20 {
		t.Fatalf("maxPaths cap = %d, want 20", len(got))
	}
	if got := extractFieldPaths(nil, 20); got != nil {
		t.Fatalf("nil fieldsV1 should return nil, got %v", got)
	}
}

func ts(s string) *metav1.Time {
	parsed, _ := time.Parse(time.RFC3339, s)
	return &metav1.Time{Time: parsed}
}

func TestAnalyzeManagedFieldsAndSuspect(t *testing.T) {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		ManagedFields: []metav1.ManagedFieldsEntry{
			{Manager: "argocd-controller", Operation: "Update", Time: ts("2026-12-15T10:00:00Z")},
			{Manager: "kubectl-client-side-apply", Operation: "Update", Time: ts("2026-12-15T09:30:00Z")},
			{Manager: "rancher", Operation: "Apply", Time: ts("2026-12-15T08:00:00Z")},
			{Manager: "deployment-controller", Operation: "Update", Time: ts("2026-12-15T10:05:00Z")},
		},
	}}
	entries := analyzeManagedFields(d)
	if len(entries) != 4 {
		t.Fatalf("entries = %d, want 4", len(entries))
	}
	// 时间倒序：系统控制器（10:05）→ argocd（10:00）→ kubectl（09:30）→ rancher（08:00）
	if entries[0].Manager != "deployment-controller" || entries[1].Manager != "argocd-controller" {
		t.Fatalf("sort order wrong: %v", entries)
	}
	suspect := suspectOf(entries)
	if suspect == nil || suspect.Manager != "kubectl-client-side-apply" {
		t.Fatalf("suspect = %+v, want kubectl-client-side-apply", suspect)
	}
	if suspect.Operation != "Update" || suspect.Time != "2026-12-15T09:30:00Z" {
		t.Fatalf("suspect detail = %+v", suspect)
	}
}

func TestSuspectOfArgoCDOnly(t *testing.T) {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		ManagedFields: []metav1.ManagedFieldsEntry{
			{Manager: "argocd-controller", Operation: "Update", Time: ts("2026-12-15T10:00:00Z")},
			{Manager: "deployment-controller", Operation: "Update", Time: ts("2026-12-15T10:05:00Z")},
		},
	}}
	if suspect := suspectOf(analyzeManagedFields(d)); suspect != nil {
		t.Fatalf("argocd-only should have no suspect, got %+v", suspect)
	}
}

func TestBuildDriftSignature(t *testing.T) {
	e := &DriftAttributionEntry{Manager: "kubectl-edit", Operation: "Update", Time: "2026-12-15T09:30:00Z"}
	got := buildDriftSignature("dev", "demo-app-dev", e)
	want := "dev|demo-app-dev|kubectl-edit|Update|2026-12-15T09:30:00Z"
	if got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
	e2 := &DriftAttributionEntry{Manager: "kubectl-edit", Operation: "Update", Time: "2026-12-15T11:00:00Z"}
	if buildDriftSignature("dev", "demo-app-dev", e2) == got {
		t.Fatal("new write time must produce a new signature")
	}
}

func TestAnalyzeManagedFieldsWithPreTakeoverBaseline(t *testing.T) {
	// 模拟「接管待首同步」应用：尚无 argocd-controller 记录，但存在半年前接管前的 kubectl-patch 记录
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		ManagedFields: []metav1.ManagedFieldsEntry{
			{Manager: "kube-controller-manager", Operation: "Update", Time: ts("2026-12-08T10:10:00Z")},
			{Manager: "kubectl-patch", Operation: "Update", Time: ts("2026-06-08T10:09:00Z")},
		},
	}}
	takeoverAt, _ := time.Parse(time.RFC3339, "2026-12-20T00:00:00Z")
	entries := analyzeManagedFieldsWithBaseline(d, takeoverAt)
	suspect := suspectOf(entries)
	if suspect == nil || !suspect.Stale {
		t.Fatalf("纳管前的陈年 kubectl 记录应标记为 Stale=true，实际: %+v", suspect)
	}
}
