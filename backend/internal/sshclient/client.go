// Package sshclient 提供后端进程内直连 SSH 客户端（golang.org/x/crypto/ssh），
// 供部署主机连通性测试、Host 型环境探活与 DAG ssh_deploy direct 模式共用。
// 内置主机名/用户名白名单、DNS 解析后 IP 二次 SSRF 防护、有界并发信号量与
// known_hosts 严格主机指纹校验。
package sshclient

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // OpenSSH hashed known_hosts (|1|salt|hash) 协议规范强制使用 HMAC-SHA1
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

const (
	DefaultPort           = 22
	DefaultConnectTimeout = 15 * time.Second
	DefaultProbeTimeout   = 8 * time.Second
	DefaultMaxConcurrency = 32
	sshKeepAliveInterval  = 30 * time.Second
)

var (
	// HostPattern 域名或 IPv4 白名单
	HostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	// UserPattern SSH 用户名白名单
	UserPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
)

// 全局有界并发信号量，防止大量慢 SSH 连接耗尽后端进程连接/goroutine 资源
var directSem = make(chan struct{}, DefaultMaxConcurrency)

// Config SSH 直连参数
type Config struct {
	Host           string
	Port           int
	Username       string
	AuthType       string // password | private_key
	Password       string
	PrivateKey     string
	KnownHosts     string
	ConnectTimeout time.Duration
	// RequireKnownHosts 为 true 时强制要求 KnownHosts 非空，禁止静默降级为 InsecureIgnoreHostKey（用于生产环境主机）
	RequireKnownHosts bool
	// AllowLoopbackForTest 仅用于单元测试连本机 mock SSH server（生产代码恒为 false）
	AllowLoopbackForTest bool
	// onHostKey 内部钩子：握手完成时回调远端公钥，用于探测阶段采集 TOFU 指纹
	onHostKey func(hostname string, key ssh.PublicKey)
}

// ValidateHost 校验目标主机格式与安全网段（拦截 localhost / 环回 / 链路本地 / 云元数据 / 组播 / 未指定地址）
func ValidateHost(host string) error {
	h := strings.TrimSpace(host)
	if h == "" {
		return fmt.Errorf("主机地址不能为空")
	}
	if !HostPattern.MatchString(h) {
		return fmt.Errorf("host 非法（仅允许域名或 IPv4）: %s", h)
	}
	lower := strings.ToLower(strings.TrimSuffix(h, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return fmt.Errorf("host 非法（不允许本机地址）: %s", h)
	}
	if ip := net.ParseIP(h); ip != nil {
		return checkSafeIP(h, ip)
	}
	return nil
}

// ValidateUsername 校验 SSH 用户名
func ValidateUsername(user string) error {
	u := strings.TrimSpace(user)
	if u == "" {
		return fmt.Errorf("SSH 用户名不能为空")
	}
	if !UserPattern.MatchString(u) {
		return fmt.Errorf("username 非法（仅允许字母、数字与 . _ -）: %s", u)
	}
	return nil
}

// ValidatePort 校验端口范围
func ValidatePort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("端口非法（须为 1-65535 的数字）: %d", port)
	}
	return nil
}

// ShellQuote 使用 POSIX 单引号安全包裹参数，内部单引号转义为 '\''。
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func checkSafeIP(raw string, ip net.IP) error {
	if ip == nil {
		return fmt.Errorf("无法解析目标地址: %s", raw)
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		if ip[0] == 0 {
			return fmt.Errorf("host 非法（不允许 0.0.0.0/8 地址）: %s", raw)
		}
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return fmt.Errorf("host 非法（不允许环回/链路本地/云元数据/组播地址）: %s", raw)
	}
	return nil
}

