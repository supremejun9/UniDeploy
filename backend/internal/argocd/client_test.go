package argocd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
)

type fakeArgoCD struct {
	server       *httptest.Server
	created      map[string]any
	updated      map[string]any
	synced       []string
	authorized   bool
	version404   bool
	userinfoFail bool
}

func newFakeArgoCD(t *testing.T) *fakeArgoCD {
	t.Helper()
	f := &fakeArgoCD{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/version", func(w http.ResponseWriter, r *http.Request) {
		if f.version404 {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"2.11.3"}`))
	})
	mux.HandleFunc("/api/v1/session/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if f.userinfoFail {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"username":"admin"}`))
	})
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		f.authorized = r.Header.Get("Authorization") == "Bearer test-token"
		body, _ := io.ReadAll(r.Body)
		f.created = map[string]any{}
		_ = json.Unmarshal(body, &f.created)
		if f.created["metadata"].(map[string]any)["name"] == "exists-app-dev" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/api/v1/applications/user-service-dev", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"metadata": {"name": "user-service-dev", "resourceVersion": "42"},
				"spec": {"source": {"repoURL": "old"}},
				"status": {"health": {"status": "Progressing"}, "sync": {"status": "OutOfSync"}, "history": []}
			}`))
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			f.updated = map[string]any{}
			_ = json.Unmarshal(body, &f.updated)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/api/v1/applications/exists-app-dev", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"metadata": {"name": "exists-app-dev", "resourceVersion": "42"},
				"spec": {"source": {"repoURL": "old"}},
				"status": {"health": {"status": "Progressing"}, "sync": {"status": "OutOfSync"}}
			}`))
			return
		}
		if r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			f.updated = map[string]any{}
			_ = json.Unmarshal(body, &f.updated)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		}
	})
	mux.HandleFunc("/api/v1/applications/missing-app", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/api/v1/applications/user-service-dev/sync", func(w http.ResponseWriter, r *http.Request) {
		f.synced = append(f.synced, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status": "Synced"}`))
	})
	mux.HandleFunc("/api/v1/applications/user-service-dev/resource-tree", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"nodes": [
			{"resourceRef": {"group": "apps", "kind": "Deployment", "namespace": "user-service", "name": "user-service"}, "health": {"status": "Healthy"}},
			{"resourceRef": {"group": "", "kind": "Pod", "namespace": "user-service", "name": "user-service-abc"}, "health": {"status": "Progressing"}}
		]}`))
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func testSpec() ApplicationSpec {
	return ApplicationSpec{
		Name:                 "user-service-dev",
		Project:              "dev",
		RepoURL:              "https://git.example.com/gitops/user-service.git",
		TargetRevision:       "main",
		Path:                 "k8s/dev",
		DestinationNamespace: "user-service",
		DestinationServer:    "https://k8s-dev.example.com:6443",
		ImageTag:             "v1.2.3",
	}
}

func TestRenderApplicationManifest(t *testing.T) {
	spec := testSpec()
	spec.Kustomize = true
	manifest, err := RenderApplicationManifest(spec)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	s := string(manifest)
	for _, want := range []string{
		`project: "dev"`,
		"name: \"user-service-dev\"",
		"repoURL: \"https://git.example.com/gitops/user-service.git\"",
		"targetRevision: \"main\"",
		"path: \"k8s/dev\"",
		"server: \"https://k8s-dev.example.com:6443\"",
		"namespace: \"user-service\"",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("渲染结果缺少 %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, "helm:") {
		t.Fatalf("纯 Kustomize 模板不应包含 helm 块:\n%s", s)
	}
}

func TestCreateApplication(t *testing.T) {
	f := newFakeArgoCD(t)
	client := NewClient(f.server.URL, "test-token")
	if err := client.CreateApplication(context.Background(), testSpec()); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !f.authorized {
		t.Fatal("应携带 Bearer Token")
	}
	spec := f.created["spec"].(map[string]any)
	source := spec["source"].(map[string]any)
	if source["repoURL"] != "https://git.example.com/gitops/user-service.git" {
		t.Fatalf("repoURL 不匹配: %v", source["repoURL"])
	}
	if _, hasHelm := source["helm"]; hasHelm {
		t.Fatalf("不应再渲染 legacy helm 块: %v", source)
	}
	if got := SpecInfoValue(f.created, "image.tag"); got != "v1.2.3" {
		t.Fatalf("spec.info image.tag 不匹配: %q", got)
	}
}

func TestCreateApplicationConflict(t *testing.T) {
	f := newFakeArgoCD(t)
	client := NewClient(f.server.URL, "test-token")
	spec := testSpec()
	spec.Name = "exists-app-dev"
	if err := client.CreateApplication(context.Background(), spec); err != ErrApplicationExists {
		t.Fatalf("期望 ErrApplicationExists，实际 %v", err)
	}
}

func TestEnsureApplicationUpdatesExisting(t *testing.T) {
	f := newFakeArgoCD(t)
	client := NewClient(f.server.URL, "test-token")
	spec := testSpec()
	spec.Name = "exists-app-dev"
	if err := client.EnsureApplication(context.Background(), spec); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if f.updated == nil {
		t.Fatal("已存在时应调用更新")
	}
	updatedSpec := f.updated["spec"].(map[string]any)
	source := updatedSpec["source"].(map[string]any)
	if source["repoURL"] != "https://git.example.com/gitops/user-service.git" {
		t.Fatalf("更新后的 spec 不正确: %v", source)
	}
	metadata := f.updated["metadata"].(map[string]any)
	if metadata["resourceVersion"] != "42" {
		t.Fatal("更新时应保留 resourceVersion")
	}
}

func TestEnsureApplicationCheckedPatch(t *testing.T) {
	for _, tt := range []struct {
		name    string
		patches int
		gets    int
		wantErr string
	}{
		{name: "narrow patch", patches: 1, gets: 2},
		{name: "version conflict", patches: 2, gets: 3},
		{name: "replacement UID", patches: 1, gets: 2, wantErr: "UID 已变更"},
		{name: "accepted but response lost", patches: 1, gets: 2},
		{name: "no proof after timeout", patches: 1, gets: 2, wantErr: "写入结果未确认"},
		{name: "200 without target", patches: 1, gets: 2, wantErr: "target image missing"},
		{name: "rejected", patches: 1, gets: 1, wantErr: "HTTP 400"},
		{name: "already applied", gets: 1},
		{name: "missing version", gets: 1, wantErr: "resourceVersion"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			spec := testSpec()
			old := spec
			old.ImageTag, old.Replicas = "current", 5
			if tt.name == "already applied" {
				old.ImageTag = spec.ImageTag
			}
			live, err := RenderApplicationMap(old)
			if err != nil {
				t.Fatal(err)
			}
			SetSpecInfoValue(live, "replicas", "5")
			meta := live["metadata"].(map[string]any)
			meta["uid"], meta["resourceVersion"] = "original", "42"
			if tt.name == "missing version" {
				delete(meta, "resourceVersion")
			}
			live["status"] = map[string]any{"health": map[string]any{"status": "Progressing"}}
			var mu sync.Mutex
			var gets, patches int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.URL.Path != appPath(spec.Name) || r.URL.Query().Get("project") != spec.Project {
					t.Errorf("unexpected target: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch r.Method {
				case http.MethodGet:
					gets++
					_ = json.NewEncoder(w).Encode(live)
				case http.MethodPatch:
					patches++
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["patchType"] != "json" || body["project"] != spec.Project || body["appNamespace"] != "argocd" {
						t.Errorf("invalid PATCH envelope: %v, %v", body, err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					var ops []map[string]any
					if err := json.Unmarshal([]byte(body["patch"]), &ops); err != nil || len(ops) != 4 {
						t.Errorf("invalid patch: %v, %v", ops, err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					ver := live["metadata"].(map[string]any)["resourceVersion"]
					for i, want := range []map[string]any{
						{"op": "test", "path": "/metadata/uid", "value": "original"},
						{"op": "test", "path": "/metadata/resourceVersion", "value": ver},
						{"op": "test", "path": "/spec/project", "value": spec.Project},
						{"op": "replace", "path": "/spec/info/0/value", "value": spec.ImageTag},
					} {
						if !maps.Equal(ops[i], want) {
							t.Errorf("operation %d = %v, want %v", i, ops[i], want)
						}
					}
					switch tt.name {
					case "rejected":
						http.Error(w, "patch rejected", http.StatusBadRequest)
						return
					case "200 without target":
						return
					case "no proof after timeout":
						w.WriteHeader(http.StatusGatewayTimeout)
						return
					}
					stale := patches == 1 && (tt.name == "version conflict" || tt.name == "replacement UID")
					if stale {
						meta := live["metadata"].(map[string]any)
						meta["resourceVersion"] = "43"
						if tt.name == "replacement UID" {
							meta["uid"] = "replacement"
						}
						SetSpecInfoValue(live, "replicas", "7")
					}
					patch, err := jsonpatch.DecodePatch([]byte(body["patch"]))
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					data, _ := json.Marshal(live)
					result, err := patch.Apply(data)
					if stale {
						if err == nil {
							t.Error("version/UID check must reject the stale write")
						}
						w.WriteHeader(http.StatusConflict)
						return
					}
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if err := json.Unmarshal(result, &live); err != nil {
						t.Error(err)
					}
					if tt.name == "accepted but response lost" {
						w.WriteHeader(http.StatusGatewayTimeout)
					}
				default:
					t.Errorf("unexpected method: %s", r.Method)
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			defer server.Close()
			err = NewClient(server.URL, "test-token").EnsureApplicationChecked(t.Context(), spec, false, func(live, _ map[string]any) (bool, error) {
				return SetSpecInfoValue(live, "image.tag", spec.ImageTag), nil
			}, func(live map[string]any) error {
				if SpecInfoValue(live, "image.tag") != spec.ImageTag {
					return errors.New("target image missing")
				}
				return nil
			})
			if (tt.wantErr == "" && err != nil) || (tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr))) {
				t.Fatalf("got %v, want %q", err, tt.wantErr)
			}
			mu.Lock()
			defer mu.Unlock()
			if gets != tt.gets || patches != tt.patches {
				t.Errorf("got %d GET/%d PATCH, want %d/%d", gets, patches, tt.gets, tt.patches)
			}
			wantReplicas := "5"
			if tt.name == "version conflict" || tt.name == "replacement UID" {
				wantReplicas = "7"
			}
			if SpecInfoValue(live, "replicas") != wantReplicas || live["status"].(map[string]any)["health"].(map[string]any)["status"] != "Progressing" {
				t.Error("patch reset replicas or status")
			}
		})
	}
}

func TestEnsureApplicationCheckedDoesNotOverwriteOtherProject(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			spec := testSpec()
			var mu sync.Mutex
			var creates int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method {
				case http.MethodGet:
					if r.URL.Query().Get("project") != spec.Project {
						t.Error("GET without project")
					}
					w.WriteHeader(status)
				case http.MethodPost:
					creates++
					if r.URL.Path != "/api/v1/applications" || r.URL.Query().Has("upsert") {
						t.Errorf("unsafe create: %s", r.URL)
					}
					w.WriteHeader(http.StatusConflict)
				default:
					t.Errorf("unexpected write: %s", r.Method)
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			defer server.Close()
			err := NewClient(server.URL, "test-token").EnsureApplicationChecked(t.Context(), spec, true, func(_, _ map[string]any) (bool, error) {
				t.Error("must not update an app outside the project")
				return false, nil
			}, func(map[string]any) error {
				t.Error("must not accept a rejected write")
				return nil
			})
			mu.Lock()
			defer mu.Unlock()
			if status == http.StatusForbidden && (!errors.Is(err, ErrPermissionDenied) || creates != 0) ||
				status == http.StatusNotFound && (!errors.Is(err, ErrApplicationExists) || creates != 1) {
				t.Fatalf("got %d creates, err %v", creates, err)
			}
		})
	}
}

func TestGetApplicationStatus(t *testing.T) {
	f := newFakeArgoCD(t)
	client := NewClient(f.server.URL, "test-token")
	status, err := client.GetApplicationStatus(context.Background(), "user-service-dev")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.Health != "Progressing" || status.Sync != "OutOfSync" {
		t.Fatalf("状态不匹配: %+v", status)
	}
	if _, err := client.GetApplicationStatus(context.Background(), "missing-app"); !errors.Is(err, ErrApplicationNotFound) {
		t.Fatalf("期望 ErrApplicationNotFound，实际 %v", err)
	}
}

func TestGetVersionNotFoundIsNotApplicationNotFound(t *testing.T) {
	f := newFakeArgoCD(t)
	f.version404 = true
	f.userinfoFail = true
	client := NewClient(f.server.URL, "test-token")
	_, err := client.GetVersion(context.Background())
	if err == nil {
		t.Fatal("期望返回错误")
	}
	if errors.Is(err, ErrApplicationNotFound) {
		t.Fatalf("version 404 不应误报为 application not found: %v", err)
	}
	if !strings.Contains(err.Error(), "/api/v1/session/userinfo") {
		t.Fatalf("错误信息应包含回退请求路径: %v", err)
	}
}

func TestGetVersionFallbackToUserinfoWhenBlocked(t *testing.T) {
	f := newFakeArgoCD(t)
	f.version404 = true
	client := NewClient(f.server.URL, "test-token")
	version, err := client.GetVersion(context.Background())
	if err != nil {
		t.Fatalf("网关拦截 version 时应回退 userinfo: %v", err)
	}
	if !strings.Contains(version.Version, "unknown") {
		t.Fatalf("回退后的版本信息不正确: %s", version.Version)
	}
}

func TestSyncApplication(t *testing.T) {
	f := newFakeArgoCD(t)
	client := NewClient(f.server.URL, "test-token")
	if err := client.SyncApplication(context.Background(), "user-service-dev"); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if len(f.synced) != 1 || f.synced[0] != "Bearer test-token" {
		t.Fatal("sync 未携带认证")
	}
}

func TestEnsureReplicasIgnoredByWorkloadKind(t *testing.T) {
	dep := EnsureReplicasIgnored(nil, "Deployment")
	if len(dep) != 1 || dep[0]["kind"] != "Deployment" {
		t.Fatalf("Deployment HPA ignore mismatch: %+v", dep)
	}
	sts := EnsureReplicasIgnored(nil, "StatefulSet")
	if len(sts) != 1 || sts[0]["kind"] != "StatefulSet" {
		t.Fatalf("StatefulSet HPA ignore mismatch: %+v", sts)
	}
	cj := EnsureReplicasIgnored(nil, "CronJob")
	if len(cj) != 0 {
		t.Fatalf("CronJob should not inject /spec/replicas ignoreDifferences: %+v", cj)
	}
}

func TestDeleteApplicationWithCascadeClearsSyncPolicyAndFinalizersWithRetry(t *testing.T) {
	t.Run("retries 409 and clears both syncPolicy and finalizers before non-cascade delete", func(t *testing.T) {
		var mu sync.Mutex
		var puts, deletes int
		live := map[string]any{
			"metadata": map[string]any{
				"name":            "demo-prod",
				"resourceVersion": "1",
				"finalizers":      []any{"resources-finalizer.argocd.argoproj.io"},
			},
			"spec": map[string]any{
				"project":    "prod",
				"syncPolicy": map[string]any{"automated": map[string]any{"prune": true}},
			},
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(live)
			case http.MethodPut:
				puts++
				if puts == 1 {
					w.WriteHeader(http.StatusConflict)
					return
				}
				var updated map[string]any
				_ = json.NewDecoder(r.Body).Decode(&updated)
				live = updated
				_ = json.NewEncoder(w).Encode(live)
			case http.MethodDelete:
				deletes++
				meta, _ := live["metadata"].(map[string]any)
				spec, _ := live["spec"].(map[string]any)
				if _, hasFin := meta["finalizers"]; hasFin {
					t.Errorf("finalizers must be cleared before DELETE")
				}
				if _, hasSP := spec["syncPolicy"]; hasSP {
					t.Errorf("syncPolicy must be cleared before DELETE")
				}
				if r.URL.Query().Get("cascade") != "false" {
					t.Errorf("expected cascade=false, got %s", r.URL.RawQuery)
				}
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		defer srv.Close()

		if err := NewClient(srv.URL, "tok").DeleteApplicationWithCascade(context.Background(), "demo-prod", "prod", false); err != nil {
			t.Fatalf("DeleteApplicationWithCascade failed: %v", err)
		}
		if puts != 2 || deletes != 1 {
			t.Fatalf("expected 2 PUTs (with 409 retry) and 1 DELETE, got puts=%d deletes=%d", puts, deletes)
		}
	})

	t.Run("propagates non-404 error from finalizer removal without calling DELETE", func(t *testing.T) {
		var deletes int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				_, _ = w.Write([]byte(`{"metadata":{"name":"demo-prod","finalizers":["resources-finalizer.argocd.argoproj.io"]},"spec":{"project":"prod"}}`))
			case http.MethodPut:
				w.WriteHeader(http.StatusForbidden)
			case http.MethodDelete:
				deletes++
			}
		}))
		defer srv.Close()

		err := NewClient(srv.URL, "tok").DeleteApplicationWithCascade(context.Background(), "demo-prod", "prod", false)
		if !errors.Is(err, ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied, got %v", err)
		}
		if deletes != 0 {
			t.Fatalf("DELETE must NOT run when finalizer clearing fails, got deletes=%d", deletes)
		}
	})
}

func TestGetVersionAndResourceTree(t *testing.T) {
	f := newFakeArgoCD(t)
	client := NewClient(f.server.URL, "test-token")
	version, err := client.GetVersion(context.Background())
	if err != nil || version.Version != "2.11.3" {
		t.Fatalf("version: %v %v", version, err)
	}
	nodes, err := client.GetResourceTree(context.Background(), "user-service-dev")
	if err != nil {
		t.Fatalf("resource tree: %v", err)
	}
	if len(nodes) != 2 || nodes[0].Kind != "Deployment" || nodes[0].Health != "Healthy" {
		t.Fatalf("资源树解析不正确: %+v", nodes)
	}
}

func TestHasApplicationProjectScoped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		exists  bool
		wantErr bool
	}{
		{"missing", http.StatusNotFound, false, false},
		{"existing", http.StatusOK, true, false},
		{"forbidden", http.StatusForbidden, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/applications/office-bpm-dev" || r.URL.Query().Get("project") != "dev" {
					t.Errorf("unexpected application lookup: %s", r.URL)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{}`))
			}))
			defer server.Close()
			exists, err := NewClient(server.URL, "test-token").HasApplication(context.Background(), "office-bpm-dev", "dev")
			if exists != tc.exists || (err != nil) != tc.wantErr {
				t.Fatalf("HasApplication() = %v, %v; want exists=%v error=%v", exists, err, tc.exists, tc.wantErr)
			}
		})
	}
}

