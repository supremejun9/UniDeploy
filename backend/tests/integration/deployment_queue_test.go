package integration

// 批次 3.5（spec 3.5）部署全局并发上限 + 排队位次集成测试：
// SetMaxInflight(2) 下并发 4 个受理全部即时返回 pending（超限受理排队而非拒绝），
// 恰好 2 条进入执行（started_at 非空）、2 条排队（started_at 为空）；
// 排队记录按受理序装配跨应用全局位次 1、2；放行最先执行的部署后
// 位次 1 的记录 FIFO 接替；全部放行后 4 个收敛 success。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// queueGate 每应用一把阻塞闸门：ensure（POST 创建 ArgoCD Application）请求
// 到达即登记全局到达序并挂起，release 后才写响应；GET 状态类请求不经过闸门。
// open 置位（releaseAll）后到达的请求直接通过——接替记录的 ensure 到达
// 晚于 started_at 落库，等待-放行无法靠时序对齐
type queueGate struct {
	mu    sync.Mutex
	order []string
	chans map[string]chan struct{}
	open  bool
}

func newQueueGate() *queueGate {
	return &queueGate{chans: map[string]chan struct{}{}}
}

func (g *queueGate) arrive(name string) <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.order = append(g.order, name)
	if g.open {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	if _, ok := g.chans[name]; !ok {
		g.chans[name] = make(chan struct{})
	}
	return g.chans[name]
}

func (g *queueGate) release(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ch, ok := g.chans[name]; ok {
		close(ch)
		delete(g.chans, name)
	}
}

func (g *queueGate) releaseAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open = true
	for name, ch := range g.chans {
		close(ch)
		delete(g.chans, name)
	}
}

func (g *queueGate) arrivedOrder() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.order...)
}

// startBlockingFakeArgoCD ensure 创建请求按应用名阻塞在各自闸门；其余请求
// 立即返回（创建后 GET Healthy/Synced 供状态轮询收敛 success）
func startBlockingFakeArgoCD(t *testing.T, gate *queueGate) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		<-gate.arrive(body.Metadata.Name)
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metadata":{"name":"fake"},"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"}}}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// waitStartedAt 轮询等待记录进入执行（started_at 非空）
func waitStartedAt(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var rec model.DeploymentRecord
		if err := testDB.Where("id = ?", id).First(&rec).Error; err != nil {
			t.Fatalf("查询部署记录失败: %v", err)
		}
		if rec.StartedAt != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("10 秒内记录 %s 未进入执行（started_at 仍为空）", id)
}

func TestDeploymentGlobalQueue(t *testing.T) {
	// 共享测试库清场：位次按全表 pending+started_at IS NULL 计算，
	// 其他用例遗留的在途记录会使位次偏移
	sweepInFlightRecords(t)
	gate := newQueueGate()
	argoSrv := startBlockingFakeArgoCD(t, gate)

	var deploySvc *service.DeploymentService
	server := newTestServer(t, withDeploySvcHook(func(s *service.DeploymentService) { deploySvc = s }))
	deploySvc.SetMaxInflight(2)

	appIDs := make([]string, 4)
	envIDs := make([]string, 4)
	for i := 0; i < 4; i++ {
		appIDs[i], envIDs[i] = createAppAndEnv(t, server,
			fmt.Sprintf("queue-svc-%d", i), fmt.Sprintf("staging-queue-%d", i), argoSrv.URL)
	}

	// 并发 4 个受理（不同 app+env 组合避开在途互斥索引）：
	// 执行槽位只有 2 个，第 3、4 个应排队而非被拒
	type accepted struct {
		id   string
		code int
		body string
	}
	results := make([]accepted, 4)
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
				"application_id": appIDs[i],
				"environment_id": envIDs[i],
				"image_tag":      "v1.0.0",
			})
			var env apiEnvelope
			_ = json.Unmarshal(w.Body.Bytes(), &env)
			var rec struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(env.Data, &rec)
			results[i] = accepted{id: rec.ID, code: w.Code, body: w.Body.String()}
		}(i)
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("4 个受理应在 500ms 内全部返回，实际 %s", elapsed)
	}
	ids := make([]string, 4)
	for i, r := range results {
		if r.code != http.StatusCreated {
			t.Fatalf("受理 %d 应返回 201，实际 %d，响应: %s", i, r.code, r.body)
		}
		ids[i] = r.id
		cleanupDeploymentRecord(t, r.id)
	}

	// 稳定态：恰好 2 条进入执行（started_at 非空），其余 2 条排队
	deadline := time.Now().Add(10 * time.Second)
	var started int64
	for time.Now().Before(deadline) {
		if err := testDB.Model(&model.DeploymentRecord{}).
			Where("id IN ? AND started_at IS NOT NULL", ids).Count(&started).Error; err != nil {
			t.Fatalf("统计执行中记录失败: %v", err)
		}
		if started == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if started != 2 {
		t.Fatalf("应恰好 2 条进入执行，实际 %d", started)
	}
	var recs []model.DeploymentRecord
	if err := testDB.Where("id IN ?", ids).Order("created_at ASC").Find(&recs).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if len(recs) != 4 {
		t.Fatalf("应查到 4 条受理记录，实际 %d", len(recs))
	}
	for i, rec := range recs[:2] {
		if rec.StartedAt == nil {
			t.Fatalf("受理序第 %d 位应已进入执行（started_at 非空）", i+1)
		}
	}
	for i, rec := range recs[2:] {
		if rec.StartedAt != nil {
			t.Fatalf("受理序第 %d 位应仍在排队（started_at 为空）", i+3)
		}
	}

	// 排队位次：全局 FIFO 序（跨应用），受理序第 3、4 位即位次 1、2
	deployRepo := repository.NewDeploymentRepository(testDB)
	positions, err := deployRepo.QueuePositions(context.Background())
	if err != nil {
		t.Fatalf("查询排队位次失败: %v", err)
	}
	if got := positions[recs[2].ID]; got != 1 {
		t.Fatalf("受理序第 3 位排队位次应为 1，实际 %d", got)
	}
	if got := positions[recs[3].ID]; got != 2 {
		t.Fatalf("受理序第 4 位排队位次应为 2，实际 %d", got)
	}
	// 列表装配：List 为排队记录装配同一全局位次（member JOIN 场景位次仍为全局序）
	listed, err := deployRepo.List(context.Background(), repository.DeploymentListFilter{
		ApplicationID: recs[2].ApplicationID, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("列表查询失败: %v", err)
	}
	if len(listed.Items) != 1 || listed.Items[0].QueuePosition != 1 {
		t.Fatalf("List 应为排队记录装配位次 1，实际 items=%d position=%d",
			len(listed.Items), listed.Items[0].QueuePosition)
	}

	// FIFO 接替：放行最先到达 ensure 的部署，位次 1（受理序第 3 位）先接替执行
	order := gate.arrivedOrder()
	if len(order) != 2 {
		t.Fatalf("应恰好 2 个 ensure 请求阻塞，实际 %d（%v）", len(order), order)
	}
	gate.release(order[0])
	waitStartedAt(t, recs[2].ID)

	// 放行全部闸门：4 个部署依次完成 ensure 并经轮询收敛 success
	gate.releaseAll()
	for _, rec := range recs {
		waitDeploymentConverged(t, rec.ID, model.DeploymentStatusSuccess)
	}
}