// resolveSafeDialAddr 解析主机域名并对全部解析出的 IP 做二次 SSRF 校验，
// 返回已验证的固定 IP:Port 地址，防止 DNS 重绑定绕过。
func resolveSafeDialAddr(ctx context.Context, host string, port int, allowLoopback bool) (string, error) {
	if allowLoopback {
		return net.JoinHostPort(host, strconv.Itoa(port)), nil
	}
	if err := ValidateHost(host); err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); ip != nil {
		return net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return "", fmt.Errorf("解析主机地址 %s 失败: %w", host, err)
	}
	if len(addrs) == 0 {
		return "", fmt.Errorf("主机地址 %s 无解析记录", host)
	}
	for _, a := range addrs {
		if err := checkSafeIP(host, a.IP); err != nil {
			return "", fmt.Errorf("域名 %s 解析到不安全地址 %s: %w", host, a.IP.String(), err)
		}
	}
	return net.JoinHostPort(addrs[0].IP.String(), strconv.Itoa(port)), nil
}

func buildClientConfig(cfg Config) (*ssh.ClientConfig, error) {
	if err := ValidateUsername(cfg.Username); err != nil {
		return nil, err
	}
	port := cfg.Port
	if port == 0 {
		port = DefaultPort
	}
	if err := ValidatePort(port); err != nil {
		return nil, err
	}
	var authMethods []ssh.AuthMethod
	switch cfg.AuthType {
	case "password":
		if cfg.Password == "" {
			return nil, fmt.Errorf("SSH 密码不能为空")
		}
		authMethods = append(authMethods, ssh.Password(cfg.Password))
		authMethods = append(authMethods, ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range questions {
				answers[i] = cfg.Password
			}
			return answers, nil
		}))
	case "private_key":
		if strings.TrimSpace(cfg.PrivateKey) == "" {
			return nil, fmt.Errorf("SSH 私钥不能为空")
		}
		signer, err := ssh.ParsePrivateKey([]byte(cfg.PrivateKey))
		if err != nil {
			return nil, fmt.Errorf("SSH 私钥格式非法: %w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	default:
		return nil, fmt.Errorf("auth_type 仅支持 password/private_key: %q", cfg.AuthType)
	}

	if cfg.RequireKnownHosts && strings.TrimSpace(cfg.KnownHosts) == "" {
		return nil, fmt.Errorf("生产环境主机必须配置 known_hosts 主机指纹，禁止跳过校验")
	}
	hostKeyCallback := ssh.InsecureIgnoreHostKey()
	if strings.TrimSpace(cfg.KnownHosts) != "" {
		cb, err := hostKeyCallbackFromKnownHosts(cfg.KnownHosts)
		if err != nil {
			return nil, fmt.Errorf("known_hosts 格式非法: %w", err)
		}
		hostKeyCallback = cb
	}
	if cfg.onHostKey != nil {
		baseCB := hostKeyCallback
		capture := cfg.onHostKey
		hostKeyCallback = func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			if err := baseCB(hostname, remote, key); err != nil {
				return err
			}
			capture(hostname, key)
			return nil
		}
	}

	timeout := cfg.ConnectTimeout
	if timeout <= 0 {
		timeout = DefaultConnectTimeout
	}
	return &ssh.ClientConfig{
		User:            cfg.Username,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCallback,
		Timeout:         timeout,
	}, nil
}

// matchKnownHostEntry 按 OpenSSH 规范匹配单条 known_hosts 主机条目（支持明文主机与 |1|salt|hash 哈希格式）
func matchKnownHostEntry(pattern, normalized, hostOnly string) bool {
	if pattern == normalized || pattern == hostOnly {
		return true
	}
	if !strings.HasPrefix(pattern, "|1|") {
		return false
	}
	parts := strings.Split(pattern[3:], "|")
	if len(parts) != 2 {
		return false
	}
	salt, err1 := base64.StdEncoding.DecodeString(parts[0])
	wantMAC, err2 := base64.StdEncoding.DecodeString(parts[1])
	if err1 != nil || err2 != nil || len(salt) == 0 || len(wantMAC) == 0 {
		return false
	}
	for _, candidate := range []string{normalized, hostOnly} {
		mac := hmac.New(sha1.New, salt) //nolint:gosec // OpenSSH known_hosts |1| 格式规范
		_, _ = mac.Write([]byte(candidate))
		if subtle.ConstantTimeCompare(mac.Sum(nil), wantMAC) == 1 {
			return true
		}
	}
	return false
}

