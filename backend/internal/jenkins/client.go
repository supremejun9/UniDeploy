// Package jenkins 封装 Jenkins REST API：触发构建、查询状态、拉取日志（全量/增量）。
// 认证使用用户名 + API Token 的 Basic Auth。
package jenkins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/unideploy/unideploy/internal/netguard"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/pkg/rt"
)

var (
	ErrJobNotFound   = errors.New("jenkins job not found")
	ErrBuildNotFound = errors.New("jenkins build not found")
	ErrUnauthorized  = errors.New("jenkins authentication failed")
	ErrNotConfigured = errors.New("jenkins is not configured")
	ErrQueueTimeout  = errors.New("jenkins build queued too long, build number unresolved")
)

// 客户端暴露的构建状态（大写）：QUEUED / RUNNING / SUCCESS / FAILURE / ABORTED
const (
	StatusQueued  = "QUEUED"
	StatusRunning = "RUNNING"
	StatusSuccess = "SUCCESS"
	StatusFailure = "FAILURE"
	StatusAborted = "ABORTED"
)

type Client struct {
	// mu 保护连接配置，支持系统设置保存后在线热更新
	mu       sync.RWMutex
	baseURL  string
	username string
	apiToken string
	http     *http.Client

	// BuildJob 触发后解析队列所等待的最长时间
	queueWaitTimeout time.Duration
}

func NewClient(baseURL string, username string, apiToken string) *Client {
	return &Client{
		baseURL:          strings.TrimSuffix(strings.TrimSpace(baseURL), "/"),
		username:         username,
		apiToken:         apiToken,
		http:             netguard.NewInfraClient(30 * time.Second),
		queueWaitTimeout: 10 * time.Second,
	}
}

type connConfig struct {
	baseURL  string
	username string
	apiToken string
}

// snapshot 读取当前连接配置（热更新安全）
func (c *Client) snapshot() connConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return connConfig{baseURL: c.baseURL, username: c.username, apiToken: c.apiToken}
}

// Update 热更新连接配置（系统设置保存后调用，无需重启）
func (c *Client) Update(baseURL string, username string, apiToken string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.baseURL = strings.TrimSuffix(strings.TrimSpace(baseURL), "/")
	c.username = username
	c.apiToken = apiToken
}

func (c *Client) Configured() bool {
	return c.snapshot().baseURL != ""
}

// Ping 验证 Jenkins 连接与认证：GET /api/json，认证失败返回 ErrUnauthorized
func (c *Client) Ping(ctx context.Context) error {
	_, _, err := c.do(ctx, http.MethodGet, "/api/json?tree=mode", nil)
	if err != nil {
		if errors.Is(err, ErrNotConfigured) {
			return err
		}
		if errors.Is(err, ErrUnauthorized) {
			return ErrUnauthorized
		}
		return fmt.Errorf("jenkins 连接失败: %w", err)
	}
	return nil
}

// jobPath 将 job 名转换为 REST 路径，支持文件夹路径（如 "team/user-service" → /job/team/job/user-service）
func jobPath(jobName string) string {
	segments := strings.Split(strings.Trim(jobName, "/"), "/")
	var sb strings.Builder
	for _, seg := range segments {
		if seg == "" {
			continue
		}
		sb.WriteString("/job/")
		sb.WriteString(url.PathEscape(seg))
	}
	return sb.String()
}

func (c *Client) do(ctx context.Context, method string, path string, out any) (int, []byte, error) {
	var code int
	var body []byte
	// 仅 GET 查询走此方法：网络抖动/临时性 5xx 带退避重试
	start := time.Now()
	err := rt.Do(ctx, 3, 200*time.Millisecond, func() error {
		var e error
		code, body, e = c.doOnce(ctx, method, path, out)
		return e
	})
	metrics.ObserveExternalCall("jenkins", time.Since(start).Seconds(), err != nil)
	return code, body, err
}

