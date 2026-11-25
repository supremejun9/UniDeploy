package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline/sshtest"
)

func newSSHTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("get", "jobs", func(action clienttesting.Action) (bool, runtime.Object, error) {
		job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "any", Namespace: "test"}}
		job.Status.Succeeded = 1
		return true, job, nil
	})
	h := NewPipelineSSHHandler(sshtest.NewService(native.NewClientWithClientset("test", cs), "registry.example.test/tasks/alpine:test"))
	r := gin.New()
	r.POST("/api/v1/pipelines/ssh/test", h.TestConnection)
	return httptest.NewServer(r)
}

func postSSHTest(t *testing.T, srv *httptest.Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/pipelines/ssh/test", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(w, req)
	return w
}

func TestPipelineSSHHandlerTestConnection(t *testing.T) {
	srv := newSSHTestServer(t)
	t.Cleanup(srv.Close)

	t.Run("连通成功返回 success envelope", func(t *testing.T) {
		w := postSSHTest(t, srv, `{"config":{"host":"192.168.1.10","port":"22","username":"deployer","auth_type":"password","password":"s3cret"}}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
		var envelope struct {
			Code int `json:"code"`
			Data struct {
				Success bool `json:"success"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if envelope.Code != 0 || !envelope.Data.Success {
			t.Fatalf("envelope = %s", w.Body.String())
		}
	})

	t.Run("配置非法返回 400 与可读错误", func(t *testing.T) {
		w := postSSHTest(t, srv, `{"config":{"host":"192.168.1.10"}}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "username") {
			t.Fatalf("error should mention missing field: %s", w.Body.String())
		}
		w = postSSHTest(t, srv, `{"config":{"host":"bad host","username":"u1","auth_type":"password","password":"x"}}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "host") {
			t.Fatalf("bad host must be rejected: %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("请求体缺失返回 400", func(t *testing.T) {
		w := postSSHTest(t, srv, `{}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
		}
	})
}
