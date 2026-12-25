package k8s

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

type storedSecretRecord struct {
	raw          []byte
	fieldManager string
}

// secretCluster 假 K8s API Server：
// 严格模拟目标集群最小 RBAC（对 secrets 的 GET/LIST 一律返回 403 Forbidden，仅放行 SSA PATCH 与 Namespace CREATE），
// 并按真实 K8s Server-Side Apply 语义模拟 fieldManager 归属冲突（force=false 跨 manager 返回 409 Conflict）。
func secretCluster(t *testing.T) (string, *sync.Map, *sync.Map) {
	t.Helper()
	var mu sync.Mutex
	namespaces := &sync.Map{}
	secrets := &sync.Map{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/namespaces", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		name := body["metadata"].(map[string]any)["name"].(string)
		if _, loaded := namespaces.LoadOrStore(name, true); loaded {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "v1", "kind": "Status", "status": "Failure",
				"reason": "AlreadyExists", "code": 409,
			})
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]any{"name": name},
		})
	})

	mux.HandleFunc("/api/v1/namespaces/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		w.Header().Set("Content-Type", "application/json")

		switch {
		// 对 secrets 严格 0 读权限：任何 GET secrets 立即返回 403 Forbidden，抓出隐藏读调用
		case (len(parts) == 5 || len(parts) == 6) && parts[4] == "secrets" && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "v1", "kind": "Status", "status": "Failure",
				"reason": "Forbidden", "message": "secrets is forbidden: 0 read permission", "code": 403,
			})
			return

		// Server-Side Apply: PATCH /api/v1/namespaces/{ns}/secrets/{name}?fieldManager=...&force=...
		case len(parts) == 6 && parts[4] == "secrets" && r.Method == http.MethodPatch:
			ns, name := parts[3], parts[5]
			if !strings.Contains(r.Header.Get("Content-Type"), "application/apply-patch+yaml") {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
			if _, ok := namespaces.Load(ns); !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"apiVersion": "v1", "kind": "Status", "status": "Failure",
					"reason": "NotFound", "message": fmt.Sprintf("namespaces %q not found", ns), "code": 404,
				})
				return
			}

			fm := r.URL.Query().Get("fieldManager")
			force := r.URL.Query().Get("force") == "true"
			if existingAny, ok := secrets.Load(ns + "/" + name); ok {
				existing := existingAny.(storedSecretRecord)
				if existing.fieldManager != "" && existing.fieldManager != fm && !force {
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"apiVersion": "v1", "kind": "Status", "status": "Failure",
						"reason":  "Conflict",
						"message": fmt.Sprintf("Apply failed with 1 conflict: conflict with %q", existing.fieldManager),
						"code":    409,
					})
					return
				}
			}

			body := map[string]any{}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			meta, _ := body["metadata"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
				body["metadata"] = meta
			}
			meta["name"] = name
			meta["namespace"] = ns
			meta["resourceVersion"] = "2"
			raw, _ := json.Marshal(body)
			secrets.Store(ns+"/"+name, storedSecretRecord{raw: raw, fieldManager: fm})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
			return

		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	kubeconfig := fmt.Sprintf(
		"apiVersion: v1\nkind: Config\nclusters:\n- name: test\n  cluster:\n    server: %s\ncontexts:\n- name: test\n  context:\n    cluster: test\n    user: test\ncurrent-context: test\nusers:\n- name: test\n  user: {}\n",
		server.URL,
	)
	return kubeconfig, namespaces, secrets
}

func loadSecretMap(t *testing.T, secrets *sync.Map, key string) (map[string]any, string) {
	t.Helper()
	recAny, ok := secrets.Load(key)
	if !ok {
		t.Fatalf("secret %s 未找到", key)
	}
	rec := recAny.(storedSecretRecord)
	var obj map[string]any
	if err := json.Unmarshal(rec.raw, &obj); err != nil {
		t.Fatalf("unmarshal secret: %v", err)
	}
	return obj, rec.fieldManager
}

