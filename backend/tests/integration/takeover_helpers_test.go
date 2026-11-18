package integration

// 存量接管集成测试公共设施：
// - 假 K8s API（httptest TLS + 真实 client-go clientset，非纯 mock 对象）
// - 假 GitLab（内存文件系统 + 原子 commits API，支持 401 故障注入）
// - 假 ArgoCD（内存 Application 状态机，支持 ok/degraded 两种同步模式）
// - takeoverFixture 一键组装：测试服务器 + 三件套假服务 + 环境/模板仓配置

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
)

func tkInt32Ptr(i int32) *int32 { return &i }

func tkInt64Ptr(i int64) *int64 { return &i }

// tkDeployment 构造最小合法 Deployment（可再 mutate）
func tkDeployment(name, namespace, image string, mutate func(*appsv1.Deployment)) *appsv1.Deployment {
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   namespace,
			UID:         types.UID("uid-" + name),
			Labels:      map[string]string{},
			Annotations: map[string]string{},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: tkInt32Ptr(1),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "app", Image: image}},
				},
			},
		},
	}
	d.Status.AvailableReplicas = 1
	if mutate != nil {
		mutate(d)
	}
	return d
}

// tkJavaApp 构造与 java-springboot 通用模板渲染完全一致的 Deployment 形态
// （对齐 internal/takeover/template_render_test.go 已验证的一致性用例）
func tkJavaApp(name, namespace, image string) *appsv1.Deployment {
	return tkDeployment(name, namespace, image, func(d *appsv1.Deployment) {
		d.Labels = map[string]string{"app": name}
		d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}
		d.Spec.Template.Labels = map[string]string{
			"app":                    name,
			"app.kubernetes.io/name": name,
			"team":                   "office",
			"pod-template-hash":      "abc123",
		}
		podSpec := &d.Spec.Template.Spec
		podSpec.HostNetwork = true
		podSpec.DNSPolicy = corev1.DNSClusterFirstWithHostNet
		podSpec.PriorityClassName = "high-priority"
		podSpec.SecurityContext = &corev1.PodSecurityContext{RunAsUser: tkInt64Ptr(1000)}
		podSpec.HostAliases = []corev1.HostAlias{{IP: "10.0.0.1", Hostnames: []string{"db.internal"}}}
		podSpec.TerminationGracePeriodSeconds = tkInt64Ptr(31)
		podSpec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "harbor-cred"}}
		podSpec.Tolerations = []corev1.Toleration{{Key: "node-role", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
		podSpec.NodeSelector = map[string]string{"pool": "general"}
		podSpec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{
					{Key: "pool", Operator: corev1.NodeSelectorOpIn, Values: []string{"general"}},
				}}},
			},
		}}
		podSpec.Volumes = []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}},
		}}}
		podSpec.InitContainers = []corev1.Container{{
			Name:            "init-db",
			Image:           "busybox:1.36",
			ImagePullPolicy: corev1.PullIfNotPresent,
			Command:         []string{"sh", "-c", "until nc -z db 5432"},
		}}
		main := &podSpec.Containers[0]
		main.ImagePullPolicy = corev1.PullIfNotPresent
		main.Ports = []corev1.ContainerPort{{Name: "tcp-8080", ContainerPort: 8080, Protocol: corev1.ProtocolTCP}}
		main.Env = []corev1.EnvVar{{Name: "SPRING_PROFILES", Value: "prod"}}
		main.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromInt32(8080)}}}
		main.LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/live", Port: intstr.FromInt32(8080)}}}
		main.VolumeMounts = []corev1.VolumeMount{{Name: "config", MountPath: "/etc/app"}}
		main.Lifecycle = &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"sh", "-c", "sleep 5"}}}}
		d.Spec.Replicas = tkInt32Ptr(2)
		d.Status.AvailableReplicas = 2
	})
}

// ---------------------------------------------------------------------------
// 假 K8s API server
// ---------------------------------------------------------------------------

type fakeK8s struct {
	server      *httptest.Server
	mu          sync.Mutex
	deployments []appsv1.Deployment
}

func (f *fakeK8s) snapshot() []appsv1.Deployment {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]appsv1.Deployment, len(f.deployments))
	copy(out, f.deployments)
	return out
}

