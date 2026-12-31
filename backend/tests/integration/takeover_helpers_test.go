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
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
	jsonpatch "gopkg.in/evanphx/json-patch.v4"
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
	secrets     map[types.NamespacedName]*corev1.Secret
}

func (f *fakeK8s) snapshot() []appsv1.Deployment {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshotLocked()
}

func (f *fakeK8s) pullSecret(namespace, name string) *corev1.Secret {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.secrets[types.NamespacedName{Namespace: namespace, Name: name}].DeepCopy()
}

func startFakeK8sWithDeployments(t *testing.T, deps ...*appsv1.Deployment) *fakeK8s {
	t.Helper()
	f := &fakeK8s{secrets: make(map[types.NamespacedName]*corev1.Secret)}
	namespaces := make(map[string]bool)
	for _, d := range deps {
		f.deployments = append(f.deployments, *d.DeepCopy())
		namespaces[d.Namespace] = true
	}
	writeJSON := func(w http.ResponseWriter, status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}
	notFound := func(w http.ResponseWriter) {
		writeJSON(w, http.StatusNotFound, metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   metav1.StatusFailure, Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound,
		})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/{namespace}", func(w http.ResponseWriter, r *http.Request) {
		namespace := r.PathValue("namespace")
		if !namespaces[namespace] {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, corev1.Namespace{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
		})
	})
	mux.HandleFunc("GET /api/v1/namespaces/{namespace}/secrets/{name}", func(w http.ResponseWriter, r *http.Request) {
		secret := f.pullSecret(r.PathValue("namespace"), r.PathValue("name"))
		if secret == nil {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, secret)
	})
	writeSecret := func(w http.ResponseWriter, r *http.Request) {
		namespace := r.PathValue("namespace")
		if !namespaces[namespace] {
			notFound(w)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var secret corev1.Secret
		if _, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, &secret); err != nil || secret.Namespace != namespace || secret.Name == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		secret.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"}
		key := types.NamespacedName{Namespace: namespace, Name: secret.Name}
		f.mu.Lock()
		defer f.mu.Unlock()
		status := http.StatusCreated
		switch r.Method {
		case http.MethodPut:
			if r.PathValue("name") != secret.Name || f.secrets[key] == nil {
				notFound(w)
				return
			}
			status = http.StatusOK
		case http.MethodPatch:
			if r.PathValue("name") != secret.Name {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			status = http.StatusOK
		default:
			if f.secrets[key] != nil {
				w.WriteHeader(http.StatusConflict)
				return
			}
		}
		f.secrets[key] = &secret
		writeJSON(w, status, &secret)
	}
	mux.HandleFunc("POST /api/v1/namespaces/{namespace}/secrets", writeSecret)
	mux.HandleFunc("PUT /api/v1/namespaces/{namespace}/secrets/{name}", writeSecret)
	mux.HandleFunc("PATCH /api/v1/namespaces/{namespace}/secrets/{name}", writeSecret)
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
	mux.HandleFunc("/apis/apps/v1/statefulsets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"StatefulSetList","items":[]}`))
	})
	mux.HandleFunc("/apis/batch/v1/cronjobs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"batch/v1","kind":"CronJobList","items":[]}`))
	})
	mux.HandleFunc("/apis/autoscaling/v2/horizontalpodautoscalers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"autoscaling/v2","kind":"HorizontalPodAutoscalerList","items":[]}`))
	})
	mux.HandleFunc("/apis/autoscaling/v1/horizontalpodautoscalers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"autoscaling/v1","kind":"HorizontalPodAutoscalerList","items":[]}`))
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
	server           *httptest.Server
	mu               sync.Mutex
	files            map[string]string
	versions         map[string]string
	commitSnapshots  map[string]map[string]string
	commits          []string
	failAuth         bool
	branchReadOnly   bool
	failDeleteCommit bool
	shaSeq           int
	committedSHAs    map[string]bool
	readbackHead     string
	branchHeads      []string
	treePageSize     int
	writeAttempts    int
	readbackQueries  []string
}

func (f *fakeGitLab) readbackRequests() (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writeAttempts, slices.Clone(f.readbackQueries)
}

