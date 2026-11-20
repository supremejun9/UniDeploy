package executors

import "testing"

// 同名 tag 防不滚动（拍板：自动加序号）：仅精确同 tag 命中，追加 -2；
// 上次已 bump 后重推原 tag 不再命中（ArgoCD 引用变化自然滚动）
func TestSameTagBump(t *testing.T) {
	t.Run("同名命中追加序号", func(t *testing.T) {
		ref := "zh-harbor.example.com/dist/office-bpm:RC_261119_02"
		tag, hit := sameTagBump(ref, ref)
		if !hit || tag != "RC_261119_02-2" {
			t.Fatalf("应命中并追加 -2: tag=%q hit=%v", tag, hit)
		}
	})
	t.Run("tag 含端口镜像地址不误判", func(t *testing.T) {
		ref := "harbor.local:8443/dist/app:v1"
		if _, hit := sameTagBump(ref, "harbor.local:8443/dist/app:v2"); hit {
			t.Fatal("不同 tag 不应命中")
		}
		tag, hit := sameTagBump(ref, ref)
		if !hit || tag != "v1-2" {
			t.Fatalf("含端口地址应取最后一个冒号后的 tag: %q", tag)
		}
	})
	t.Run("上次已 bump 重推原 tag 不命中", func(t *testing.T) {
		if _, hit := sameTagBump("h/d/a:v1", "h/d/a:v1-2"); hit {
			t.Fatal("原 tag 与已 bump 的 -2 不同，不应命中")
		}
	})
	t.Run("无历史或无冒号不命中", func(t *testing.T) {
		if _, hit := sameTagBump("h/d/a:v1", ""); hit {
			t.Fatal("无历史不应命中")
		}
		if _, hit := sameTagBump("novcolon", "novcolon"); hit {
			t.Fatal("无 tag 段不应命中")
		}
	})
}
