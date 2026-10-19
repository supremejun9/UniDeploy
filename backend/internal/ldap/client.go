// Package ldap 封装 LDAP 连接、用户认证与搜索（go-ldap）。
package ldap

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"

	"github.com/unideploy/unideploy/pkg/rt"
)

// Config LDAP 连接与搜索配置（存于系统设置，支持热更新）
type Config struct {
	Enabled      bool   `json:"enabled"`
	Host         string `json:"host"`
	Port         int    `json:"port"`
	UseTLS       bool   `json:"use_tls"`
	BaseDN       string `json:"base_dn"`
	BindDN       string `json:"bind_dn"`
	BindPassword string `json:"bind_password"`
	// BindPasswordSet 回显标记：密码已配置（密码本身不回传）
	BindPasswordSet   bool   `json:"bind_password_set"`
	UserFilter        string `json:"user_filter"`         // 认证/搜索模板，如 (uid=%s)
	SyncFilter        string `json:"sync_filter"`         // 同步过滤，如 (objectClass=person)
	UsernameAttr      string `json:"username_attr"`       // 默认 uid
	EmailAttr         string `json:"email_attr"`          // 默认 mail
	SyncIntervalHours int    `json:"sync_interval_hours"` // 同步周期（小时）
	// SkipVerify TLS 证书校验开关：仅内网自签证书场景显式开启（默认校验，防中间人）
	SkipVerify bool `json:"skip_verify"`
}

// Defaults 填充缺省值
func (c *Config) Defaults() {
	if c.Port == 0 {
		if c.UseTLS {
			c.Port = 636
		} else {
			c.Port = 389
		}
	}
	if strings.TrimSpace(c.UsernameAttr) == "" {
		c.UsernameAttr = "uid"
	}
	if strings.TrimSpace(c.EmailAttr) == "" {
		c.EmailAttr = "mail"
	}
	if strings.TrimSpace(c.UserFilter) == "" {
		c.UserFilter = "(uid=%s)"
	}
	if strings.TrimSpace(c.SyncFilter) == "" {
		c.SyncFilter = "(objectClass=person)"
	}
	if c.SyncIntervalHours <= 0 {
		c.SyncIntervalHours = 24
	}
}

func (c *Config) validate() error {
	if strings.TrimSpace(c.Host) == "" {
		return fmt.Errorf("LDAP 服务器地址不能为空")
	}
	if strings.TrimSpace(c.BaseDN) == "" {
		return fmt.Errorf("Base DN 不能为空")
	}
	return nil
}

// Client 单次操作的 LDAP 连接封装
type Client struct {
	cfg Config
}

func NewClient(cfg Config) *Client {
	cfg.Defaults()
	return &Client{cfg: cfg}
}

