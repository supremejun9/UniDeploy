package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/jwtx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
)

// RoleNameProvider 有效角色名解析（*repository.RoleRepository 实现）：
// 多角色权限并集判定（admin/ops 等）统一走该提供方，未注入时回退主角色
type RoleNameProvider interface {
	EffectiveRoles(ctx context.Context, userID string) ([]string, error)
}

type AuthService struct {
	cfg   *config.Config
	users *repository.UserRepository
	jwt   *jwtx.Manager
	oauth *oauth2.Config
	ldap  *LDAPService
	roles RoleNameProvider
	// sessions JWT 会话吊销名单（生产就绪第 16 项）：登出撤销当前 jti。
	// 未注入（单测/旧装配）时登出仅清 Cookie，由 token_version 承担全局吊销
	sessions middleware.SessionStore
}

// SetLDAP 注入 LDAP 服务（登录时启用 LDAP 认证 + auto-provision）
func (s *AuthService) SetLDAP(ldap *LDAPService) {
	s.ldap = ldap
}

// SetRoleRepository 注入有效角色解析（可选，多角色并集判定）
func (s *AuthService) SetRoleRepository(roles RoleNameProvider) {
	s.roles = roles
}

func NewAuthService(cfg *config.Config, users *repository.UserRepository, jwt *jwtx.Manager) *AuthService {
	s := &AuthService{cfg: cfg, users: users, jwt: jwt}
	if cfg.OAuth2.Enabled {
		s.oauth = &oauth2.Config{
			ClientID:     cfg.OAuth2.ClientID,
			ClientSecret: cfg.OAuth2.ClientSecret,
			Endpoint: oauth2.Endpoint{
				AuthURL:  cfg.OAuth2.AuthURL,
				TokenURL: cfg.OAuth2.TokenURL,
			},
			RedirectURL: cfg.OAuth2.RedirectURL,
			Scopes:      cfg.OAuth2.Scopes,
		}
	}
	return s
}

type LoginResult struct {
	Token string      `json:"token"`
	User  *model.User `json:"user"`
}

func (s *AuthService) Login(ctx context.Context, username, password string) (*LoginResult, error) {
	username = strings.TrimSpace(username)
	user, err := s.users.FindByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// 本地无此账号：尝试 LDAP 认证（启用时）并自动创建平台账号
			if s.ldap != nil {
				if ldapUser, handled, ldapErr := s.ldap.AuthenticateLogin(ctx, username, password); handled {
					if ldapErr != nil {
						return nil, ldapErr
					}
					token, err := s.IssueToken(ldapUser)
					if err != nil {
						return nil, err
					}
					return &LoginResult{Token: token, User: ldapUser}, nil
				}
			}
			return nil, errx.Unauthorized("用户名或密码错误")
		}
		return nil, err
	}
	if user.PasswordHash == "" {
		// SSO（oauth2）账号无本地密码且不归 LDAP 管：LDAP 侧凭据不得登录 oauth2 账号
		//（AuthenticateLogin 按用户名返回已有账号，放行等于 LDAP 同名用户接管 SSO 账号）
		if user.AuthSource == model.AuthSourceOAuth2 {
			return nil, errx.Unauthorized("该账号为 SSO 账号，请使用 SSO 登录")
		}
		// 未设置本地密码的账号（如 LDAP 同步账号）：走 LDAP 认证
		if s.ldap != nil {
			if ldapUser, handled, ldapErr := s.ldap.AuthenticateLogin(ctx, username, password); handled {
				if ldapErr != nil {
					return nil, ldapErr
				}
				token, err := s.IssueToken(ldapUser)
				if err != nil {
					return nil, err
				}
				return &LoginResult{Token: token, User: ldapUser}, nil
			}
		}
		return nil, errx.Unauthorized("该账号未设置本地密码，请使用 SSO 登录")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		// 本地密码不匹配：若为 LDAP 账号，密码可能已在 LDAP 侧修改，走 LDAP 验证
		if user.AuthSource == model.AuthSourceLDAP && s.ldap != nil {
			if ldapUser, handled, ldapErr := s.ldap.AuthenticateLogin(ctx, username, password); handled {
				if ldapErr != nil {
					return nil, ldapErr
				}
				token, err := s.IssueToken(ldapUser)
				if err != nil {
					return nil, err
				}
				return &LoginResult{Token: token, User: ldapUser}, nil
			}
		}
		return nil, errx.Unauthorized("用户名或密码错误")
	}
	token, err := s.IssueToken(user)
	if err != nil {
		return nil, err
	}
	return &LoginResult{Token: token, User: user}, nil
}