func startFakeK8sWithDeployments(t *testing.T, deps ...*appsv1.Deployment) *fakeK8s {
	t.Helper()
	f := &fakeK8s{}
	for _, d := range deps {
		f.deployments = append(f.deployments, *d)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"29","gitVersion":"v1.29.4"}`))
	})
	mux.HandleFunc("/apis/apps/v1/deployments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		list := appsv1.DeploymentList{
			Items: f.snapshotLocked(),
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
	})
	// 单个 Deployment 读取（client-go GET .../namespaces/{ns}/deployments/{name}）：
	// 接管应用部署的干跑校验（dryRunWorkloadDiff → k8s.GetDeployment）走此路径
	mux.HandleFunc("/apis/apps/v1/namespaces/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		// parts: apis/apps/v1/namespaces/{ns}/deployments/{name}
		if len(parts) != 7 || parts[3] != "namespaces" || parts[5] != "deployments" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		ns, name := parts[4], parts[6]
		f.mu.Lock()
		defer f.mu.Unlock()
		for i := range f.deployments {
			d := &f.deployments[i]
			if d.Namespace == ns && d.Name == name {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(d)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	})
	f.server = httptest.NewTLSServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeK8s) snapshotLocked() []appsv1.Deployment {
	out := make([]appsv1.Deployment, len(f.deployments))
	copy(out, f.deployments)
	return out
}

// ---------------------------------------------------------------------------
// 假 GitLab（内存文件系统）
// ---------------------------------------------------------------------------

type fakeGitLab struct {
	server   *httptest.Server
	mu       sync.Mutex
	files    map[string]string // 仓库内绝对路径 → 内容
	commits  []string          // 每次 commits API 的 commit_message
	failAuth bool              // 全部 API 返回 401（认证失败注入）
	shaSeq   int
}

func (f *fakeGitLab) seed(path, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = content
}

// Files 返回当前文件快照
func (f *fakeGitLab) Files() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]string, len(f.files))
	for k, v := range f.files {
		out[k] = v
	}
	return out
}

// CommitCount 返回 commits API 调用次数（断言"不留半成品"）
func (f *fakeGitLab) CommitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.commits)
}

// SetFailAuth 开/关 401 认证故障注入
func (f *fakeGitLab) SetFailAuth(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failAuth = on
}

// seedTemplatesFromDisk 把 templates-seed 下的通用模板灌入假 GitLab
func (f *fakeGitLab) seedTemplatesFromDisk(t *testing.T) {
	t.Helper()
	seedRoot := filepath.Join("..", "..", "..", "templates-seed")
	entries, err := os.ReadDir(seedRoot)
	if err != nil {
		t.Fatalf("读取模板目录失败: %v", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		tpl := e.Name()
		err := filepath.Walk(filepath.Join(seedRoot, tpl), func(p string, info os.FileInfo, werr error) error {
			if werr != nil || info.IsDir() {
				return werr
			}
			rel, relErr := filepath.Rel(seedRoot, p)
			if relErr != nil {
				return relErr
			}
			content, readErr := os.ReadFile(p)
			if readErr != nil {
				return readErr
			}
			// 仓库内路径固定挂在 templates/ 下（与 chartRoot 约定一致）
			f.seed(filepath.ToSlash(filepath.Join("templates", rel)), string(content))
			return nil
		})
		if err != nil {
			t.Fatalf("灌入模板 %s 失败: %v", tpl, err)
		}
	}
}

// parseGitLabPath 解析 /api/v4/projects/{id}/repository/... 形态路径。
// projectID 含斜杠（devops/deploy-templates），以锚点反向切割
func parseGitLabPath(path, anchor string) (projectID, rest string, ok bool) {
	const prefix = "/api/v4/projects/"
	if !strings.HasPrefix(path, prefix) {
		return "", "", false
	}
	idx := strings.Index(path, anchor)
	if idx < 0 {
		return "", "", false
	}
	return strings.TrimPrefix(path[:idx], prefix), path[idx+len(anchor):], true
}

func startFakeGitLab(t *testing.T) *fakeGitLab {
	t.Helper()
	f := &fakeGitLab{files: map[string]string{}}

	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	guard := func(w http.ResponseWriter) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failAuth {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "401 Unauthorized"})
			return false
		}
		return true
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w) {
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/repository/tree"):
			_, _, ok := parseGitLabPath(r.URL.Path, "/repository/tree")
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
				return
			}
			query := r.URL.Query()
			prefix := strings.TrimSuffix(query.Get("path"), "/") + "/"
			f.mu.Lock()
			nodes := []map[string]string{}
			for path := range f.files {
				if strings.HasPrefix(path, prefix) {
					nodes = append(nodes, map[string]string{
						"id": path, "name": filepath.Base(path), "type": "blob", "path": path, "mode": "100644",
					})
				}
			}
			f.mu.Unlock()
			writeJSON(w, http.StatusOK, nodes)

		case strings.Contains(r.URL.Path, "/repository/files/"):
			projectID, rest, ok := parseGitLabPath(r.URL.Path, "/repository/files/")
			_ = projectID
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
				return
			}
			filePath := strings.Trim(rest, "/")
			f.mu.Lock()
			content, found := f.files[filePath]
			f.mu.Unlock()
			if !found {
				writeJSON(w, http.StatusNotFound, map[string]string{"message": "file not found"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"file_name": filepath.Base(filePath), "file_path": filePath,
				"size": len(content), "encoding": "base64",
				"content": base64.StdEncoding.EncodeToString([]byte(content)), "ref": r.URL.Query().Get("ref"),
			})

		case strings.Contains(r.URL.Path, "/repository/commits"):
			var body struct {
				Branch        string `json:"branch"`
				CommitMessage string `json:"commit_message"`
				Actions       []struct {
					Action   string `json:"action"`
					FilePath string `json:"file_path"`
					Content  string `json:"content"`
				} `json:"actions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"message": "bad body"})
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			// 原子应用：先整体校验再一次性写入（GitLab commits API 语义）
			type pending struct {
				path, content string
				del           bool
			}
			ops := make([]pending, 0, len(body.Actions))
			for _, a := range body.Actions {
				if a.Action == "delete" {
					ops = append(ops, pending{path: a.FilePath, del: true})
					continue
				}
				content, decErr := base64.StdEncoding.DecodeString(a.Content)
				if decErr != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"message": "bad base64"})
					return
				}
				ops = append(ops, pending{path: a.FilePath, content: string(content)})
			}
			for _, op := range ops {
				if op.del {
					delete(f.files, op.path)
				} else {
					f.files[op.path] = op.content
				}
			}
			f.shaSeq++
			sha := fmt.Sprintf("fakesha%06d", f.shaSeq)
			f.commits = append(f.commits, body.CommitMessage)
			writeJSON(w, http.StatusCreated, map[string]string{"id": sha})

		case strings.Contains(r.URL.Path, "/repository/branches"):
			writeJSON(w, http.StatusCreated, map[string]string{"name": "branch"})

		case strings.Contains(r.URL.Path, "/merge_requests"):
			writeJSON(w, http.StatusCreated, map[string]any{
				"iid": 1, "title": "t", "state": "opened",
				"web_url": "http://gitlab.example.com/mr/1",
			})

		default:
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
		}
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

