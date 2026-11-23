package executors

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
)

func TestReserveBuildImageConcurrentAndRecovery(t *testing.T) {
	db := approvalTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	repoA, repoB := repository.NewPipelineRepository(db), repository.NewPipelineRepository(db)
	create := func(row any) {
		t.Helper()
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	image := "registry.example.test:8443/team/buildkit-reservation-" + uuid.NewString()[:8]
	type target struct {
		run, node string
		lease     pipeline.RunLease
	}
	seed := func() target {
		app := &model.Application{Name: "buildkit-reservation-" + uuid.NewString()[:8], GitRepo: "https://git.example.test/app", CreatedBy: "test"}
		create(app)
		pl := &model.Pipeline{ApplicationID: app.ID, Provider: model.PipelineProviderDAG}
		create(pl)
		def := &model.PipelineNode{PipelineID: pl.ID, NodeName: "build", NodeType: model.NodeTypeBuildKit}
		create(def)
		run := &model.PipelineRun{PipelineID: pl.ID, Provider: model.PipelineProviderDAG, Status: model.PipelineRunStatusRunning}
		create(run)
		node := &model.PipelineRunNode{RunID: run.ID, NodeID: def.ID, NodeName: def.NodeName, NodeType: def.NodeType, Status: model.NodeStatusRunning}
		create(node)
		lease, err := repoA.ClaimRun(ctx, uuid.MustParse(run.ID), "worker", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return target{run.ID, node.ID, lease}
	}
	a, b := seed(), seed()
	base := image + ":v1"
	create(&model.BuildImageReservation{ImageRef: base + "-2"})

	type result struct {
		ref string
		err error
	}
	ready := make(chan struct{})
	allocate := func(repo *repository.PipelineRepository, entry target) <-chan result {
		done := make(chan result, 1)
		go func() {
			<-ready
			ref, err := repo.ReserveBuildImage(ctx, entry.run, entry.node, 0, entry.lease, base)
			done <- result{ref, err}
		}()
		return done
	}
	first, second := allocate(repoA, a), allocate(repoB, b)
	close(ready)
	ra, rb := <-first, <-second
	if ra.err != nil || rb.err != nil {
		t.Fatalf("并发预留失败：%v / %v", ra.err, rb.err)
	}
	switch [2]string{ra.ref, rb.ref} {
	case [2]string{base, base + "-3"}, [2]string{base + "-3", base}:
	default:
		t.Fatalf("标签冲突或覆盖历史制品：%q / %q", ra.ref, rb.ref)
	}
	if err := db.Model(&model.PipelineRun{}).Where("id = ?", a.run).Update("lease_expires_at", time.Now().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	newLease, err := repoB.ClaimRun(ctx, uuid.MustParse(a.run), "new-worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repoA.ReserveBuildImage(ctx, a.run, a.node, 0, a.lease, base); !errors.Is(err, pipeline.ErrLeaseLost) {
		t.Fatalf("失租的旧执行者仍能预留：%v", err)
	}
	if got, err := repoB.ReserveBuildImage(ctx, a.run, a.node, 0, newLease, base); err != nil || got != ra.ref {
		t.Fatalf("同代恢复未复用镜像引用：%q %v", got, err)
	}
	if err := db.Model(&model.PipelineRunNode{}).Where("id = ?", a.node).Update("attempt", 1).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := repoB.ReserveBuildImage(ctx, a.run, a.node, 1, newLease, base); err != nil || got != base+"-4" {
		t.Fatalf("重试未保留此前占号：%q %v", got, err)
	}

	long := image + ":" + strings.Repeat("v", 128)
	for i, entry := range []target{seed(), seed()} {
		want := long
		if i == 1 {
			want = long[:len(long)-2] + "-2"
		}
		if got, err := repoA.ReserveBuildImage(ctx, entry.run, entry.node, 0, entry.lease, long); err != nil || got != want {
			t.Fatalf("长标签长度不符：%q %v", got, err)
		}
	}
}