// SetSessions 注入 JWT 会话吊销名单（Redis 多副本 / 内存单副本）
func (s *AuthService) SetSessions(store middleware.SessionStore) {
	s.sessions = store
}

func (s *AuthService) IssueToken(user *model.User) (string, error) {
	return s.jwt.Generate(user.ID, user.Username, user.Role, user.TokenVersion)
}

// RevokeCurrentToken 登出吊销：把当前凭据的 jti 写入吊销名单直至其自然过期，
// 仅影响当前会话（其他设备不受影响）。签名无效/已过期的凭据本就不被接受，
// 无需登记；吊销存储故障返回 503 并保留 Cookie 由客户端重试——静默「假登出」
// 会让已泄漏的凭据继续可用
func (s *AuthService) RevokeCurrentToken(ctx context.Context, token string) error {
	if s.sessions == nil || token == "" {
		return nil
	}
	claims, err := s.jwt.Parse(token)
	if err != nil {
		return nil
	}
	if claims.ID == "" {
		return nil
	}
	ttl := middleware.RevokedSessionTTL
	if claims.ExpiresAt != nil {
		ttl = time.Until(claims.ExpiresAt.Time)
	}
	if err := s.sessions.Revoke(ctx, claims.ID, ttl); err != nil {
		return errx.ServiceUnavailableDetail("会话吊销失败，请稍后重试", err)
	}
	return nil
}

// RefreshSession 会话续期（jti 轮换）：校验用户当前有效后签发新 JWT，
// 旧 jti 立即进入吊销名单直至其剩余有效期结束——旧凭据续期后不可再用（防「续期即无限展期」）。
// 先吊销后签发：新凭据未签发时宁可要求重新登录，也不留下双活会话
func (s *AuthService) RefreshSession(ctx context.Context, userID, jti string, expiresIn ...time.Duration) (string, error) {
	if userID == "" {
		return "", errx.Unauthorized("缺少认证凭证")
	}
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", errx.Unauthorized("用户不存在或已被禁用")
		}
		return "", err
	}
	if s.sessions != nil {
		if jti == "" {
			return "", errx.Unauthorized("会话标识缺失，请重新登录")
		}
		ttl := middleware.RevokedSessionTTL
		if s.cfg != nil && s.cfg.JWT.TTL > ttl {
			ttl = s.cfg.JWT.TTL
		}
		if len(expiresIn) > 0 && expiresIn[0] > 0 {
			ttl = expiresIn[0]
		}
		if err := s.sessions.Revoke(ctx, jti, ttl); err != nil {
			return "", errx.ServiceUnavailableDetail("会话续期失败，请稍后重试", err)
		}
	}
	return s.IssueToken(user)
}