func (f *fakeGitLab) seed(path, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shaSeq++
	f.files[path] = content
	f.versions[path] = fmt.Sprintf("fakesha%06d", f.shaSeq)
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

func (f *fakeGitLab) readbackTree(dir string, page int) []map[string]string {
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	children := map[string]string{}
	for file := range f.files {
		rel, ok := strings.CutPrefix(file, prefix)
		if !ok || rel == "" {
			continue
		}
		name, _, isDir := strings.Cut(rel, "/")
		if isDir {
			children[name] = "tree"
		} else {
			children[name] = "blob"
		}
	}
	names := make([]string, 0, len(children))
	for name := range children {
		names = append(names, name)
	}
	slices.Sort(names)
	nodes := []map[string]string{}
	start := (page - 1) * f.treePageSize
	if start >= len(names) {
		return nodes
	}
	for _, name := range names[start:min(start+f.treePageSize, len(names))] {
		nodes = append(nodes, map[string]string{"name": name, "path": prefix + name, "type": children[name]})
	}
	return nodes
}

func startFakeGitLab(t *testing.T) *fakeGitLab {
	t.Helper()
	f := &fakeGitLab{
		files:           map[string]string{},
		versions:        map[string]string{},
		commitSnapshots: map[string]map[string]string{},
		committedSHAs:   map[string]bool{},
		treePageSize:    100,
	}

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
		if r.Method != http.MethodGet {
			f.mu.Lock()
			f.writeAttempts++
			f.mu.Unlock()
		}
		if !guard(w) {
			return
		}
		const projectPath = "/api/v4/projects/devops/deploy-templates"
		const numericRepo = "/api/v4/projects/41/repository/"
		if r.Method == http.MethodGet && (r.URL.Path == projectPath || strings.HasPrefix(r.URL.Path, numericRepo)) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.readbackQueries = append(f.readbackQueries, r.URL.RequestURI())
			suffix := strings.TrimPrefix(r.URL.Path, numericRepo)
			switch {
			case r.URL.Path == projectPath:
				writeJSON(w, http.StatusOK, map[string]any{"id": 41, "path_with_namespace": "devops/deploy-templates"})
			case suffix == "branches/main":
				head := f.readbackHead
				if len(f.branchHeads) > 0 {
					head = f.branchHeads[0]
					f.branchHeads = f.branchHeads[1:]
				}
				writeJSON(w, http.StatusOK, map[string]any{"name": "main", "commit": map[string]string{"id": head}})
			case strings.HasPrefix(suffix, "commits/") && f.committedSHAs[strings.TrimPrefix(suffix, "commits/")]:
				writeJSON(w, http.StatusOK, map[string]string{"id": strings.TrimPrefix(suffix, "commits/")})
			case suffix == "tree" && f.readbackHead != "" && r.URL.Query().Get("ref") == f.readbackHead:
				page, err := strconv.Atoi(r.URL.Query().Get("page"))
				if err == nil && page >= 1 && page <= 100 {
					writeJSON(w, http.StatusOK, f.readbackTree(r.URL.Query().Get("path"), page))
					return
				}
				writeJSON(w, http.StatusBadRequest, nil)
			default:
				writeJSON(w, http.StatusNotFound, nil)
			}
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
			ref := query.Get("ref")
			prefix := strings.TrimSuffix(query.Get("path"), "/") + "/"
			f.mu.Lock()
			srcFiles := f.files
			if ref != "" && ref != "main" {
				snap, snapOK := f.commitSnapshots[ref]
				if !snapOK {
					f.mu.Unlock()
					writeJSON(w, http.StatusNotFound, map[string]string{"message": "ref not found"})
					return
				}
				srcFiles = snap
			}
			nodes := []map[string]string{}
			page := 1
			if rawPage := query.Get("page"); rawPage != "" {
				if parsed, perr := strconv.Atoi(rawPage); perr == nil && parsed >= 1 {
					page = parsed
				}
			}
			var matched []string
			for path := range srcFiles {
				if strings.HasPrefix(path, prefix) {
					matched = append(matched, path)
				}
			}
			slices.Sort(matched)
			start := (page - 1) * f.treePageSize
			if start < len(matched) {
				for _, path := range matched[start:min(start+f.treePageSize, len(matched))] {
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
			ref := r.URL.Query().Get("ref")
			f.mu.Lock()
			var (
				content string
				found   bool
				version string
			)
			if ref == "" || ref == "main" {
				content, found = f.files[filePath]
				version = f.versions[filePath]
			} else if snap, snapOK := f.commitSnapshots[ref]; snapOK {
				content, found = snap[filePath]
				version = ref
			}
			f.mu.Unlock()
			if !found {
				writeJSON(w, http.StatusNotFound, map[string]string{"message": "file not found"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"file_name": filepath.Base(filePath), "file_path": filePath,
				"size": len(content), "encoding": "base64",
				"content": base64.StdEncoding.EncodeToString([]byte(content)), "ref": ref,
				"last_commit_id": version,
			})

		case strings.Contains(r.URL.Path, "/repository/commits"):
			var body struct {
				Branch        string `json:"branch"`
				CommitMessage string `json:"commit_message"`
				Actions       []struct {
					Action       string `json:"action"`
					FilePath     string `json:"file_path"`
					Content      string `json:"content"`
					LastCommitID string `json:"last_commit_id"`
				} `json:"actions"`
			}
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil || body.Branch != "main" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"message": "bad commit request"})
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.branchReadOnly {
				writeJSON(w, http.StatusForbidden, map[string]string{"message": "read-only branch"})
				return
			}
			contents := make(map[string]string, len(body.Actions))
			for _, a := range body.Actions {
				version := f.versions[a.FilePath]
				if (a.Action == "create" && version != "") ||
					((a.Action == "delete" || a.Action == "update") && (version == "" || a.LastCommitID != version)) {
					writeJSON(w, http.StatusBadRequest, map[string]string{"message": "file version changed"})
					return
				}
				if a.Action == "delete" {
					if f.failDeleteCommit {
						writeJSON(w, http.StatusServiceUnavailable, map[string]string{"message": "delete commit unavailable"})
						return
					}
					continue
				}
				content, err := base64.StdEncoding.DecodeString(a.Content)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"message": "bad base64"})
					return
				}
				contents[a.FilePath] = string(content)
			}
			f.shaSeq++
			sha := fmt.Sprintf("fakesha%06d", f.shaSeq)
			for _, a := range body.Actions {
				if a.Action == "delete" {
					delete(f.files, a.FilePath)
					delete(f.versions, a.FilePath)
				} else {
					f.files[a.FilePath] = contents[a.FilePath]
					f.versions[a.FilePath] = sha
				}
			}
			f.committedSHAs[sha] = true
			f.commitSnapshots[sha] = maps.Clone(f.files)
			f.readbackHead = sha
			f.commits = append(f.commits, body.CommitMessage)
			writeJSON(w, http.StatusCreated, map[string]string{"id": sha})

		case strings.Contains(r.URL.Path, "/repository/branches/"):
			_, branch, _ := parseGitLabPath(r.URL.Path, "/repository/branches/")
			if r.Method != http.MethodGet || branch != "main" {
				writeJSON(w, http.StatusNotFound, map[string]string{"message": "branch not found"})
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"name": branch, "can_push": !f.branchReadOnly})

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
	mode          string
	revision      int
	createCount   int
	syncCount     int
	deleteCount   int
	putCount      int
	patchCount    int
	deleteResult  string
	syncUncertain bool
	writeAttempts int
	projectReads  []string
}

