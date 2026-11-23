package integration

import (
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/unideploy/unideploy/internal/argocd"
	jsonpatch "gopkg.in/evanphx/json-patch.v4"
)

type fakeArgoAppStore struct {
	mu            sync.Mutex
	apps          map[string]map[string]any
	revision      uint64
	creates       int
	patches       int
	writeAttempts atomic.Int64
}

func newFakeArgoAppStore() *fakeArgoAppStore {
	return &fakeArgoAppStore{apps: map[string]map[string]any{}}
}

func (s *fakeArgoAppStore) put(manifest map[string]any) string {
	meta, _ := manifest["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	return s.putNamed(name, manifest)
}

func cloneArgoManifest(manifest map[string]any) map[string]any {
	raw, _ := json.Marshal(manifest)
	var copy map[string]any
	_ = json.Unmarshal(raw, &copy)
	return copy
}

func (s *fakeArgoAppStore) putNamed(name string, manifest map[string]any) string {
	if name == "" || manifest == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveLocked(name, cloneArgoManifest(manifest))
	return name
}

func (s *fakeArgoAppStore) saveLocked(name string, manifest map[string]any) {
	meta, _ := manifest["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		manifest["metadata"] = meta
	}
	s.revision++
	meta["name"] = name
	if meta["namespace"] == nil {
		meta["namespace"] = "argocd"
	}
	if meta["uid"] == nil {
		previous, _ := s.apps[name]["metadata"].(map[string]any)
		uid, _ := previous["uid"].(string)
		if uid == "" {
			uid = strconv.FormatUint(s.revision, 10)
		}
		meta["uid"] = uid
	}
	meta["resourceVersion"] = strconv.FormatUint(s.revision, 10)
	s.apps[name] = manifest
}

func (s *fakeArgoAppStore) create(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var manifest map[string]any
	if r.URL.Query().Get("upsert") == "true" || json.NewDecoder(r.Body).Decode(&manifest) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	meta, _ := manifest["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	spec, _ := manifest["spec"].(map[string]any)
	if name == "" || spec["project"] == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.creates++
	if s.apps[name] != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	s.saveLocked(name, manifest)
	w.WriteHeader(http.StatusCreated)
}

func (s *fakeArgoAppStore) writeCounts() (creates, patches int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.creates, s.patches
}

func (s *fakeArgoAppStore) get(w http.ResponseWriter, r *http.Request, name string, status map[string]any) {
	resp := s.response(name, status)
	spec, _ := resp["spec"].(map[string]any)
	project := r.URL.Query().Get("project")
	if spec == nil || (project != "" && spec["project"] != project) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":5}`))
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *fakeArgoAppStore) patch(w http.ResponseWriter, r *http.Request, name string) {
	var body struct {
		Patch, PatchType, Project, AppNamespace string
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.PatchType != "json" ||
		body.Project == "" || body.Project != r.URL.Query().Get("project") {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	patch, err := jsonpatch.DecodePatch([]byte(body.Patch))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.patches++
	manifest := s.apps[name]
	spec, _ := manifest["spec"].(map[string]any)
	meta, _ := manifest["metadata"].(map[string]any)
	if spec["project"] != body.Project || meta["namespace"] != body.AppNamespace {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	raw, _ := json.Marshal(manifest)
	out, err := patch.Apply(raw)
	if err != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	var saved map[string]any
	_ = json.Unmarshal(out, &saved)
	s.saveLocked(name, saved)
	_ = json.NewEncoder(w).Encode(saved)
}

type fakeArgoSync struct {
	Project string
	Infos   []map[string]string
}

func (s *fakeArgoAppStore) recordSync(name string, sync fakeArgoSync) bool {
	return s.recordSyncPhase(name, sync, "Succeeded")
}

func (s *fakeArgoAppStore) recordSyncPhase(name string, sync fakeArgoSync, phase string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	manifest := cloneArgoManifest(s.apps[name])
	spec, _ := manifest["spec"].(map[string]any)
	if spec == nil || sync.Project != "" && spec["project"] != sync.Project {
		return false
	}
	manifest["status"] = map[string]any{
		"operationState": map[string]any{"phase": phase, "operation": map[string]any{"info": sync.Infos}},
	}
	s.saveLocked(name, manifest)
	return true
}

func (s *fakeArgoAppStore) sync(w http.ResponseWriter, r *http.Request, name string) {
	var sync fakeArgoSync
	if json.NewDecoder(r.Body).Decode(&sync) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !s.recordSync(name, sync) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = w.Write([]byte(`{}`))
}

func (s *fakeArgoAppStore) response(name string, status map[string]any) map[string]any {
	s.mu.Lock()
	resp := cloneArgoManifest(s.apps[name])
	s.mu.Unlock()
	if resp == nil {
		resp = map[string]any{"metadata": map[string]any{"name": name}}
	}
	if status != nil {
		live, _ := resp["status"].(map[string]any)
		if live == nil {
			live = map[string]any{}
		}
		for k, v := range withLiveImages(status, resp) {
			live[k] = v
		}
		resp["status"] = live
	}
	return resp
}

func liveImagesFromManifest(manifest map[string]any) []string {
	if manifest == nil {
		return nil
	}
	tag := argocd.HelmParameterValue(manifest, "image.tag")
	if tag == "" {
		return nil
	}
	repo := argocd.HelmParameterValue(manifest, "image.repository")
	if repo == "" {
		repo = "fake/registry/app"
	}
	return []string{repo + ":" + tag}
}

// withLiveImages 在 status 未提供 summary.images 时按 manifest 回填 live 镜像；
// 返回新 map，避免修改调用方复用/断言用的 status 对象。
func withLiveImages(status map[string]any, manifest map[string]any) map[string]any {
	out := make(map[string]any, len(status)+1)
	for k, v := range status {
		out[k] = v
	}
	if summary, ok := out["summary"].(map[string]any); ok {
		if _, has := summary["images"]; has {
			return out
		}
	}
	if images := liveImagesFromManifest(manifest); len(images) > 0 {
		out["summary"] = map[string]any{"images": images}
	}
	return out
}

// hasSpec 报告该应用是否已被写入过带 spec 的 manifest
func (s *fakeArgoAppStore) hasSpec(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, ok := s.apps[name]
	if !ok {
		return false
	}
	_, has := stored["spec"]
	return has
}
