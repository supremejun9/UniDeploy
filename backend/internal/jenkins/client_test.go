package jenkins

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockBuild struct {
	number   int
	building bool
	result   string
	log      string
}

func (b *mockBuild) apiJSON() string {
	result := "null"
	if !b.building && b.result != "" {
		result = `"` + b.result + `"`
	}
	return `{"number": ` + strconv.Itoa(b.number) + `, "building": ` + strconv.FormatBool(b.building) + `, "result": ` + result + `}`
}

type mockJenkinsState struct {
	mu           sync.Mutex
	serverURL    string
	builds       map[int]*mockBuild
	queues       map[int]bool
	queueNumbers map[int]int
	queueCounter int
}

func newMockJenkins(t *testing.T) (*httptest.Server, *mockJenkinsState) {
	t.Helper()
	st := &mockJenkinsState{
		builds:       map[int]*mockBuild{},
		queues:       map[int]bool{},
		queueNumbers: map[int]int{},
		queueCounter: 100,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/job/demo/buildWithParameters", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Basic dXNlcjp0b2tlbg==" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		st.mu.Lock()
		st.queueCounter++
		queueID := st.queueCounter
		st.queues[queueID] = true
		number := st.queueNumbers[queueID]
		st.mu.Unlock()
		w.Header().Set("Location", st.serverURL+"/queue/item/"+strconv.Itoa(queueID)+"/")
		w.WriteHeader(http.StatusCreated)
		// 队列在 100ms 后分配构建号，覆盖“等待队列解析”路径
		go func() {
			time.Sleep(100 * time.Millisecond)
			st.mu.Lock()
			delete(st.queues, queueID)
			if number == 0 {
				number = queueID - 100
			}
			st.queueNumbers[queueID] = number
			st.builds[number] = &mockBuild{number: number, building: true}
			st.mu.Unlock()
		}()
	})
	mux.HandleFunc("/queue/item/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/queue/item/")
		id, err := strconv.Atoi(strings.Split(rest, "/")[0])
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		st.mu.Lock()
		resolved := !st.queues[id]
		number := st.queueNumbers[id]
		st.mu.Unlock()
		if !resolved {
			_, _ = w.Write([]byte(`{"executable": null}`))
			return
		}
		_, _ = w.Write([]byte(`{"executable": {"number": ` + strconv.Itoa(number) + `}}`))
	})
	mux.HandleFunc("/job/demo/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/job/demo/")
		parts := strings.Split(rest, "/")
		if len(parts) < 2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		id, err := strconv.Atoi(parts[0])
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		action := strings.Join(parts[1:], "/")
		st.mu.Lock()
		build, ok := st.builds[id]
		st.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch action {
		case "api/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(build.apiJSON()))
		case "consoleText":
			_, _ = w.Write([]byte(build.log))
		case "logText/progressiveText":
			start := 0
			if v := r.URL.Query().Get("start"); v != "" {
				start, _ = strconv.Atoi(v)
			}
			if start > len(build.log) {
				start = len(build.log)
			}
			w.Header().Set("X-Text-Size", strconv.Itoa(len(build.log)))
			_, _ = w.Write([]byte(build.log[start:]))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	mux.HandleFunc("/job/missing/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	server := httptest.NewServer(mux)
	st.serverURL = server.URL
	t.Cleanup(server.Close)
	return server, st
}

func TestJenkinsClientBuildJobResolvesQueue(t *testing.T) {
	server, _ := newMockJenkins(t)
	client := NewClient(server.URL, "user", "token")
	client.queueWaitTimeout = 5 * time.Second

	buildID, err := client.BuildJob(context.Background(), "demo", map[string]string{"BRANCH": "main"})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if buildID != 1 {
		t.Fatalf("应解析出构建号 1，实际 %d", buildID)
	}
}

func TestJenkinsClientBuildJobUnauthorized(t *testing.T) {
	server, _ := newMockJenkins(t)
	client := NewClient(server.URL, "wrong", "creds")
	_, err := client.BuildJob(context.Background(), "demo", map[string]string{"BRANCH": "main"})
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("期望 ErrUnauthorized，实际 %v", err)
	}
	var terr *TriggerError
	if !errors.As(err, &terr) || terr.Category != CategoryAuth || terr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("401 应带结构化详情，实际 %#v", terr)
	}
}

func TestJenkinsClientBuildJobMissingJob(t *testing.T) {
	server, _ := newMockJenkins(t)
	client := NewClient(server.URL, "user", "token")
	_, err := client.BuildJob(context.Background(), "missing", map[string]string{"BRANCH": "main"})
	if !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("期望 ErrJobNotFound，实际 %v", err)
	}
	var terr *TriggerError
	if !errors.As(err, &terr) || terr.Category != CategoryNotFound {
		t.Fatalf("404 应带结构化详情，实际 %#v", terr)
	}
}

