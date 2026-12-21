package service

import (
	"context"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/gitops"
)

type fakeLeaseLocker struct {
	lost     chan struct{}
	released chan struct{}
}

func (f *fakeLeaseLocker) Lock(context.Context, string) (func(), error) {
	return func() {}, nil
}

func (f *fakeLeaseLocker) Acquire(context.Context, string) (gitops.Lease, error) {
	return &fakeLease{lost: f.lost, released: f.released}, nil
}

type fakeLease struct {
	lost     chan struct{}
	released chan struct{}
}

func (l *fakeLease) Lost() <-chan struct{} { return l.lost }
func (l *fakeLease) Release() {
	if l.released != nil {
		close(l.released)
	}
}

// values 写入经 lockGitOpsRepo 优先走 LeaseLocker：续租丢失立即取消 lockCtx，
// release 关闭并释放租约（幂等）
func TestLockGitOpsRepoUsesLeaseAndCancelsOnLost(t *testing.T) {
	locker := &fakeLeaseLocker{lost: make(chan struct{}), released: make(chan struct{})}
	lockCtx, release, err := lockGitOpsRepo(context.Background(), locker, "https://git.example/t/r.git")
	if err != nil {
		t.Fatalf("加锁应成功: %v", err)
	}
	close(locker.lost)
	select {
	case <-lockCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("租约丢失后 lockCtx 应被取消")
	}
	release()
	select {
	case <-locker.released:
	case <-time.After(time.Second):
		t.Fatal("release 应释放租约")
	}
	release() // 幂等
}