// ---------------------------------------------------------------------------
// 假 ArgoCD
// ---------------------------------------------------------------------------

type fakeArgo struct {
	server *httptest.Server
	mu     sync.Mutex
	apps   map[string]*argoApp
	// mode: ok = sync 后 Synced+Healthy；degraded = sync 后 Degraded
	mode        string
	createCount int
	syncCount   int
	deleteCount int
	putCount    int
}

type argoApp struct {
	manifest       map[string]any
	health         string
	sync           string
	operationStart string
}

func (f *fakeArgo) Has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.apps[name]
	return ok
}

func (f *fakeArgo) SyncCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncCount
}

func (f *fakeArgo) AutoSyncEnabled(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	app, ok := f.apps[name]
	if !ok {
		return false
	}
	spec, _ := app.manifest["spec"].(map[string]any)
	policy, _ := spec["syncPolicy"].(map[string]any)
	_, enabled := policy["automated"]
	return enabled
}

func (f *fakeArgo) Manifest(name string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	app, ok := f.apps[name]
	if !ok {
		return nil
	}
	out, _ := json.Marshal(app.manifest)
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	return m
}

// AddApp 预置一个外部 Application（scan 的 already_managed 判定用）
func (f *fakeArgo) AddApp(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.apps[name] = &argoApp{manifest: map[string]any{
		"metadata": map[string]any{"name": name, "namespace": "argocd"},
	}, health: "Healthy", sync: "Synced"}
}