func (f *fakeArgo) readbackRequests() (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writeAttempts, slices.Clone(f.projectReads)
}

type argoApp struct {
	manifest       map[string]any
	health         string
	sync           string
	operationStart string
	operationInfo  []map[string]string
	pendingInfo    []map[string]string
	observedImages []string
}

func (f *fakeArgo) setObservation(t *testing.T, name, health, syncStatus string, images ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	app := f.apps[name]
	if app == nil {
		t.Fatalf("fake ArgoCD 中不存在 Application %s", name)
	}
	app.health, app.sync = health, syncStatus
	app.observedImages = append([]string(nil), images...)
}

func (f *fakeArgo) writeCounts() (creates, puts, patches int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.createCount, f.putCount, f.patchCount
}

func (f *fakeArgo) setRevision(manifest map[string]any) {
	f.revision++
	meta := manifest["metadata"].(map[string]any)
	meta["resourceVersion"] = fmt.Sprint(f.revision)
}

func (f *fakeArgo) DeleteCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deleteCount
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
			writeJSON(w, http.StatusOK, map[string]any{"items": items})
			f.mu.Unlock()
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
			meta["uid"] = fmt.Sprintf("argo-fixture-%d", f.createCount+1)
			f.setRevision(manifest)
			f.apps[name] = &argoApp{manifest: manifest, health: "Progressing", sync: "OutOfSync"}
			f.createCount++
			writeJSON(w, http.StatusCreated, manifest)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, nil)
		}
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
		f.mu.Lock()
		defer f.mu.Unlock()
		name := strings.TrimSuffix(rest, "/sync")
		app := f.apps[name]
		project := r.URL.Query().Get("project")
		if r.Method == http.MethodGet && name == rest {
			f.projectReads = append(f.projectReads, project)
		}
		var actualProject any
		if app != nil {
			spec, _ := app.manifest["spec"].(map[string]any)
			actualProject = spec["project"]
		}
		if r.Method == http.MethodDelete {
			f.deleteCount++
		}
		if app == nil || (project != "" && project != actualProject) {
			if f.mode == "hide403" && project == "" {
				writeJSON(w, http.StatusForbidden, map[string]any{"code": 7, "message": "permission denied"})
				return
			}
			writeJSON(w, http.StatusNotFound, map[string]any{"code": 5, "message": "application not found"})
			return
		}
		if name != rest {
			var request struct {
				Project string              `json:"project"`
				Infos   []map[string]string `json:"infos"`
			}
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&request) != nil {
				writeJSON(w, http.StatusBadRequest, nil)
				return
			}
			if request.Project != "" && (request.Project != actualProject ||
				(len(request.Infos) > 0 && (len(request.Infos) != 1 ||
					request.Infos[0]["name"] != "unideploy.sync-request" || request.Infos[0]["value"] == ""))) {
				writeJSON(w, http.StatusBadRequest, nil)
				return
			}
			f.syncCount++
			app.operationStart = time.Now().UTC().Format(time.RFC3339Nano)
			app.health, app.sync = "Healthy", "Synced"
			if f.mode == "degraded" {
				app.health = "Degraded"
			}
			if f.syncUncertain {
				app.pendingInfo = request.Infos
				writeJSON(w, http.StatusGatewayTimeout, nil)
				return
			}
			app.operationInfo = request.Infos
			writeJSON(w, http.StatusOK, map[string]string{})
			return
		}
		switch r.Method {
		case http.MethodGet:
			m := make(map[string]any, len(app.manifest)+1)
			for k, v := range app.manifest {
				m[k] = v
			}
			m["status"] = map[string]any{
				"health":  map[string]any{"status": app.health},
				"sync":    map[string]any{"status": app.sync},
				"summary": map[string]any{"images": app.observedImages},
				"operationState": map[string]any{
					"phase": "Succeeded", "startedAt": app.operationStart,
					"operation": map[string]any{"info": app.operationInfo},
				},
			}
			writeJSON(w, http.StatusOK, m)
		case http.MethodPatch:
			f.patchCount++
			var body struct {
				Patch, PatchType, Project, AppNamespace string
			}
			meta, _ := app.manifest["metadata"].(map[string]any)
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.PatchType != "json" ||
				project == "" || body.Project != project || meta["namespace"] != body.AppNamespace {
				writeJSON(w, http.StatusBadRequest, nil)
				return
			}
			patch, err := jsonpatch.DecodePatch([]byte(body.Patch))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, nil)
				return
			}
			original, _ := json.Marshal(app.manifest)
			patched, err := patch.Apply(original)
			if err != nil {
				writeJSON(w, http.StatusConflict, nil)
				return
			}
			var manifest map[string]any
			if err := json.Unmarshal(patched, &manifest); err != nil {
				writeJSON(w, http.StatusBadRequest, nil)
				return
			}
			f.setRevision(manifest)
			app.manifest = manifest
			writeJSON(w, http.StatusOK, manifest)
		case http.MethodPut:
			f.putCount++
			writeJSON(w, http.StatusMethodNotAllowed, nil)
		case http.MethodDelete:
			meta, _ := app.manifest["metadata"].(map[string]any)
			labels, _ := meta["labels"].(map[string]any)
			if r.URL.Query().Get("cascade") != "false" || (labels["unideploy.io/takeover"] == "true" && project == "") {
				writeJSON(w, http.StatusBadRequest, nil)
				return
			}
			switch f.deleteResult {
			case "forbidden":
				writeJSON(w, http.StatusForbidden, map[string]any{"code": 7, "message": "permission denied"})
				return
			case "timeout":
				delete(f.apps, name)
				writeJSON(w, http.StatusGatewayTimeout, nil)
				return
			case "still-present":
			default:
				delete(f.apps, name)
			}
			writeJSON(w, http.StatusOK, map[string]string{})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, nil)
		}
	})
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			f.mu.Lock()
			f.writeAttempts++
			f.mu.Unlock()
		}
		mux.ServeHTTP(w, r)
	}))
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
	return newTakeoverFixtureForServer(t, newTestServer(t, withDeployGitOpsServices()), envName, argoMode, deps...)
}

