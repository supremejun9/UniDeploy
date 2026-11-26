package service

import (
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/pkg/rt"
)

func TestArgoStatusCacheSingleflightAndStale(t *testing.T) {
	// 生产构造：stale 保留期固定 30s（抖动窗口内详情页不暴露回源错误）
	if c := newArgoStatusCache(4 * time.Second); c.staleTTL != 30*time.Second {
		t.Fatalf("默认 staleTTL 应为 30s，实际 %v", c.staleTTL)
	}

	// 短 TTL 构造：50ms TTL + 150ms stale 保留期，压缩测试等待
	newCache := func() *argoStatusCache {
		return &argoStatusCache{
			ttl:      50 * time.Millisecond,
			staleTTL: 150 * time.Millisecond,
			entries:  map[string]argoStatusEntry{},
		}
	}
	fetchSnap := func() *argoStatusSnapshot {
		return &argoStatusSnapshot{live: &ArgoCDLiveStatus{Health: "Healthy", Sync: "Synced"}}
	}

	t.Run("TTL 内并发读取只回源一次", func(t *testing.T) {
		c := newCache()
		var calls int32
		fetch := func() (*argoStatusSnapshot, error) {
			atomic.AddInt32(&calls, 1)
			time.Sleep(20 * time.Millisecond) // 制造并发窗口
			return fetchSnap(), nil
		}
		const n = 5
		results := make([]*argoStatusSnapshot, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				results[i], errs[i] = c.get("env1|app1", fetch)
			}(i)
		}
		wg.Wait()
		if got := atomic.LoadInt32(&calls); got != 1 {
			t.Fatalf("singleflight 应合并并发回源，fetch 计数应为 1，实际 %d", got)
		}
		for i := range errs {
			if errs[i] != nil {
				t.Fatalf("第 %d 次读取不应出错: %v", i, errs[i])
			}
			if results[i] != results[0] {
				t.Fatalf("所有读取应返回同一快照，第 %d 次指针不同", i)
			}
		}
	})

	t.Run("过期后回源失败时 stale 保留期内返回旧值", func(t *testing.T) {
		c := newCache()
		if _, err := c.get("env1|app1", func() (*argoStatusSnapshot, error) { return fetchSnap(), nil }); err != nil {
			t.Fatalf("首次回源不应失败: %v", err)
		}
		time.Sleep(60 * time.Millisecond) // 已过期，仍在 stale 窗口（ttl 50ms + staleTTL 150ms = 200ms）内
		snap, err := c.get("env1|app1", func() (*argoStatusSnapshot, error) {
			return nil, rt.Mark(errors.New("argocd down"))
		})
		if err != nil {
			t.Fatalf("stale 保留期内回源失败应返回旧值而非错误: %v", err)
		}
		if snap == nil || snap.live == nil || snap.live.Health != "Healthy" {
			t.Fatalf("stale 保留期内应返回上次成功快照，实际 %+v", snap)
		}
	})

	t.Run("stale 保留期也过后透传错误", func(t *testing.T) {
		c := newCache()
		if _, err := c.get("env1|app1", func() (*argoStatusSnapshot, error) { return fetchSnap(), nil }); err != nil {
			t.Fatalf("首次回源不应失败: %v", err)
		}
		time.Sleep(210 * time.Millisecond) // 超过 ttl+staleTTL（200ms）
		snap, err := c.get("env1|app1", func() (*argoStatusSnapshot, error) {
			return nil, rt.Mark(errors.New("argocd down"))
		})
		if err == nil {
			t.Fatal("stale 保留期过后应透传回源错误")
		}
		if snap != nil {
			t.Fatalf("透传错误时不应返回快照，实际 %+v", snap)
		}
	})

	t.Run("归属变化不回退旧值且清除快照", func(t *testing.T) {
		c := newCache()
		const key = "env1|app1"
		if _, err := c.get(key, func() (*argoStatusSnapshot, error) { return fetchSnap(), nil }); err != nil {
			t.Fatal(err)
		}
		entry := c.entries[key]
		entry.expires = time.Time{}
		c.entries[key] = entry
		snap, err := c.get(key, func() (*argoStatusSnapshot, error) { return nil, errDeploymentTargetDrift })
		if snap != nil || !errors.Is(err, errDeploymentTargetDrift) {
			t.Fatalf("归属变化不得返回旧快照: snap=%+v err=%v", snap, err)
		}
		if snap, err := c.get(key, func() (*argoStatusSnapshot, error) {
			return nil, rt.Mark(errors.New("argocd down"))
		}); snap != nil || err == nil {
			t.Fatalf("已失效快照不得被后续故障复用: snap=%+v err=%v", snap, err)
		}
	})

	t.Run("512 键上限整体清空", func(t *testing.T) {
		c := newCache()
		okFetch := func() (*argoStatusSnapshot, error) { return fetchSnap(), nil }
		for i := 0; i < 512; i++ {
			if _, err := c.get("env|"+strconv.Itoa(i), okFetch); err != nil {
				t.Fatalf("写入键 %d 失败: %v", i, err)
			}
		}
		if len(c.entries) != 512 {
			t.Fatalf("应保留 512 个键，实际 %d", len(c.entries))
		}
		if _, err := c.get("env|overflow", okFetch); err != nil {
			t.Fatalf("第 513 个键回源失败: %v", err)
		}
		if len(c.entries) != 1 {
			t.Fatalf("超限应整体清空后仅保留新键，实际 %d", len(c.entries))
		}
	})
}