func startFakeArgo(t *testing.T, mode string) *fakeArgo {
	t.Helper()
	f := &fakeArgo{apps: map[string]*argoApp{}, mode: mode}

	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"version": "2.11.3"})
	})
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			f.mu.Lock()
			items := []map[string]any{}
			for _, app := range f.apps {
				items = append(items, app.manifest)
			}
			f.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"items": items})
		case http.MethodPost:
			var manifest map[string]any
			if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"message": "bad body"})
				return
			}
			meta, _ := manifest["metadata"].(map[string]any)
			name, _ := meta["name"].(string)
			f.mu.Lock()
			defer f.mu.Unlock()
			if _, exists := f.apps[name]; exists {
				writeJSON(w, http.StatusConflict, map[string]string{"message": "application exists"})
				return
			}
			f.apps[name] = &argoApp{manifest: manifest, health: "Progressing", sync: "OutOfSync"}
			f.createCount++
			writeJSON(w, http.StatusCreated, manifest)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, nil)
		}
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
		if strings.HasSuffix(rest, "/sync") {
			name := strings.TrimSuffix(rest, "/sync")
			f.mu.Lock()
			app, ok := f.apps[name]
			if !ok {
				f.mu.Unlock()
				writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
				return
			}
			f.syncCount++
			app.operationStart = time.Now().UTC().Format(time.RFC3339Nano)
			if f.mode == "degraded" {
				app.health, app.sync = "Degraded", "Synced"
			} else {
				app.health, app.sync = "Healthy", "Synced"
			}
			f.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]string{})
			return
		}
		name := rest
		f.mu.Lock()
		app, ok := f.apps[name]
		if !ok {
			f.mu.Unlock()
			// hide403 模拟真实 ArgoCD RBAC：不存在的应用 DELETE/无 project 的 GET 返回
			// 隐藏存在性的 403，显式 ?project= 的 GET 才返回 404
			if f.mode == "hide403" && (r.Method == http.MethodDelete || (r.Method == http.MethodGet && r.URL.Query().Get("project") == "")) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "permission denied", "code": 7, "message": "permission denied"})
				return
			}
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "application not found"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			manifest := app.manifest
			health, syncStatus, operationStart := app.health, app.sync, app.operationStart
			f.mu.Unlock()
			out, _ := json.Marshal(manifest)
			var m map[string]any
			_ = json.Unmarshal(out, &m)
			m["status"] = map[string]any{
				"health":         map[string]any{"status": health},
				"sync":           map[string]any{"status": syncStatus},
				"operationState": map[string]any{"phase": "Succeeded", "startedAt": operationStart},
			}
			writeJSON(w, http.StatusOK, m)
		case http.MethodPut:
			var manifest map[string]any
			if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
				f.mu.Unlock()
				writeJSON(w, http.StatusBadRequest, map[string]string{"message": "bad body"})
				return
			}
			app.manifest = manifest
			f.putCount++
			f.mu.Unlock()
			writeJSON(w, http.StatusOK, manifest)
		case http.MethodDelete:
			delete(f.apps, name)
			f.deleteCount++
			f.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]string{})
		default:
			f.mu.Unlock()
			writeJSON(w, http.StatusMethodNotAllowed, nil)
		}
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

// ---------------------------------------------------------------------------
// 接管测试夹具
// ---------------------------------------------------------------------------

type takeoverFixture struct {
	server  *gin.Engine
	envID   string
	envName string
	k8s     *fakeK8s
	gl      *fakeGitLab
	argo    *fakeArgo
}