func newTakeoverFixtureForServer(t *testing.T, server *gin.Engine, envName, argoMode string, deps ...*appsv1.Deployment) *takeoverFixture {
	t.Helper()
	fx := &takeoverFixture{
		server:  server,
		envName: envName,
		k8s:     startFakeK8sWithDeployments(t, deps...),
		gl:      startFakeGitLab(t),
		argo:    startFakeArgo(t, argoMode),
	}

	// 共享测试库中清除既有模板仓与同名残留环境，保证每个 fixture 独立幂等、可重复执行
	if err := testDB.Exec("DELETE FROM gitlab_repos WHERE purpose = 'template'").Error; err != nil {
		t.Fatalf("清理模板仓配置失败: %v", err)
	}
	if err := testDB.Unscoped().Where("name = ?", envName).Delete(&model.Environment{}).Error; err != nil {
		t.Fatalf("清理同名残留环境失败: %v", err)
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
	// v2.0 登记创建真实应用、成员记录与 application_gitops_bindings (origin=imported)。
	// 清理本 fixture 的登记与接管任务记录，避免污染共享测试库上的后续同名 Deployment 或 DORA 用例。
	t.Cleanup(func() {
		var appIDs []string
		_ = testDB.Unscoped().Model(&model.ApplicationGitOpsBinding{}).
			Where("environment_id = ?", fx.envID).Pluck("application_id", &appIDs).Error
		var itemAppIDs []string
		_ = testDB.Unscoped().Model(&model.TakeoverItem{}).
			Where("environment_id = ? AND application_id IS NOT NULL", fx.envID).Pluck("application_id", &itemAppIDs).Error
		appIDs = append(appIDs, itemAppIDs...)

		_ = testDB.Unscoped().Where("task_id IN (SELECT id FROM takeover_tasks WHERE env_id = ?)", fx.envID).
			Delete(&model.TakeoverItem{}).Error
		_ = testDB.Unscoped().Where("env_id = ?", fx.envID).Delete(&model.TakeoverTask{}).Error
		_ = testDB.Unscoped().Where("environment_id = ?", fx.envID).Delete(&model.DeploymentRecord{}).Error
		_ = testDB.Unscoped().Where("environment_id = ?", fx.envID).Delete(&model.ApplicationGitOpsBinding{}).Error
		_ = testDB.Unscoped().Where("environment_id = ?", fx.envID).Delete(&model.ApplicationBuildConfig{}).Error

		if len(appIDs) > 0 {
			_ = testDB.Where("aggregate_id IN ?", appIDs).Delete(&model.PlatformEvent{}).Error
			_ = testDB.Unscoped().Where("application_id IN ?", appIDs).Delete(&model.ApplicationMember{}).Error
			_ = testDB.Unscoped().Where("id IN ?", appIDs).Delete(&model.Application{}).Error
		}
		if err := testDB.Unscoped().Where("id = ?", fx.envID).Delete(&model.Environment{}).Error; err != nil {
			t.Errorf("清理接管测试环境失败: %v", err)
		}
		if err := testDB.Unscoped().Where("name = ?", envName+"-templates").Delete(&model.GitLabRepo{}).Error; err != nil {
			t.Errorf("清理接管测试模板仓失败: %v", err)
		}
	})
	return fx
}

// findImportedApp 按环境 ID 与应用名读取 v2.0 导入落库的 Application 及 application_gitops_bindings 行
func findImportedApp(t *testing.T, envID, name string) (model.Application, model.ApplicationGitOpsBinding) {
	t.Helper()
	var binding model.ApplicationGitOpsBinding
	if err := testDB.Joins("JOIN applications ON applications.id = application_gitops_bindings.application_id").
		Where("applications.name = ? AND applications.deleted_at IS NULL AND application_gitops_bindings.environment_id = ? AND application_gitops_bindings.deleted_at IS NULL", name, envID).
		Take(&binding).Error; err != nil {
		t.Fatalf("查询导入应用 %s 的 GitOps 绑定失败: %v", name, err)
	}
	var app model.Application
	if err := testDB.Take(&app, "id = ?", binding.ApplicationID).Error; err != nil {
		t.Fatalf("读取导入应用 %s 失败: %v", name, err)
	}
	return app, binding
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
		KustomizePath    string `json:"kustomize_path"`
		WorkloadName     string `json:"workload_name"`
		TargetContainer  string `json:"target_container"`
		HPAManaged       bool   `json:"hpa_managed"`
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
	Name                  string   `json:"name"`
	Namespace             string   `json:"namespace"`
	Image                 string   `json:"image"`
	Containers            []string `json:"containers"`
	TargetContainer       string   `json:"target_container"`
	Replicas              int32    `json:"replicas"`
	Status                string   `json:"status"`
	AlreadyManaged        bool     `json:"already_managed"`
	OwnerReferenced       bool     `json:"owner_referenced"`
	HPAManaged            bool     `json:"hpa_managed"`
	PlaintextSensitiveEnv []string `json:"plaintext_sensitive_env"`
	MatchedTemplate       string   `json:"matched_template"`
	Confidence            float64  `json:"confidence"`
}