// ChangePassword 修改本地账号密码：校验旧密码与密码策略，成功后递增 token_version
// 吊销该用户全部已签发的 JWT，并签发新 Token 返回（当前会话无感切换）。
func (s *AuthService) ChangePassword(ctx context.Context, userID string, oldPassword, newPassword string) (newToken string, err error) {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", errx.Unauthorized("用户不存在")
		}
		return "", err
	}
	if user.AuthSource == model.AuthSourceLDAP {
		return "", errx.Validation("LDAP 账号密码由企业目录服务统一管理，不支持在本平台修改")
	}
	if user.PasswordHash == "" {
		return "", errx.Validation("该账号未设置本地密码，无法在此修改（请通过邀请链接获取初始密码）")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(oldPassword)); err != nil {
		return "", errx.Validation("旧密码不正确")
	}
	if err := ValidatePasswordPolicy(newPassword); err != nil {
		return "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	newVersion := user.TokenVersion + 1
	if err := s.users.UpdateCredentials(ctx, user.ID, string(hash), newVersion); err != nil {
		return "", err
	}
	token, err := s.jwt.Generate(user.ID, user.Username, user.Role, newVersion)
	if err != nil {
		return "", err
	}
	logger.L.Info("用户修改密码成功，已吊销旧 Token", zap.String("user", user.Username))
	return token, nil
}

// ValidatePasswordPolicy 密码策略：8-64 位，须同时包含字母与数字
func ValidatePasswordPolicy(password string) error {
	if len(password) < 8 || len(password) > 64 {
		return errx.Validation("密码长度须为 8-64 位")
	}
	hasLetter, hasDigit := false, false
	for _, r := range password {
		switch {
		case unicode.IsLetter(r):
			hasLetter = true
		case unicode.IsDigit(r):
			hasDigit = true
		}
	}
	if !hasLetter || !hasDigit {
		return errx.Validation("密码须同时包含字母和数字")
	}
	return nil
}

// TokenValidator 鉴权中间件的用户回查器：Token 签名有效 ≠ 用户仍有效，
// 需校验用户存在（未软删/未禁用）且 Token 版本未落后
type TokenValidator struct {
	users *repository.UserRepository
	roles RoleNameProvider
}

func NewTokenValidator(users *repository.UserRepository) *TokenValidator {
	return &TokenValidator{users: users}
}

// SetRoleRepository 注入有效角色解析（可选）：注入后鉴权中间件按多角色并集判定
func (v *TokenValidator) SetRoleRepository(roles RoleNameProvider) {
	v.roles = roles
}

// EffectiveRoles 满足 middleware.UserRoleResolver：返回用户全部有效角色
func (v *TokenValidator) EffectiveRoles(ctx context.Context, userID string) ([]string, error) {
	if v.roles == nil {
		return nil, nil
	}
	return v.roles.EffectiveRoles(ctx, userID)
}

// effectiveRolesOf 有效角色解析统一入口：provider 可用且返回非空时采用并集，
// 否则回退主角色；存储错误原样上抛由调用方 fail-closed
func effectiveRolesOf(ctx context.Context, provider RoleNameProvider, userID, fallbackRole string) ([]string, error) {
	if provider != nil {
		roles, err := provider.EffectiveRoles(ctx, userID)
		if err != nil {
			return nil, err
		}
		if len(roles) > 0 {
			return roles, nil
		}
	}
	if fallbackRole == "" {
		return nil, nil
	}
	return []string{fallbackRole}, nil
}

func rolesContain(roles []string, want string) bool {
	for _, r := range roles {
		if r == want {
			return true
		}
	}
	return false
}

// ValidateTokenUser 校验 Token 所属用户当前是否有效；无效返回 error。
// 返回最新用户名与角色（以 DB 为准，避免旧 Token 携带过期角色）。
// 错误语义区分（E5 发现 43）：用户不存在/版本不符是认证失败（401），
// 存储不可达是依赖故障（503）——后者伪装成 token 失效会引导客户端
// 无意义重登录、监控误算认证失败率
func (v *TokenValidator) ValidateTokenUser(ctx context.Context, userID string, tokenVersion int) (string, string, error) {
	user, err := v.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", "", errx.Unauthorized("用户不存在或已被禁用")
		}
		return "", "", errx.ServiceUnavailableDetail("认证回查存储不可用", err)
	}
	if user.TokenVersion != tokenVersion {
		return "", "", errx.Unauthorized("凭证已失效（密码已修改或会话已吊销），请重新登录")
	}
	return user.Username, user.Role, nil
}