func TestJenkinsClientGetBuildStatus(t *testing.T) {
	server, st := newMockJenkins(t)
	client := NewClient(server.URL, "user", "token")
	ctx := context.Background()

	st.mu.Lock()
	st.builds[1] = &mockBuild{number: 1, building: true}
	st.builds[2] = &mockBuild{number: 2, result: "SUCCESS"}
	st.builds[3] = &mockBuild{number: 3, result: "FAILURE"}
	st.builds[4] = &mockBuild{number: 4, result: "ABORTED"}
	st.builds[5] = &mockBuild{number: 5, result: "UNSTABLE"}
	st.mu.Unlock()

	cases := map[int]string{
		1: StatusRunning,
		2: StatusSuccess,
		3: StatusFailure,
		4: StatusAborted,
		5: StatusFailure,
	}
	for id, want := range cases {
		got, err := client.GetBuildStatus(ctx, "demo", id)
		if err != nil {
			t.Fatalf("status %d: %v", id, err)
		}
		if got != want {
			t.Fatalf("build %d 状态 = %s，期望 %s", id, got, want)
		}
	}

	if got, err := client.GetBuildStatus(ctx, "demo", 999); err != nil || got != StatusQueued {
		t.Fatalf("缺失构建应为 QUEUED，实际 %s %v", got, err)
	}
}

func TestJenkinsClientGetBuildLogAndIncremental(t *testing.T) {
	server, st := newMockJenkins(t)
	client := NewClient(server.URL, "user", "token")
	ctx := context.Background()

	st.mu.Lock()
	st.builds[7] = &mockBuild{number: 7, result: "SUCCESS", log: "line1\nline2\nline3\n"}
	st.mu.Unlock()

	log, err := client.GetBuildLog(ctx, "demo", 7)
	if err != nil {
		t.Fatalf("log: %v", err)
	}
	if log != "line1\nline2\nline3\n" {
		t.Fatalf("全量日志不匹配: %q", log)
	}

	lines, next, err := client.GetBuildConsoleOutput(ctx, "demo", 7, 0)
	if err != nil {
		t.Fatalf("incremental: %v", err)
	}
	if len(lines) != 3 || lines[0] != "line1" || lines[2] != "line3" {
		t.Fatalf("增量行不匹配: %v", lines)
	}
	if next != len("line1\nline2\nline3\n") {
		t.Fatalf("next offset 不匹配: %d", next)
	}

	lines, _, err = client.GetBuildConsoleOutput(ctx, "demo", 7, next)
	if err != nil {
		t.Fatalf("incremental 2: %v", err)
	}
	if len(lines) != 0 {
		t.Fatalf("无新增内容时应返回空: %v", lines)
	}
}

func TestJenkinsClientNotConfigured(t *testing.T) {
	client := NewClient("", "", "")
	if client.Configured() {
		t.Fatal("空 URL 应视为未配置")
	}
	if _, err := client.BuildJob(context.Background(), "demo", nil); err == nil {
		t.Fatal("未配置时触发构建应报错")
	}
}

// SubmitBuild 只提交不等待：POST 201 后立即返回 queue URL（<100ms），
// 即使 queue api/json 迟迟不给 executable；ResolveQueue 对该 URL 解析出构建号
func TestSubmitBuildReturnsQueueURLImmediately(t *testing.T) {
	var queueHits int32
	mux := http.NewServeMux()
	mux.HandleFunc("/job/slow/buildWithParameters", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/queue/item/1/")
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/queue/item/1/api/json", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&queueHits, 1)
		time.Sleep(500 * time.Millisecond)
		_, _ = w.Write([]byte(`{"executable": {"number": 42}}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := NewClient(server.URL, "user", "token")
	start := time.Now()
	queueURL, err := client.SubmitBuild(context.Background(), "slow", map[string]string{"BRANCH": "main"})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if !strings.Contains(queueURL, "/queue/item/1/") {
		t.Fatalf("应返回 queue URL，实际 %q", queueURL)
	}
	if elapsed >= 100*time.Millisecond {
		t.Fatalf("SubmitBuild 应立即返回（<100ms），实际 %v", elapsed)
	}

	buildID, err := client.ResolveQueue(context.Background(), queueURL)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if buildID != 42 {
		t.Fatalf("应解析出构建号 42，实际 %d", buildID)
	}
	// 首次轮询即返回 executable=42，应停止轮询（恰好 1 次请求）
	if got := atomic.LoadInt32(&queueHits); got != 1 {
		t.Fatalf("ResolveQueue 应恰好请求 1 次 queue api/json，实际 %d", got)
	}
}
