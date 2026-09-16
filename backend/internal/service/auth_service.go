package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/unideploy/unideploy/internal/config"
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

type AuthService struct {
	cfg   *config.Config
	users *repository.UserRepository
	jwt   *jwtx.Manager
	oauth *oauth2.Config
	ldap  *LDAPService
}

// SetLDAP 注入 LDAP 服务（登录时启用 LDAP 认证 + auto-provision）
func (s *AuthService) SetLDAP(ldap *LDAPService) {
	s.ldap = ldap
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

func (s *AuthService) IssueToken(user *model.User) (string, error) {
	return s.jwt.Generate(user.ID, user.Username, user.Role, user.TokenVersion)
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
}

func NewTokenValidator(users *repository.UserRepository) *TokenValidator {
	return &TokenValidator{users: users}
}

// ValidateTokenUser 校验 Token 所属用户当前是否有效；无效返回 error。
// 返回最新用户名与角色（以 DB 为准，避免旧 Token 携带过期角色）
func (v *TokenValidator) ValidateTokenUser(ctx context.Context, userID string, tokenVersion int) (string, string, error) {
	user, err := v.users.FindByID(ctx, userID)
	if err != nil {
		return "", "", errx.Unauthorized("用户不存在或已被禁用")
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
	Sub               string   `json:"sub"`
	PreferredUsername string   `json:"preferred_username"`
	Login             string   `json:"login"`
	Email             string   `json:"email"`
	Name              string   `json:"name"`
	Groups            []string `json:"groups"`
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
	username := info.PreferredUsername
	if username == "" {
		username = info.Login
	}
	if username == "" {
		username = info.Sub
	}
	if username == "" {
		return nil, errx.Unauthorized("身份提供方未返回可用的用户名")
	}
	user, err := s.users.FindByUsername(ctx, username)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		// JIT 开通白名单：默认关闭自动开通（开放注册的 IdP 等于平台开放注册）；
		// 开启后还须通过邮箱域名白名单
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
		user = &model.User{Username: username, Email: info.Email, Role: role}
		if err := s.users.Create(ctx, user); err != nil {
			return nil, err
		}
		logger.L.Info("OAuth2 首次登录，已自动开通账号",
			zap.String("username", username), zap.String("email", info.Email))
	} else {
		// 已有账号 SSO 登录：仅同步邮箱，不改 Role——
		// 否则管理员手动提权的账号在重新 SSO 登录时被 groups 降级，
		// 自定义角色用户的 users.role 回退位也被污染
		user.Email = info.Email
		if err := s.users.Update(ctx, user); err != nil {
			return nil, err
		}
	}
	jwtToken, err := s.IssueToken(user)
	if err != nil {
		return nil, err
	}
	return &LoginResult{Token: jwtToken, User: user}, nil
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