func (s *AuthService) GetProfile(ctx context.Context, userID string) (*model.User, error) {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.Unauthorized("用户不存在或已被禁用")
		}
		return nil, err
	}
	return user, nil
}

func (s *AuthService) SeedAdmin(ctx context.Context) error {
	count, err := s.users.Count(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(s.cfg.Admin.Password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	admin := &model.User{
		Username:     s.cfg.Admin.Username,
		Email:        "admin@unideploy.local",
		Role:         model.RoleAdmin,
		PasswordHash: string(hash),
	}
	if err := s.users.Create(ctx, admin); err != nil {
		return err
	}
	logger.L.Warn("已创建初始管理员账号",
		zap.String("username", s.cfg.Admin.Username),
		zap.String("note", "请立即通过 INIT_ADMIN_* 环境变量修改默认密码"),
	)
	return nil
}

func (s *AuthService) OAuth2Enabled() bool {
	return s.oauth != nil
}

func (s *AuthService) OAuth2AuthCodeURL(state string) string {
	return s.oauth.AuthCodeURL(state, oauth2.AccessTypeOnline)
}

type oauthUserInfo struct {
	Sub string `json:"sub"`
	// ID GitHub 风格 userinfo 的数值主键（JSON number 或 string），sub 缺省时的 subject 来源
	ID                json.RawMessage `json:"id"`
	PreferredUsername string          `json:"preferred_username"`
	Login             string          `json:"login"`
	Email             string          `json:"email"`
	Name              string          `json:"name"`
	Groups            []string        `json:"groups"`
}

// subject 外部身份的稳定标识：OIDC sub 优先，缺省回退数值 id（转十进制字符串）。
// 绝不以用户名充当——用户名可在 IdP 侧自定义，充当 subject 等于按同名合并
func (info *oauthUserInfo) subject() string {
	if sub := strings.TrimSpace(info.Sub); sub != "" {
		return sub
	}
	raw := bytes.TrimSpace(info.ID)
	if len(raw) == 0 {
		return ""
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return ""
	}
	var id string
	switch t := v.(type) {
	case json.Number:
		id = t.String()
	case string:
		id = strings.TrimSpace(t)
	}
	// 只接受非负整数：浮点/科学计数法数值无稳定的十进制表示
	for _, r := range id {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return id
}

// oauthMaxSubjectLen 与 user_identities.subject 列宽一致
const oauthMaxSubjectLen = 255

const oauthMaxDerivedUsernameLen = 64

// jitUsername JIT 开通的平台用户名：IdP 用户名字段优先，缺省时取邮箱本地部分或显示名
// （规范化为小写、空白转连字符）；都不可用才回退 subject——dex 等 IdP 的 sub 是不可读编码串
func (info *oauthUserInfo) jitUsername(subject string) string {
	for _, v := range []string{info.PreferredUsername, info.Login} {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	local, _, _ := strings.Cut(strings.TrimSpace(info.Email), "@")
	for _, v := range []string{local, info.Name} {
		if v = normalizeDerivedUsername(v); v != "" {
			return v
		}
	}
	return subject
}

func normalizeDerivedUsername(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteRune('-')
		}
	}
	out := []rune(strings.Trim(b.String(), ".-_"))
	if len(out) > oauthMaxDerivedUsernameLen {
		out = out[:oauthMaxDerivedUsernameLen]
	}
	return strings.Trim(string(out), ".-_")
}

func (s *AuthService) OAuth2Callback(ctx context.Context, code string) (*LoginResult, error) {
	if s.oauth == nil {
		return nil, errx.ServiceUnavailable("OAuth2 未启用或未配置")
	}
	exchangeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	token, err := s.oauth.Exchange(exchangeCtx, code)
	if err != nil {
		logger.L.Warn("OAuth2 授权码交换失败", zap.Error(err))
		return nil, errx.Unauthorized("OAuth2 登录失败，请重试或联系管理员")
	}
	client := s.oauth.Client(exchangeCtx, token)
	req, err := http.NewRequestWithContext(exchangeCtx, http.MethodGet, s.cfg.OAuth2.UserInfoURL, nil)
	if err != nil {
		return nil, errx.Internal("构造用户信息请求失败")
	}
	resp, err := client.Do(req)
	if err != nil {
		logger.L.Warn("获取 OAuth2 用户信息失败", zap.Error(err))
		return nil, errx.ServiceUnavailable("获取用户信息失败，请稍后重试")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errx.ServiceUnavailable("获取用户信息失败，请稍后重试")
	}
	var info oauthUserInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, errx.Internal("解析用户信息失败")
	}
	return s.loginWithUserInfo(ctx, &info)
}

// loginWithUserInfo 按 (issuer, subject) 绑定登录：已绑定 → 登录绑定账号（IdP 侧改名不影响）；
// 未绑定 → 同名账号一律拒绝（不自动合并，存量账号由管理员受审计绑定），否则按 JIT 策略开通
func (s *AuthService) loginWithUserInfo(ctx context.Context, info *oauthUserInfo) (*LoginResult, error) {
	issuer := s.cfg.OAuth2.EffectiveIssuer()
	if issuer == "" {
		return nil, errx.ServiceUnavailable("OAuth2 issuer 未配置，请联系管理员")
	}
	subject := info.subject()
	if subject == "" || len(subject) > oauthMaxSubjectLen {
		return nil, errx.Unauthorized("身份提供方未返回可用的用户标识（sub/id）")
	}

	ident, err := s.users.FindIdentity(ctx, issuer, subject)
	if err == nil {
		return s.loginBoundUser(ctx, ident.UserID, info)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	username := info.jitUsername(subject)
	if _, err := s.users.FindByUsername(ctx, username); err == nil && s.cfg.OAuth2.JITEnabled {
		return nil, s.usernameOccupied(issuer, subject, username)
	} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	// JIT 开通白名单：默认关闭自动开通（开放注册的 IdP 等于平台开放注册）；
	// 开启后还须通过邮箱域名白名单。占用检查在 JIT 判定之后：JIT 关闭时统一
	// 返回"尚未开通"，不借 403 文案差异探测平台用户名是否存在
	if !s.cfg.OAuth2.JITEnabled {
		return nil, errx.Forbidden("该账号尚未开通，请联系管理员邀请加入")
	}
	if !s.emailDomainAllowed(info.Email) {
		return nil, errx.Forbidden("该邮箱域名不在 OAuth2 白名单内，无法自动开通账号")
	}
	// groups 仅在首次开通时定角色：此后平台侧角色（管理员提权/自定义角色）
	// 为准，IdP 组变更不应在每次登录时回写 users.role
	role := model.RoleDeveloper
	for _, g := range info.Groups {
		for _, admin := range s.cfg.OAuth2.AdminGroups {
			if strings.EqualFold(g, admin) {
				role = model.RoleAdmin
			}
		}
	}
	user := &model.User{Username: username, Email: info.Email, Role: role, AuthSource: model.AuthSourceOAuth2}
	if err := s.users.CreateWithIdentity(ctx, user, &model.UserIdentity{Issuer: issuer, Subject: subject}); err != nil {
		if !repository.IsIdentitySubjectTaken(err) && !repository.IsDuplicateUsername(err) {
			return nil, err
		}
		// 并发首登竞态：同一 subject 已由另一请求开通则重查后登录，不生成重复账号
		if bound, ferr := s.users.FindIdentity(ctx, issuer, subject); ferr == nil {
			return s.loginBoundUser(ctx, bound.UserID, info)
		}
		if repository.IsDuplicateUsername(err) {
			return nil, s.usernameOccupied(issuer, subject, username)
		}
		return nil, errx.Conflict("SSO 登录冲突，请重试")
	}
	logger.L.Info("OAuth2 首次登录，已自动开通账号并绑定外部身份",
		zap.String("username", username), zap.String("email", info.Email),
		zap.String("issuer", issuer), zap.String("subject", subject))
	jwtToken, err := s.IssueToken(user)
	if err != nil {
		return nil, err
	}
	return &LoginResult{Token: jwtToken, User: user}, nil
}

// loginBoundUser 登录外部身份已绑定的账号
func (s *AuthService) loginBoundUser(ctx context.Context, userID string, info *oauthUserInfo) (*LoginResult, error) {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.Forbidden("账号已停用，请联系管理员")
		}
		return nil, err
	}
	// 已有账号 SSO 登录：仅同步邮箱，不改 Role——
	// 否则管理员手动提权的账号在重新 SSO 登录时被 groups 降级，
	// 自定义角色用户的 users.role 回退位也被污染
	if info.Email != "" && info.Email != user.Email {
		user.Email = info.Email
		if err := s.users.UpdateEmail(ctx, user.ID, user.Email); err != nil {
			return nil, err
		}
	}
	jwtToken, err := s.IssueToken(user)
	if err != nil {
		return nil, err
	}
	return &LoginResult{Token: jwtToken, User: user}, nil
}