func secretOwner(obj map[string]any) string {
	meta, _ := obj["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	owner, _ := annotations[PullSecretOwnerAnnotation].(string)
	return owner
}

func storeLegacySecret(t *testing.T, secrets *sync.Map, namespaces *sync.Map, ns, name, fieldManager string, annotations map[string]any, dataKey, rawValue string) {
	t.Helper()
	namespaces.Store(ns, true)
	meta := map[string]any{"name": name, "namespace": ns, "resourceVersion": "1"}
	if annotations != nil {
		meta["annotations"] = annotations
	}
	raw, _ := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "metadata": meta,
		"data": map[string]any{dataKey: base64.StdEncoding.EncodeToString([]byte(rawValue))},
	})
	secrets.Store(ns+"/"+name, storedSecretRecord{raw: raw, fieldManager: fieldManager})
}

func TestEnsureDockerConfigSecretZeroReadSSACreatesAndUpdates(t *testing.T) {
	kubeconfig, namespaces, secrets := secretCluster(t)
	namespaces.Store("demo", true)
	ctx := context.Background()
	cfg := []byte(`{"auths":{"harbor.example.com":{"username":"u","password":"p","auth":"dXA="}}}`)

	if err := EnsureDockerConfigSecret(ctx, []byte(kubeconfig), "demo", "unideploy-regcred-order", cfg, "app-1"); err != nil {
		t.Fatalf("SSA create failed: %v", err)
	}
	obj, fm := loadSecretMap(t, secrets, "demo/unideploy-regcred-order")
	if fm != "unideploy-app-app-1" {
		t.Fatalf("FieldManager = %q, want unideploy-app-app-1", fm)
	}
	if obj["type"] != "kubernetes.io/dockerconfigjson" {
		t.Fatalf("secret type 不符: %v", obj["type"])
	}
	if owner := secretOwner(obj); owner != "app-1" {
		t.Fatalf("新建 secret 应标注归属应用: %q", owner)
	}
	decoded, derr := base64.StdEncoding.DecodeString(obj["data"].(map[string]any)[".dockerconfigjson"].(string))
	if derr != nil || string(decoded) != string(cfg) {
		t.Fatalf("dockerconfigjson 内容不符: %q err=%v", decoded, derr)
	}

	updated := []byte(`{"auths":{"harbor.example.com":{"username":"u2","password":"p2","auth":"dTpw"}}}`)
	if err := EnsureDockerConfigSecret(ctx, []byte(kubeconfig), "demo", "unideploy-regcred-order", updated, "app-1"); err != nil {
		t.Fatalf("SSA update failed: %v", err)
	}
	obj, _ = loadSecretMap(t, secrets, "demo/unideploy-regcred-order")
	decoded, _ = base64.StdEncoding.DecodeString(obj["data"].(map[string]any)[".dockerconfigjson"].(string))
	if string(decoded) != string(updated) {
		t.Fatalf("已存在 secret 应被 SSA 更新: %s", decoded)
	}
}

func TestEnsurePullSecretClaimsLegacyUpdateManagedFieldsForRegcredPrefix(t *testing.T) {
	kubeconfig, namespaces, secrets := secretCluster(t)
	// 模拟 v1.4 旧版 Update 留下的 Go-http-client managedFields
	storeLegacySecret(t, secrets, namespaces, "demo", "unideploy-regcred-order", "Go-http-client", nil, ".dockerconfigjson", `{"auths":{"old":{}}}`)

	cfg := []byte(`{"auths":{"new":{}}}`)
	if err := EnsureDockerConfigSecret(context.Background(), []byte(kubeconfig), "demo", "unideploy-regcred-order", cfg, "app-new-uuid"); err != nil {
		t.Fatalf("unideploy-regcred-* 专属前缀应以 Force=true 平滑认领历史 Update managedFields: %v", err)
	}
	obj, fm := loadSecretMap(t, secrets, "demo/unideploy-regcred-order")
	if fm != "unideploy-app-app-new-uuid" || secretOwner(obj) != "app-new-uuid" {
		t.Fatalf("认领后归属应更新为新应用: fm=%q owner=%q", fm, secretOwner(obj))
	}
}