// ValidateKnownHosts 校验多行 OpenSSH known_hosts 文本格式是否合法（空串视为合法）。
func ValidateKnownHosts(content string) error {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	_, err := hostKeyCallbackFromKnownHosts(content)
	return err
}

// hostKeyCallbackFromKnownHosts 从多行 known_hosts 文本构造严格主机指纹校验回调：
// 同一主机可能登记多条不同算法公钥（如 ssh-rsa + ssh-ed25519），遍历完所有命中行后再判定不匹配。
func hostKeyCallbackFromKnownHosts(content string) (ssh.HostKeyCallback, error) {
	type entry struct {
		hosts []string
		key   ssh.PublicKey
	}
	var entries []entry
	rest := []byte(content)
	for len(rest) > 0 {
		_, hosts, pubKey, _, remaining, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		entries = append(entries, entry{hosts: hosts, key: pubKey})
		rest = remaining
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("未解析到有效主机公钥条目")
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		normalized := knownhosts.Normalize(hostname)
		hostOnly, _, splitErr := net.SplitHostPort(normalized)
		if splitErr != nil {
			hostOnly = normalized
		}
		want := key.Marshal()
		hostMatched := false
		for _, e := range entries {
			for _, h := range e.hosts {
				if matchKnownHostEntry(h, normalized, hostOnly) {
					hostMatched = true
					if subtle.ConstantTimeCompare(e.key.Marshal(), want) == 1 {
						return nil
					}
				}
			}
		}
		if hostMatched {
			return fmt.Errorf("主机 %s 指纹不匹配（疑似中间人攻击或主机重装）", hostname)
		}
		return fmt.Errorf("主机 %s 不在已登记的 known_hosts 中", hostname)
	}, nil
}

// dial 建立带并发控制、DNS 二次 SSRF 校验和 ctx 取消联动的 SSH 连接
func dial(ctx context.Context, cfg Config) (*ssh.Client, error) {
	clientCfg, err := buildClientConfig(cfg)
	if err != nil {
		return nil, err
	}
	port := cfg.Port
	if port == 0 {
		port = DefaultPort
	}
	addr, err := resolveSafeDialAddr(ctx, cfg.Host, port, cfg.AllowLoopbackForTest)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: clientCfg.Timeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("TCP 连接 %s:%d 失败: %w", cfg.Host, port, err)
	}

	// 握手阶段若 ctx 取消，立即关闭底层 TCP 连接打破阻塞
	handshakeDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = rawConn.Close()
		case <-handshakeDone:
		}
	}()
	// 给 HostKeyCallback 传原始 host:port（而不是解析后的 IP），保证 known_hosts 域名匹配正确
	origAddr := net.JoinHostPort(cfg.Host, strconv.Itoa(port))
	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, origAddr, clientCfg)
	close(handshakeDone)
	if err != nil {
		_ = rawConn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("SSH 握手或认证失败（%s@%s:%d）: %w", cfg.Username, cfg.Host, port, err)
	}
	return ssh.NewClient(sshConn, chans, reqs), nil
}

// RunResult 远端命令执行结果
type RunResult struct {
	Output string
}