// usernameOccupied 未绑定的外部身份与已有账号同名：拒绝登录并记录绑定所需的
// issuer/subject，供管理员核实后经 POST /users/:id/oauth-identity 绑定
func (s *AuthService) usernameOccupied(issuer, subject, username string) error {
	logger.L.Warn("OAuth2 登录被拒：外部身份未绑定且用户名已被现有账号占用",
		zap.String("issuer", issuer), zap.String("subject", subject), zap.String("username", username))
	return errx.Forbidden("该用户名已被现有账号占用，需管理员绑定 SSO 身份后登录")
}

// BindOAuthIdentity 管理员将当前 issuer 下的外部 subject 绑定到已有账号（存量账号迁移路径）。
// issuer 固定取当前配置，不接受调用方指定
func (s *AuthService) BindOAuthIdentity(ctx context.Context, userID, subject, operator string) (*model.UserIdentity, error) {
	if s.oauth == nil {
		return nil, errx.ServiceUnavailable("OAuth2 未启用，无法绑定 SSO 身份")
	}
	issuer := s.cfg.OAuth2.EffectiveIssuer()
	if issuer == "" {
		return nil, errx.ServiceUnavailable("OAuth2 issuer 未配置，无法绑定 SSO 身份")
	}
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return nil, errx.Validation("subject 不能为空")
	}
	if len(subject) > oauthMaxSubjectLen {
		return nil, errx.Validation("subject 过长（最多 255 字符）")
	}
	if _, err := uuid.Parse(userID); err != nil {
		return nil, errx.NotFound("用户不存在")
	}
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("用户不存在")
		}
		return nil, err
	}
	// 权限天花板：目标是 admin 账号时要求操作者自身具备 admin 有效角色，
	// 防止仅持 users:manage 的自定义角色借 SSO 绑定接管管理员账号（多角色并集判定）
	targetRoles, terr := effectiveRolesOf(ctx, s.roles, user.ID, user.Role)
	if terr != nil {
		return nil, errx.ServiceUnavailableDetail("角色信息查询失败，请稍后重试", terr)
	}
	if rolesContain(targetRoles, model.RoleAdmin) {
		op, ferr := s.users.FindByUsername(ctx, operator)
		if ferr != nil {
			return nil, errx.Forbidden("仅 admin 可以绑定 admin 账号的 SSO 身份")
		}
		opRoles, oerr := effectiveRolesOf(ctx, s.roles, op.ID, op.Role)
		if oerr != nil {
			return nil, errx.ServiceUnavailableDetail("角色信息查询失败，请稍后重试", oerr)
		}
		if !rolesContain(opRoles, model.RoleAdmin) {
			return nil, errx.Forbidden("仅 admin 可以绑定 admin 账号的 SSO 身份")
		}
	}
	ident := &model.UserIdentity{UserID: user.ID, Issuer: issuer, Subject: subject}
	if err := s.users.CreateIdentity(ctx, ident); err != nil {
		switch {
		case repository.IsIdentitySubjectTaken(err):
			return nil, errx.Conflict("该 SSO 身份已绑定其他账号")
		case repository.IsIdentityUserBound(err):
			return nil, errx.Conflict("该用户已绑定当前身份提供方的 SSO 身份，请先解绑")
		}
		return nil, err
	}
	logger.L.Info("管理员绑定 SSO 身份",
		zap.String("operator", operator), zap.String("user", user.Username),
		zap.String("issuer", issuer), zap.String("subject", subject))
	return ident, nil
}