// newTakeoverFixture 组装一套完整的接管测试环境：
// 测试服务器 + 假 K8s（给定 Deployment）+ 假 GitLab（seed 全部通用模板）+ 假 ArgoCD，
// 并通过真实 API 配置模板仓（purpose=template）与环境。
func newTakeoverFixture(t *testing.T, envName string, deps ...*appsv1.Deployment) *takeoverFixture {
	t.Helper()
	return newTakeoverFixtureWithMode(t, envName, "ok", deps...)
}

func newTakeoverFixtureWithMode(t *testing.T, envName, argoMode string, deps ...*appsv1.Deployment) *takeoverFixture {
	t.Helper()
	server := newTestServer(t, withDeployGitOpsServices())
	fx := &takeoverFixture{
		server:  server,
		envName: envName,
		k8s:     startFakeK8sWithDeployments(t, deps...),
		gl:      startFakeGitLab(t),
		argo:    startFakeArgo(t, argoMode),
	}
	fx.gl.seedTemplatesFromDisk(t)

	// 共享测试库中清除既有模板仓，保证 FindFirstByPurpose 恰好命中本 fixture 的假 GitLab
	if err := testDB.Exec("DELETE FROM gitlab_repos WHERE purpose = 'template'").Error; err != nil {
		t.Fatalf("清理模板仓配置失败: %v", err)
	}

	// 配置模板仓（purpose=template）
	repoBody := map[string]any{
		"name": envName + "-templates", "url": fx.gl.server.URL + "/devops/deploy-templates.git",
		"token": "glpat-test", "default_branch": "main", "purpose": "template",
	}
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos", adminTok, repoBody), http.StatusCreated, 0)

	// 创建环境（kubeconfig 指向假 K8s，ArgoCD 指向假 ArgoCD）
	kubeconfigB64 := base64.StdEncoding.EncodeToString([]byte(fakeKubeconfig(fx.k8s.server.URL)))
	envBody := map[string]any{
		"name": envName, "k8s_cluster_url": "https://k8s-" + envName + ".example.com:6443",
		"kubeconfig": kubeconfigB64, "argocd_url": fx.argo.server.URL,
		"argocd_token": "argo-token", "registry_url": "registry.example.com/team",
	}
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, envBody), http.StatusCreated, 0)
	var created map[string]any
	if err := json.Unmarshal(env.Data, &created); err != nil {
		t.Fatalf("解析环境响应失败: %v", err)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("环境响应缺少 id: %v", created)
	}
	fx.envID = id
	// 登记现在会创建真实应用与成员记录。清理本 fixture 的登记记录，
	// 让下一个用例可以使用相同的 Deployment 名称而不被防重复校验拦截。
	t.Cleanup(func() {
		apps := testDB.Model(&model.Application{}).Select("id").Where("takeover->>'environment_id' = ?", fx.envID)
		if err := testDB.Where("application_id IN (?)", apps).Delete(&model.ApplicationMember{}).Error; err != nil {
			t.Errorf("清理接管测试成员失败: %v", err)
		}
		if err := testDB.Where("takeover->>'environment_id' = ?", fx.envID).Delete(&model.Application{}).Error; err != nil {
			t.Errorf("清理接管测试应用失败: %v", err)
		}
		// 模板仓记录与上述环境/应用同生命周期：fixture 创建的
		// <envName>-templates 指向本进程 httptest 假 GitLab 端口，
		// 测试结束端口即关闭，残留会让后续按 purpose=template 查询
		// 「唯一模板仓」的用例（本包或其他包）命中死地址而失败。
		// Unscoped 硬删：软删记录仍占 idx_gitlab_repos_name_active
		// 部分唯一索引的名额（deleted_at IS NULL 才唯一，虽不冲突但持续膨胀）
		if err := testDB.Unscoped().Where("name = ?", envName+"-templates").Delete(&model.GitLabRepo{}).Error; err != nil {
			t.Errorf("清理接管测试模板仓失败: %v", err)
		}
	})
	return fx
}

