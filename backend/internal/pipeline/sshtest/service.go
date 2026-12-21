package sshtest

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline/executors"
	"github.com/unideploy/unideploy/pkg/errx"
)

// 探测限流：单副本内存按操作人固定窗口计数（编辑器点测频率远低于此，
// 防止循环调用批量拉起集群内探测 Job）
const (
	probeRateLimit  = 10
	probeRateWindow = time.Minute
)

type probeLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func newProbeLimiter() *probeLimiter {
	return &probeLimiter{hits: map[string][]time.Time{}}
}

func (l *probeLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-probeRateWindow)
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= probeRateLimit {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	return true
}

// SSHTestRequest 连通性测试请求：ssh_deploy 节点配置原文（host/port/username/
// auth_type/password|private_key/known_hosts）
type SSHTestRequest struct {
	Config model.JSONMap `json:"config"`
}

// Service ssh_deploy 节点连通性测试：集群内拉起一次性 alpine 探测
// Job（与部署同源安全白名单），连接目标机仅执行 echo 探针，结束后清理资源。
// 平台后端不直连用户内网机器，探测必须经 K8s Job 与部署链路同构
type Service struct {
	client       *native.Client
	image        string
	pollInterval time.Duration
	limiter      *probeLimiter
}

func NewService(client *native.Client, image string) *Service {
	return &Service{client: client, image: image, pollInterval: 2 * time.Second, limiter: newProbeLimiter()}
}

// Test 同步执行一次连通性探测：成功返回 nil，失败返回含原因的可读错误。
// caller 为发起用户 ID（独立限流桶）
func (s *Service) Test(ctx context.Context, caller string, req SSHTestRequest) error {
	if s.limiter != nil && !s.limiter.allow(caller, time.Now()) {
		return errx.TooManyRequests("连接测试过于频繁，请稍后再试")
	}
	name := fmt.Sprintf("ssh-probe-%s", strings.ReplaceAll(uuid.NewString(), "-", "")[:12])
	job, secret, err := executors.SSHProbeResources(name, s.client.Namespace(), s.image, req.Config)
	if err != nil {
		return errx.Validation(err.Error())
	}

	if err := s.client.CreateSecret(ctx, secret); err != nil {
		return errx.Internal(fmt.Sprintf("创建探测凭证失败: %v", err))
	}
	if err := s.client.CreateJob(ctx, job); err != nil {
		s.cleanupProbe(ctx, name)
		return errx.Internal(fmt.Sprintf("创建探测 Job 失败: %v", err))
	}
	_ = s.client.AttachJobOwner(ctx, name, name)
	defer s.cleanupProbe(ctx, name)

	deadline := time.Now().Add(time.Duration(*job.Spec.ActiveDeadlineSeconds) * time.Second)
	for {
		select {
		case <-ctx.Done():
			return errx.Internal("连接测试超时，请确认目标机地址与端口后重试")
		default:
		}
		current, err := s.client.GetJob(ctx, name)
		if err == nil {
			switch {
			case current.Status.Succeeded > 0:
				return nil
			case current.Status.Failed > 0:
				return errx.Internal(fmt.Sprintf("连接测试失败: %s", probeFailureReason(current)))
			}
		}
		if time.Now().After(deadline) {
			return errx.Internal("连接测试超时，请确认目标机地址与端口后重试")
		}
		select {
		case <-ctx.Done():
			return errx.Internal("连接测试超时，请确认目标机地址与端口后重试")
		case <-time.After(s.pollInterval):
		}
	}
}

// probeFailureReason 从 Job 条件中提取人类可读失败原因
func probeFailureReason(job *batchv1.Job) string {
	for _, c := range job.Status.Conditions {
		if c.Message != "" {
			return c.Message
		}
	}
	return "目标机连接失败（认证被拒或端口不可达）"
}

// cleanupProbe 探测结束后的资源回收：NotFound 视为成功，删除失败不影响主结论
func (s *Service) cleanupProbe(ctx context.Context, name string) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = s.client.DeleteJob(cleanupCtx, name, metav1.DeletePropagationBackground)
	_ = s.client.DeleteSecret(cleanupCtx, name)
}