// Exec 在目标机执行远端命令，可选 stdin 输入（用于安全透传 docker login 密码或 compose 文件），
// stdout/stderr 逐行回调 onLine；支持 ctx 取消即时中断远端会话。
func Exec(ctx context.Context, cfg Config, command string, stdin io.Reader, onLine func(line string)) error {
	select {
	case directSem <- struct{}{}:
		defer func() { <-directSem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	client, err := dial(ctx, cfg)
	if err != nil {
		return err
	}
	defer client.Close()

	// 心跳探活：防止长时间 docker pull/build 期间中间防火墙断链
	kaDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(sshKeepAliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_, _, _ = client.SendRequest("keepalive@openssh.com", true, nil)
			case <-kaDone:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	defer close(kaDone)

	session, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	defer session.Close()

	if stdin != nil {
		session.Stdin = stdin
	}
	stdoutPipe, err := session.StdoutPipe()
	if err != nil {
		return fmt.Errorf("打开远端标准输出失败: %w", err)
	}
	stderrPipe, err := session.StderrPipe()
	if err != nil {
		return fmt.Errorf("打开远端错误输出失败: %w", err)
	}

	if err := session.Start(command); err != nil {
		return fmt.Errorf("启动远端命令失败: %w", err)
	}

	// ctx 取消时主动中断远端会话并关闭连接
	cmdDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = session.Signal(ssh.SIGTERM)
			_ = session.Close()
			_ = client.Close()
		case <-cmdDone:
		}
	}()

	var logMu sync.Mutex
	emit := func(line string) {
		if onLine == nil {
			return
		}
		logMu.Lock()
		onLine(line)
		logMu.Unlock()
	}

	var wg sync.WaitGroup
	readStream := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		// 放宽单行缓冲至 1MB，避免长 JSON / docker 输出被截断报错
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			emit(sc.Text())
		}
		// 若遇到超长行导致 Scanner 提前退出，必须排空剩余流防止远端进程卡死在满 SSH 通道缓冲上
		if sc.Err() != nil {
			_, _ = io.Copy(io.Discard, r)
		}
	}
	wg.Add(2)
	go readStream(stdoutPipe)
	go readStream(stderrPipe)

	waitErr := session.Wait()
	close(cmdDone)
	wg.Wait()

	if ctx.Err() != nil {
		return ctx.Err()
	}
	if waitErr != nil {
		return fmt.Errorf("远端命令执行失败: %w", waitErr)
	}
	return nil
}

// ProbeResult SSH 连通性探测结果（附带握手阶段采集到的主机公钥行与 SHA256 指纹，便于管理员一键固化 known_hosts）
type ProbeResult struct {
	DockerVersion      string
	HostKeyLine        string
	HostKeyFingerprint string
}

// formatKnownHostLine 按 OpenSSH known_hosts 规范格式化单条主机公钥记录
func formatKnownHostLine(hostname string, key ssh.PublicKey) string {
	if key == nil {
		return ""
	}
	normalized := knownhosts.Normalize(hostname)
	return knownhosts.Line([]string{normalized}, key)
}

// ProbeWithHostKey 执行轻量化 SSH 连通性探测，同时采集远端主机公钥行与 SHA256 指纹
func ProbeWithHostKey(ctx context.Context, cfg Config) (*ProbeResult, error) {
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = DefaultProbeTimeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, cfg.ConnectTimeout+5*time.Second)
	defer cancel()

	var (
		keyMu       sync.Mutex
		hostKeyLine string
		fingerprint string
	)
	cfg.onHostKey = func(hostname string, key ssh.PublicKey) {
		keyMu.Lock()
		defer keyMu.Unlock()
		if key != nil {
			hostKeyLine = formatKnownHostLine(hostname, key)
			fingerprint = ssh.FingerprintSHA256(key)
		}
	}

	var lines []string
	err := Exec(probeCtx, cfg, "echo SSH_PROBE_OK && (docker version --format '{{.Server.Version}}' 2>/dev/null || echo DOCKER_UNAVAILABLE)", nil, func(line string) {
		lines = append(lines, strings.TrimSpace(line))
	})
	if err != nil {
		return nil, err
	}
	res := &ProbeResult{
		HostKeyLine:        hostKeyLine,
		HostKeyFingerprint: fingerprint,
	}
	for _, l := range lines {
		if l != "" && l != "SSH_PROBE_OK" && l != "DOCKER_UNAVAILABLE" {
			res.DockerVersion = l
			break
		}
	}
	return res, nil
}

// Probe 执行轻量化 SSH 连通性探测（校验登录 + docker 命令可用性）
func Probe(ctx context.Context, cfg Config) (dockerVersion string, err error) {
	res, err := ProbeWithHostKey(ctx, cfg)
	if err != nil {
		return "", err
	}
	return res.DockerVersion, nil
}
