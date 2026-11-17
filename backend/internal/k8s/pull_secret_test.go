package k8s

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// secretCluster 假 API server：内存 namespace/secret 存储，返回指向自身的 kubeconfig
func secretCluster(t *testing.T) (string, *sync.Map, *sync.Map) {
	t.Helper()
	var mu sync.Mutex
	namespaces := &sync.Map{}
	secrets := &sync.Map{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/namespaces/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case len(parts) == 4 && r.Method == http.MethodGet: // /api/v1/namespaces/{name}
			name := parts[3]
			if _, ok := namespaces.Load(name); !ok {
				w.WriteHeader(404)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "code": 404, "reason": "NotFound"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": name}})
		case len(parts) == 6 && r.Method == http.MethodGet: // .../secrets/{name}
			ns, name := parts[3], parts[5]
			if _, ok := namespaces.Load(ns); !ok {
				w.WriteHeader(404)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "code": 404, "reason": "NotFound"})
				return
			}
			raw, ok := secrets.Load(ns + "/" + name)
			if !ok {
				w.WriteHeader(404)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "code": 404, "reason": "NotFound"})
				return
			}
			var obj map[string]any
			_ = json.Unmarshal(raw.([]byte), &obj)
			_ = json.NewEncoder(w).Encode(obj)
		case len(parts) == 6 && r.Method == http.MethodPut:
			ns, name := parts[3], parts[5]
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			meta := body["metadata"].(map[string]any)
			meta["resourceVersion"] = "2"
			raw, _ := json.Marshal(body)
			secrets.Store(ns+"/"+name, raw)
			_, _ = w.Write(raw)
		case len(parts) == 5 && r.Method == http.MethodPost: // /api/v1/namespaces/{ns}/secrets
			ns := parts[3]
			if _, ok := namespaces.Load(ns); !ok {
				w.WriteHeader(404)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "code": 404, "reason": "NotFound"})
				return
			}
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			meta := body["metadata"].(map[string]any)
			meta["resourceVersion"] = "1"
			raw, _ := json.Marshal(body)
			secrets.Store(ns+"/"+meta["name"].(string), raw)
			w.WriteHeader(201)
			_, _ = w.Write(raw)
		case len(parts) == 3 && r.Method == http.MethodPost: // /api/v1/namespaces
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			name := body["metadata"].(map[string]any)["name"].(string)
			if _, loaded := namespaces.LoadOrStore(name, true); loaded {
				w.WriteHeader(409)
				return
			}
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(405)
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: test\n  cluster:\n    server: %s\ncontexts:\n- name: test\n  context:\n    cluster: test\n    user: test\ncurrent-context: test\nusers:\n- name: test\n  user: {}\n", server.URL)
	return kubeconfig, namespaces, secrets
}

func TestEnsureDockerConfigSecretCreatesAndUpdates(t *testing.T) {
	kubeconfig, _, secrets := secretCluster(t)
	ctx := context.Background()
	cfg := []byte(`{"auths":{"harbor.example.com":{"username":"u","password":"p","auth":"dXA="}}}`)

	if err := EnsureDockerConfigSecret(ctx, []byte(kubeconfig), "demo", "unideploy-regcred-app", cfg); err != nil {
		t.Fatalf("create: %v", err)
	}
	raw, _ := secrets.Load("demo/unideploy-regcred-app")
	var obj map[string]any
	_ = json.Unmarshal(raw.([]byte), &obj)
	if obj["type"] != "kubernetes.io/dockerconfigjson" {
		t.Fatalf("secret type 不符: %v", obj["type"])
	}
	decoded, derr := base64.StdEncoding.DecodeString(obj["data"].(map[string]any)[".dockerconfigjson"].(string))
	if derr != nil {
		t.Fatalf("data 应为 base64: %v", derr)
	}
	if string(decoded) != string(cfg) {
		t.Fatalf("dockerconfigjson 内容不符: %s", decoded)
	}

	updated := []byte(`{"auths":{"harbor.example.com":{"username":"u2","password":"p2","auth":"dTpw"}}}`)
	if err := EnsureDockerConfigSecret(ctx, []byte(kubeconfig), "demo", "unideploy-regcred-app", updated); err != nil {
		t.Fatalf("update: %v", err)
	}
	raw, _ = secrets.Load("demo/unideploy-regcred-app")
	_ = json.Unmarshal(raw.([]byte), &obj)
	decoded, derr = base64.StdEncoding.DecodeString(obj["data"].(map[string]any)[".dockerconfigjson"].(string))
	if derr != nil {
		t.Fatalf("data 应为 base64: %v", derr)
	}
	if string(decoded) != string(updated) {
		t.Fatalf("已存在的 secret 应被更新: %s", decoded)
	}
}

func TestEnsureDockerConfigSecretCreatesNamespace(t *testing.T) {
	kubeconfig, namespaces, secrets := secretCluster(t)
	cfg := []byte(`{"auths":{}}`)
	if err := EnsureDockerConfigSecret(context.Background(), []byte(kubeconfig), "fresh-ns", "unideploy-regcred-app", cfg); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if _, ok := namespaces.Load("fresh-ns"); !ok {
		t.Fatal("命名空间缺失时应兜底创建")
	}
	if _, ok := secrets.Load("fresh-ns/unideploy-regcred-app"); !ok {
		t.Fatal("兜底建命名空间后应写入 secret")
	}
}