func TestApplyBusinessSecretBlocksCrossAppCollisionWithoutForce(t *testing.T) {
	kubeconfig, namespaces, secrets := secretCluster(t)
	namespaces.Store("demo", true)
	ctx := context.Background()

	// 应用 app-1 先创建业务 Secret（非 unideploy-regcred- 前缀，强制 Force=false）
	err := ApplySecretWithOptions(ctx, []byte(kubeconfig), "demo", "shared-db-secret", corev1.SecretTypeOpaque,
		map[string][]byte{"DB_PASS": []byte("secret-of-app-1")}, "app-1", SecretApplyOptions{AllowCreateNamespace: false})
	if err != nil {
		t.Fatalf("app-1 create business secret failed: %v", err)
	}

	// 同应用 app-1 自身更新（fieldManager 一致，Force=false 正常通过）
	err = ApplySecretWithOptions(ctx, []byte(kubeconfig), "demo", "shared-db-secret", corev1.SecretTypeOpaque,
		map[string][]byte{"DB_PASS": []byte("secret-of-app-1-v2")}, "app-1", SecretApplyOptions{AllowCreateNamespace: false})
	if err != nil {
		t.Fatalf("app-1 update own business secret failed: %v", err)
	}

	// 另一应用 app-2 尝试写同名业务 Secret：因 Force=false 触发原生 409 Conflict 并转为 ErrPullSecretOwnedByOther
	err = ApplySecretWithOptions(ctx, []byte(kubeconfig), "demo", "shared-db-secret", corev1.SecretTypeOpaque,
		map[string][]byte{"DB_PASS": []byte("hijacked-by-app-2")}, "app-2", SecretApplyOptions{AllowCreateNamespace: false})
	if !errors.Is(err, ErrPullSecretOwnedByOther) {
		t.Fatalf("跨应用覆盖非专属前缀 Secret 必须返回 ErrPullSecretOwnedByOther，实际: %v", err)
	}

	obj, fm := loadSecretMap(t, secrets, "demo/shared-db-secret")
	decoded, _ := base64.StdEncoding.DecodeString(obj["data"].(map[string]any)["DB_PASS"].(string))
	if fm != "unideploy-app-app-1" || string(decoded) != "secret-of-app-1-v2" {
		t.Fatalf("冲突拦截后原 Secret 不得被篡改: fm=%q val=%q", fm, decoded)
	}
}

func TestEnsurePullSecretWithOptionsNamespaceTiming(t *testing.T) {
	kubeconfig, namespaces, secrets := secretCluster(t)
	ctx := context.Background()
	cfg := []byte(`{"auths":{}}`)

	// 1) AllowCreateNamespace=false 时目标 NS 不存在：原样返回 NotFound，不越权建 NS
	err := EnsurePullSecretWithOptions(ctx, []byte(kubeconfig), "forbid-ns", "unideploy-regcred-app", cfg, "app-1", SecretApplyOptions{
		AllowCreateNamespace: false,
	})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("AllowCreateNamespace=false 缺失 NS 应返回 NotFound，实际: %v", err)
	}
	if _, ok := namespaces.Load("forbid-ns"); ok {
		t.Fatal("AllowCreateNamespace=false 不应创建 Namespace")
	}

	// 2) AllowCreateNamespace=true 时目标 NS 尚未由 ArgoCD 创建：自动幂等建 NS 后完成 SSA Patch
	err = EnsurePullSecretWithOptions(ctx, []byte(kubeconfig), "fresh-ns", "unideploy-regcred-app", cfg, "app-1", SecretApplyOptions{
		AllowCreateNamespace: true,
	})
	if err != nil {
		t.Fatalf("AllowCreateNamespace=true 应自动建 NS 并写入 Secret: %v", err)
	}
	if _, ok := namespaces.Load("fresh-ns"); !ok {
		t.Fatal("缺失命名空间应被自动创建")
	}
	if _, ok := secrets.Load("fresh-ns/unideploy-regcred-app"); !ok {
		t.Fatal("自动建命名空间后应成功 SSA 写入 Secret")
	}
}