func (c *Client) doOnce(ctx context.Context, method string, path string, out any) (int, []byte, error) {
	cfg := c.snapshot()
	if cfg.baseURL == "" {
		return 0, nil, ErrNotConfigured
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.baseURL+path, nil)
	if err != nil {
		return 0, nil, err
	}
	if cfg.username != "" || cfg.apiToken != "" {
		req.SetBasicAuth(cfg.username, cfg.apiToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if rt.RetryableTransport(err) {
			return 0, nil, rt.Mark(fmt.Errorf("jenkins api 调用失败: %w", err))
		}
		return 0, nil, fmt.Errorf("jenkins api 调用失败: %w", err)
	}
	defer resp.Body.Close()
	if rt.RetryableStatus(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		return resp.StatusCode, nil, rt.Mark(fmt.Errorf("jenkins api %s: HTTP %d", path, resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out != nil && len(body) > 0 {
			if err := json.Unmarshal(body, out); err != nil {
				return resp.StatusCode, body, fmt.Errorf("解析 Jenkins 响应失败: %w", err)
			}
		}
		return resp.StatusCode, body, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return resp.StatusCode, body, ErrUnauthorized
	case http.StatusNotFound:
		return resp.StatusCode, body, ErrBuildNotFound
	default:
		return resp.StatusCode, body, fmt.Errorf("jenkins api %s %s: HTTP %d: %s", method, path, resp.StatusCode, truncate(string(body), 256))
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// SubmitBuild 提交构建并立即返回队列 URL（批次 3.3 快返回）：
// 不等待 queue→executable 解析，构建号由后台 ResolveQueue 或轮询 GetLastBuild 兜底回填；
// Jenkins 未返回 Location 头时返回 ("", nil)（调用方保持轮询兜底路径）
func (c *Client) SubmitBuild(ctx context.Context, jobName string, parameters map[string]string) (string, error) {
	hasParams := len(parameters) > 0
	var body io.Reader
	if hasParams {
		form := url.Values{}
		for k, v := range parameters {
			form.Set(k, v)
		}
		body = strings.NewReader(form.Encode())
	}
	cfg := c.snapshot()
	if cfg.baseURL == "" {
		return "", ErrNotConfigured
	}
	path := jobPath(jobName)
	if hasParams {
		path += "/buildWithParameters"
	} else {
		path += "/build"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.baseURL+path, body)
	if err != nil {
		return "", err
	}
	if hasParams {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cfg.username != "" || cfg.apiToken != "" {
		req.SetBasicAuth(cfg.username, cfg.apiToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// 网络层失败：摘要取底层错误文本（已脱敏），原因来源为平台推断
		return "", newTriggerError(0, http.MethodPost, path, "", nil, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		// 保留 Jenkins 返回的具体错误正文（脱敏、限量），不再只留状态码
		errBody, truncated := readErrorBody(resp)
		terr := newTriggerError(resp.StatusCode, http.MethodPost, path, resp.Header.Get("Content-Type"), errBody, sentinelByStatus(resp.StatusCode))
		terr.Truncated = truncated || terr.Truncated
		return "", terr
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Header.Get("Location"), nil
}

// BuildJob 触发一次参数化构建，返回构建号（兼容组合：提交 + 等待解析构建号）。
// Jenkins 触发后进入队列，Location 头携带队列地址；客户端会等待队列分配构建号（最长约 10s），
// 超时仍未分配则返回 0（调用方可用 GetLastBuild 兜底定位）。
func (c *Client) BuildJob(ctx context.Context, jobName string, parameters map[string]string) (int, error) {
	queueURL, err := c.SubmitBuild(ctx, jobName, parameters)
	if err != nil || queueURL == "" {
		return 0, err
	}
	return c.resolveQueue(ctx, queueURL)
}

type queueResponse struct {
	Executable *struct {
		Number int `json:"number"`
	} `json:"executable"`
}

func (c *Client) resolveQueue(ctx context.Context, queueURL string) (int, error) {
	cfg := c.snapshot()
	if i := strings.Index(queueURL, "/queue/item/"); i >= 0 {
		queueURL = cfg.baseURL + queueURL[i:]
	}
	deadline := time.Now().Add(c.queueWaitTimeout)
	for {
		qURL := strings.TrimSuffix(queueURL, "/") + "/api/json"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, qURL, nil)
		if err != nil {
			return 0, err
		}
		if cfg.username != "" || cfg.apiToken != "" {
			req.SetBasicAuth(cfg.username, cfg.apiToken)
		}
		resp, err := c.http.Do(req)
		if err == nil {
			var queue queueResponse
			err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&queue)
			_ = resp.Body.Close()
			if err == nil && queue.Executable != nil {
				return queue.Executable.Number, nil
			}
		}
		if time.Now().After(deadline) {
			return 0, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// ResolveQueue 导出包装（批次 3.3）：对已提交构建的 queue URL 解析构建号
func (c *Client) ResolveQueue(ctx context.Context, queueURL string) (int, error) {
	return c.resolveQueue(ctx, queueURL)
}

type buildResponse struct {
	Number   int     `json:"number"`
	Building bool    `json:"building"`
	Result   *string `json:"result"`
}

// GetBuildStatus 返回构建状态：QUEUED/RUNNING/SUCCESS/FAILURE/ABORTED（UNSTABLE 归一化为 FAILURE）
func (c *Client) GetBuildStatus(ctx context.Context, jobName string, buildID int) (string, error) {
	var build buildResponse
	_, _, err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s/%d/api/json", jobPath(jobName), buildID), &build)
	if err != nil {
		if errors.Is(err, ErrBuildNotFound) {
			return StatusQueued, nil
		}
		return "", err
	}
	if build.Building || build.Result == nil {
		return StatusRunning, nil
	}
	return normalizeResult(*build.Result), nil
}

func normalizeResult(result string) string {
	switch strings.ToUpper(result) {
	case StatusSuccess:
		return StatusSuccess
	case StatusAborted:
		return StatusAborted
	case "UNSTABLE":
		// UNSTABLE 视为失败（平台仅保留四个终态）
		return StatusFailure
	default:
		return StatusFailure
	}
}

// GetBuildLog 拉取构建完整日志
func (c *Client) GetBuildLog(ctx context.Context, jobName string, buildID int) (string, error) {
	_, body, err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s/%d/consoleText", jobPath(jobName), buildID), nil)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// GetBuildConsoleOutput 增量拉取构建日志：startLine 为上次读取的字节偏移，
// 返回自该偏移起的新增行、下一次应传入的偏移（Jenkins X-Text-Size）。
func (c *Client) GetBuildConsoleOutput(ctx context.Context, jobName string, buildID int, startLine int) ([]string, int, error) {
	cfg := c.snapshot()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.baseURL+fmt.Sprintf("%s/%d/logText/progressiveText?start=%d", jobPath(jobName), buildID, startLine), nil)
	if err != nil {
		return nil, 0, err
	}
	if cfg.username != "" || cfg.apiToken != "" {
		req.SetBasicAuth(cfg.username, cfg.apiToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("jenkins 拉取日志失败: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, 0, ErrUnauthorized
	case http.StatusNotFound:
		return nil, 0, ErrBuildNotFound
	default:
		return nil, 0, fmt.Errorf("jenkins 拉取日志: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, 0, err
	}
	textSize := startLine + len(body)
	if v := resp.Header.Get("X-Text-Size"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			textSize = n
		}
	}
	text := strings.TrimPrefix(string(body), "\n")
	var lines []string
	if text != "" {
		lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	}
	return lines, textSize, nil
}

// GetLastBuild 返回 Job 最近一次构建号与时间戳（秒）；无构建时返回 0
func (c *Client) GetLastBuild(ctx context.Context, jobName string) (int, int64, error) {
	var build buildResponse
	_, _, err := c.do(ctx, http.MethodGet, jobPath(jobName)+"/lastBuild/api/json", &build)
	if err != nil {
		if errors.Is(err, ErrBuildNotFound) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	return build.Number, 0, nil
}
