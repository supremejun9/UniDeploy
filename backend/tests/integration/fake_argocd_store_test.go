// T2-fix2（Ruling 8）：部署轮询收敛要求「ArgoCD 实际 image.tag == 记录目标镜像」。
// 假 ArgoCD 必须对齐真实语义：平台经 POST upsert / PUT 提交的 Application manifest
// 即成为 live 状态，后续 GET 返回的 spec（含 image.tag Helm 参数）反映已应用的值。
// fakeArgoAppStore 供各部署链路假件复用：保存提交的 manifest，GET 时叠加各假件
// 自定义的 status（health/sync/history）后返回。
package integration

import (
	"encoding/json"
	"sync"
)

type fakeArgoAppStore struct {
	mu   sync.Mutex
	apps map[string]map[string]any
}

func newFakeArgoAppStore() *fakeArgoAppStore {
	return &fakeArgoAppStore{apps: map[string]map[string]any{}}
}

// put 按 manifest 的 metadata.name 保存（POST upsert 语义），返回应用名；
// 保存前做一次 JSON 往返深拷贝，避免与调用方持有的 map（断言用）共享引用
func (s *fakeArgoAppStore) put(manifest map[string]any) string {
	meta, _ := manifest["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	if name == "" {
		return ""
	}
	return s.putNamed(name, manifest)
}

// putNamed 按 URL 中的应用名保存（PUT 更新语义），manifest 缺 metadata.name 时补齐
func (s *fakeArgoAppStore) putNamed(name string, manifest map[string]any) string {
	if name == "" {
		return ""
	}
	out, _ := json.Marshal(manifest)
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	meta, _ := m["metadata"].(map[string]any)
	if meta == nil {
		m["metadata"] = map[string]any{"name": name}
	} else if n, _ := meta["name"].(string); n == "" {
		meta["name"] = name
	}
	s.mu.Lock()
	s.apps[name] = m
	s.mu.Unlock()
	return name
}

// response 构造 GET 响应：metadata + 已存储的 spec（未写入过则缺省，保持各假件
// 原有「应用不存在/无 spec」语义）+ 调用方给定的 status
func (s *fakeArgoAppStore) response(name string, status map[string]any) map[string]any {
	s.mu.Lock()
	stored, ok := s.apps[name]
	s.mu.Unlock()
	resp := map[string]any{"metadata": map[string]any{"name": name}}
	if ok {
		if meta, has := stored["metadata"]; has {
			resp["metadata"] = meta
		}
		if spec, has := stored["spec"]; has {
			resp["spec"] = spec
		}
	}
	if status != nil {
		resp["status"] = status
	}
	return resp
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