// UnbindOAuthIdentity 解除账号在当前 issuer 下的外部身份绑定，返回被解除的绑定
func (s *AuthService) UnbindOAuthIdentity(ctx context.Context, userID, operator string) (*model.UserIdentity, error) {
	if s.oauth == nil {
		return nil, errx.ServiceUnavailable("OAuth2 未启用，无法解绑 SSO 身份")
	}
	issuer := s.cfg.OAuth2.EffectiveIssuer()
	if issuer == "" {
		return nil, errx.ServiceUnavailable("OAuth2 issuer 未配置，无法解绑 SSO 身份")
	}
	if _, err := uuid.Parse(userID); err != nil {
		return nil, errx.NotFound("用户不存在")
	}
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("用户不存在")
		}
		return nil, err
	}
	// 权限天花板：目标是 admin 账号时仅允许 admin 操作者解绑 SSO（防非 admin 踢掉管理员会话或阻断其 SSO 登录）
	targetRoles, terr := effectiveRolesOf(ctx, s.roles, user.ID, user.Role)
	if terr != nil {
		return nil, errx.ServiceUnavailableDetail("角色信息查询失败，请稍后重试", terr)
	}
	if rolesContain(targetRoles, model.RoleAdmin) {
		op, ferr := s.users.FindByUsername(ctx, operator)
		if ferr != nil {
			return nil, errx.Forbidden("仅 admin 可以解绑 admin 账号的 SSO 身份")
		}
		opRoles, oerr := effectiveRolesOf(ctx, s.roles, op.ID, op.Role)
		if oerr != nil {
			return nil, errx.ServiceUnavailableDetail("角色信息查询失败，请稍后重试", oerr)
		}
		if !rolesContain(opRoles, model.RoleAdmin) {
			return nil, errx.Forbidden("仅 admin 可以解绑 admin 账号的 SSO 身份")
		}
	}
	ident, err := s.users.FindIdentityByUser(ctx, userID, issuer)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("该用户未绑定 SSO 身份")
		}
		return nil, err
	}
	// 解绑同时递增 token_version 吊销该账号全部已签发 JWT（绑错/身份可疑时止损）
	n, _, err := s.users.DeleteIdentityAndRevoke(ctx, userID, issuer)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, errx.NotFound("该用户未绑定 SSO 身份")
	}
	logger.L.Info("管理员解绑 SSO 身份",
		zap.String("operator", operator), zap.String("user_id", userID),
		zap.String("issuer", issuer), zap.String("subject", ident.Subject))
	return ident, nil
}

// emailDomainAllowed 校验邮箱域名是否在 JIT 白名单内；未配置白名单视为不限制
func (s *AuthService) emailDomainAllowed(email string) bool {
	domains := s.cfg.OAuth2.AllowedEmailDomains
	if len(domains) == 0 {
		return true
	}
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return false
	}
	domain := strings.ToLower(email[at+1:])
	for _, d := range domains {
		if strings.EqualFold(strings.TrimSpace(d), domain) {
			return true
		}
	}
	return false
}