func TestApplicationNamePathEscaped(t *testing.T) {
	tests := []struct {
		name     string
		appName  string
		wantPath string
	}{
		// `?` 等字符不会被 Go transport 自动转义,未编码时路径被截断语义改变
		{name: "query-ish", appName: "app?dev", wantPath: "/api/v1/applications/app%3Fdev"},
		{name: "space", appName: "app dev", wantPath: "/api/v1/applications/app%20dev"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.EscapedPath()
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{}`))
			}))
			defer srv.Close()

			c := NewClient(srv.URL, "token")
			if _, err := c.GetApplication(context.Background(), tc.appName); err != nil {
				t.Fatalf("请求失败: %v", err)
			}
			if gotPath != tc.wantPath {
				t.Fatalf("应用名应 URL 编码,实际路径: %q,期望: %q", gotPath, tc.wantPath)
			}
		})
	}
}

func TestRenderApplicationMapPureGitOps(t *testing.T) {
	base := testSpec()
	base.Kustomize = true
	base.PureGitOps = true
	base.HPAManaged = true
	base.WorkloadKind = "StatefulSet"

	rendered, err := RenderApplicationMap(base)
	if err != nil {
		t.Fatalf("render pure gitops: %v", err)
	}
	source := rendered["spec"].(map[string]any)["source"].(map[string]any)
	if _, exists := source["helm"]; exists {
		t.Fatalf("纯 GitOps Kustomize 不应渲染 helm 块: %+v", source)
	}
	if SpecInfoValue(rendered, "image.tag") != "" {
		t.Fatalf("纯 GitOps 不应渲染 spec.info image.tag")
	}
	ig, _ := rendered["spec"].(map[string]any)["ignoreDifferences"].([]map[string]any)
	if len(ig) != 1 || ig[0]["kind"] != "StatefulSet" {
		t.Fatalf("HPAManaged StatefulSet 应注入 StatefulSet /spec/replicas 免管: %+v", ig)
	}
}

func TestRefreshApplicationInProject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/applications/demo-prod" ||
			r.URL.Query().Get("project") != "prod" || r.URL.Query().Get("refresh") != "hard" {
			t.Errorf("unexpected refresh request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	if err := NewClient(srv.URL, "test").RefreshApplicationInProject(context.Background(), "demo-prod", "prod"); err != nil {
		t.Fatalf("RefreshApplicationInProject: %v", err)
	}
}