// takeoverTaskView GetTask 响应的解析结构
type takeoverTaskView struct {
	Task struct {
		ID         string  `json:"id"`
		Status     string  `json:"status"`
		Total      int     `json:"total"`
		Completed  int     `json:"completed"`
		Failed     int     `json:"failed"`
		CreatedBy  string  `json:"created_by"`
		SyncStatus string  `json:"sync_status"`
		FinishedAt *string `json:"finished_at"`
	} `json:"task"`
	Items []struct {
		ID               string `json:"id"`
		AppName          string `json:"app_name"`
		Namespace        string `json:"namespace"`
		Template         string `json:"template"`
		Status           string `json:"status"`
		SyncStatus       string `json:"sync_status"`
		SyncError        string `json:"sync_error"`
		RenderConsistent *bool  `json:"render_consistent"`
		Severity         string `json:"severity"`
		Error            string `json:"error"`
		ArgoCDAppName    string `json:"argocd_app_name"`
		GitCommitSHA     string `json:"git_commit_sha"`
	} `json:"items"`
}

func getTaskView(t *testing.T, server *gin.Engine, taskID string) takeoverTaskView {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/takeover/tasks/"+taskID, adminTok, nil), http.StatusOK, 0)
	var view takeoverTaskView
	if err := json.Unmarshal(env.Data, &view); err != nil {
		t.Fatalf("解析任务响应失败: %v，响应: %s", err, env.Data)
	}
	return view
}

// waitTaskDone 轮询任务直到终态（success/failed/rolled_back）
func waitTaskDone(t *testing.T, server *gin.Engine, taskID string) takeoverTaskView {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		view := getTaskView(t, server, taskID)
		switch view.Task.Status {
		case "success", "failed", "rolled_back":
			return view
		}
		if time.Now().After(deadline) {
			t.Fatalf("任务 %s 在 90s 内未到终态，当前状态 %s（completed=%d failed=%d）",
				taskID, view.Task.Status, view.Task.Completed, view.Task.Failed)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// itemByName 按应用名取任务明细
func itemByName(t *testing.T, view takeoverTaskView, app string) int {
	t.Helper()
	for i := range view.Items {
		if view.Items[i].AppName == app {
			return i
		}
	}
	t.Fatalf("任务明细缺少应用 %s", app)
	return -1
}

// postExecute 调用接管执行接口并返回 task_id
func postExecute(t *testing.T, fx *takeoverFixture, deployments []string, overwrite bool) string {
	t.Helper()
	body := map[string]any{
		"env_id": fx.envID, "deployments": deployments,
		"options": map[string]any{"auto_sync": false, "overwrite": overwrite, "create_mr": false},
	}
	env := requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/execute", adminTok, body), http.StatusOK, 0)
	var out struct {
		TaskID string `json:"task_id"`
		Total  int    `json:"total"`
	}
	if err := json.Unmarshal(env.Data, &out); err != nil {
		t.Fatalf("解析 execute 响应失败: %v", err)
	}
	if out.TaskID == "" {
		t.Fatalf("execute 响应缺少 task_id")
	}
	return out.TaskID
}

// postScan 调用扫描接口
func postScan(t *testing.T, fx *takeoverFixture) map[string]ScannedDeploymentView {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, fx.server, http.MethodGet, "/api/v1/takeover/scan?env_id="+fx.envID, adminTok, nil), http.StatusOK, 0)
	var out struct {
		EnvID       string                  `json:"env_id"`
		Deployments []ScannedDeploymentView `json:"deployments"`
	}
	if err := json.Unmarshal(env.Data, &out); err != nil {
		t.Fatalf("解析扫描响应失败: %v", err)
	}
	byName := map[string]ScannedDeploymentView{}
	for _, d := range out.Deployments {
		byName[d.Name] = d
	}
	return byName
}

// ScannedDeploymentView 扫描响应条目（与后端 JSON 对齐）
type ScannedDeploymentView struct {
	Name            string  `json:"name"`
	Namespace       string  `json:"namespace"`
	Image           string  `json:"image"`
	Replicas        int32   `json:"replicas"`
	Status          string  `json:"status"`
	AlreadyManaged  bool    `json:"already_managed"`
	OwnerReferenced bool    `json:"owner_referenced"`
	MatchedTemplate string  `json:"matched_template"`
	Confidence      float64 `json:"confidence"`
}