func (c *Client) connect() (*ldap.Conn, error) {
	var conn *ldap.Conn
	// 拨号网络抖动（连接拒绝/超时）带退避重试；Bind/搜索等语义错误不在此层
	err := rt.Do(context.Background(), 3, 300*time.Millisecond, func() error {
		c2, dialErr := c.dial()
		if dialErr != nil {
			if rt.RetryableTransport(dialErr) {
				return rt.Mark(dialErr)
			}
			return dialErr
		}
		conn = c2
		return nil
	})
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// dialURL 拼接 go-ldap DialURL 要求的带 scheme 地址：
// UseTLS 走 ldaps://（636 直连 TLS），否则 ldap://（389 明文）。
// DialURL 对裸 host:port 会把主机名整段当作 scheme 解析（Unknown scheme 错误）
func (c *Config) dialURL() string {
	scheme := "ldap"
	if c.UseTLS {
		scheme = "ldaps"
	}
	return fmt.Sprintf("%s://%s:%d", scheme, c.Host, c.Port)
}

func (c *Client) dial() (*ldap.Conn, error) {
	address := c.cfg.dialURL()
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	opts := []ldap.DialOpt{ldap.DialWithDialer(dialer)}
	if c.cfg.UseTLS {
		opts = append(opts, ldap.DialWithTLSConfig(&tls.Config{
			InsecureSkipVerify: c.cfg.SkipVerify,
			ServerName:         c.cfg.Host,
		}))
	}
	conn, err := ldap.DialURL(address, opts...)
	if err != nil {
		return nil, fmt.Errorf("连接 LDAP 服务器失败: %w", err)
	}
	conn.SetTimeout(10 * time.Second)
	return conn, nil
}

// TestConnection 验证连通性并用 Bind DN 试登录
func (c *Client) TestConnection(ctx context.Context) error {
	conn, err := c.connect()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if err := conn.Bind(c.cfg.BindDN, c.cfg.BindPassword); err != nil {
		return fmt.Errorf("Bind DN 认证失败: %w", err)
	}
	req := ldap.NewSearchRequest(
		c.cfg.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 1, 5, false,
		c.userFilter("nonexistent-probe"), nil, nil,
	)
	if _, err := conn.Search(req); err != nil {
		return fmt.Errorf("用户搜索配置校验失败: %w", err)
	}
	return nil
}

func (c *Client) userFilter(username string) string {
	return fmt.Sprintf(c.cfg.UserFilter, ldap.EscapeFilter(username))
}

// findUser 用 Bind DN 搜索用户，返回 DN 与属性
func (c *Client) findUser(conn *ldap.Conn, username string) (string, map[string]string, error) {
	req := ldap.NewSearchRequest(
		c.cfg.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 1, 10, false,
		c.userFilter(username),
		[]string{c.cfg.UsernameAttr, c.cfg.EmailAttr, "dn"}, nil,
	)
	result, err := conn.Search(req)
	if err != nil {
		return "", nil, fmt.Errorf("LDAP 用户搜索失败: %w", err)
	}
	if len(result.Entries) == 0 {
		return "", nil, fmt.Errorf("LDAP 中未找到用户 %s", username)
	}
	entry := result.Entries[0]
	attrs := map[string]string{
		c.cfg.UsernameAttr: entry.GetAttributeValue(c.cfg.UsernameAttr),
		c.cfg.EmailAttr:    entry.GetAttributeValue(c.cfg.EmailAttr),
	}
	if attrs[c.cfg.UsernameAttr] == "" {
		attrs[c.cfg.UsernameAttr] = username
	}
	return entry.DN, attrs, nil
}

// Authenticate 验证用户名/密码：先 Bind DN 定位用户，再以用户 DN 绑定验证密码
func (c *Client) Authenticate(ctx context.Context, username string, password string) (*LDAPUser, error) {
	if strings.TrimSpace(password) == "" {
		return nil, fmt.Errorf("密码不能为空")
	}
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	if err := conn.Bind(c.cfg.BindDN, c.cfg.BindPassword); err != nil {
		return nil, fmt.Errorf("LDAP Bind DN 认证失败: %w", err)
	}
	userDN, attrs, err := c.findUser(conn, username)
	if err != nil {
		return nil, err
	}
	if err := conn.Bind(userDN, password); err != nil {
		return nil, fmt.Errorf("LDAP 用户认证失败: 用户名或密码错误")
	}
	return &LDAPUser{
		Username: attrs[c.cfg.UsernameAttr],
		Email:    attrs[c.cfg.EmailAttr],
		DN:       userDN,
	}, nil
}

// LDAPUser LDAP 中的用户信息
type LDAPUser struct {
	Username string
	Email    string
	DN       string
}

// ListUsers 按 SyncFilter 拉取用户列表（同步用）
func (c *Client) ListUsers(ctx context.Context) ([]LDAPUser, error) {
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	if err := conn.Bind(c.cfg.BindDN, c.cfg.BindPassword); err != nil {
		return nil, fmt.Errorf("LDAP Bind DN 认证失败: %w", err)
	}
	req := ldap.NewSearchRequest(
		c.cfg.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 0, 30, false,
		c.cfg.SyncFilter,
		[]string{c.cfg.UsernameAttr, c.cfg.EmailAttr}, nil,
	)
	result, err := conn.Search(req)
	if err != nil {
		return nil, fmt.Errorf("LDAP 用户列表查询失败: %w", err)
	}
	users := make([]LDAPUser, 0, len(result.Entries))
	for _, entry := range result.Entries {
		name := entry.GetAttributeValue(c.cfg.UsernameAttr)
		if name == "" {
			continue
		}
		users = append(users, LDAPUser{
			Username: name,
			Email:    entry.GetAttributeValue(c.cfg.EmailAttr),
			DN:       entry.DN,
		})
	}
	return users, nil
}

func ctxErr(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}
