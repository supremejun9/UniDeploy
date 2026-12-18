package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// tokenRandomBytes API Token 随机段长度：32 字节 → 64 hex 字符
const tokenRandomBytes = 32

// TokenService 个人 API Token（R21）：
// 创建（明文仅返回一次）/ 列表 / 删除 / 认证路径查表。
// 认证绕过 JWT 的 token_version（API Token 独立吊销语义：删除即失效），
// 但保留用户存在性（禁用/软删即拒）检查
type TokenService struct {
	tokens *repository.APITokenRepository
	users  *repository.UserRepository
	audit  middleware.AuditRecorder
	roles  RoleNameProvider
}

func NewTokenService(tokens *repository.APITokenRepository, users *repository.UserRepository) *TokenService {
	return &TokenService{tokens: tokens, users: users}
}

// SetAudit 注入审接收器（可选）：注入后 token 首次使用写审计发件箱
// （生产就绪第 15 项：Token 首次使用不再走裸 goroutine 直写）
func (s *TokenService) SetAudit(a middleware.AuditRecorder) {
	s.audit = a
}

// SetRoleRepository 注入有效角色解析（可选）：认证成功时附带多角色并集
func (s *TokenService) SetRoleRepository(roles RoleNameProvider) {
	s.roles = roles
}

// TokenCreated 创建结果：明文 token 仅出现在本次响应，服务端不留任何副本
type TokenCreated struct {
	Token *model.APIToken `json:"token"`
	// Secret 明文（unid_+64 hex），仅此一次返回
	Secret string `json:"secret"`
}

// CreateInput 创建参数
type CreateInput struct {
	Name      string
	Scopes    []string
	ExpiresAt *time.Time
}

func (s *TokenService) Create(ctx context.Context, userID string, in CreateInput) (*TokenCreated, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errx.Validation("Token 名称不能为空")
	}
	if len(name) > 100 {
		return nil, errx.Validation("Token 名称不能超过 100 字符")
	}
	if len(in.Scopes) == 0 {
		return nil, errx.Validation("至少选择一个 scope（read / deploy）")
	}
	seen := make(map[string]struct{}, len(in.Scopes))
	scopes := make(model.StringList, 0, len(in.Scopes))
	for _, scope := range in.Scopes {
		if !model.IsValidTokenScope(scope) {
			return nil, errx.Validation("不支持的 scope: " + scope)
		}
		if _, dup := seen[scope]; dup {
			continue
		}
		seen[scope] = struct{}{}
		scopes = append(scopes, scope)
	}
	if in.ExpiresAt != nil && in.ExpiresAt.Before(time.Now()) {
		return nil, errx.Validation("过期时间必须晚于当前时间")
	}

	secret, err := generateTokenSecret()
	if err != nil {
		return nil, errx.InternalDetail("生成 Token 失败: ", err)
	}
	token := &model.APIToken{
		UserID:    userID,
		Name:      name,
		TokenHash: hashTokenSecret(secret),
		Prefix:    model.TokenPrefix + secret[:8],
		Scopes:    scopes,
		ExpiresAt: in.ExpiresAt,
	}
	if err := s.tokens.Create(ctx, token); err != nil {
		return nil, err
	}
	// 创建/删除审计由全局审计中间件按路由记录，此处不重复写
	return &TokenCreated{Token: token, Secret: model.TokenPrefix + secret}, nil
}

// List 用户自己的 token 列表（模型层不导出哈希）
func (s *TokenService) List(ctx context.Context, userID string) ([]model.APIToken, error) {
	return s.tokens.ListByUser(ctx, userID)
}

// Delete 删除自己的 token（归属校验：非本人 token 与不存在的 token 同样返回 not found）
func (s *TokenService) Delete(ctx context.Context, userID string, tokenID string) error {
	if err := s.tokens.Delete(ctx, tokenID, userID); err != nil {
		if err == model.ErrAPITokenNotFound {
			return errx.NotFound("Token 不存在")
		}
		return err
	}
	return nil
}

// TokenAuthInfo 认证成功后的 token 上下文：满足 middleware.TokenAuthenticator 接口
type TokenAuthInfo = middleware.TokenPrincipal

// Authenticate 认证路径：明文 token → 哈希查表 → 过期检查 → 用户有效性检查
// （绕过 JWT token_version：API Token 以删除为吊销语义，改密不影响）。
// 无效统一返回 Unauthorized（错误信息不区分失败原因，防枚举）
func (s *TokenService) AuthenticateToken(ctx context.Context, raw string) (middleware.TokenPrincipal, error) {
	var zero middleware.TokenPrincipal
	hash := hashTokenSecret(strings.TrimPrefix(raw, model.TokenPrefix))
	token, err := s.tokens.FindByHash(ctx, hash)
	if err != nil {
		return zero, errx.Unauthorized("Token 无效或已过期")
	}
	if token.ExpiresAt != nil && token.ExpiresAt.Before(time.Now()) {
		return zero, errx.Unauthorized("Token 无效或已过期")
	}
	user, err := s.users.FindByID(ctx, token.UserID)
	if err != nil {
		// 用户已删除/禁用：token 即时失效
		return zero, errx.Unauthorized("Token 无效或已过期")
	}
	scopes := []string(token.Scopes)
	if len(scopes) == 0 {
		// scope 为空的 API Token 会在 TokenScopeGate 按「JWT 请求」放行成全权，
		// fail-open 不可接受（仅可能来自历史数据/手工插库；服务层创建强制 ≥1 scope）
		return zero, errx.Unauthorized("Token 无效或已过期")
	}
	roles, rerr := effectiveRolesOf(ctx, s.roles, user.ID, user.Role)
	if rerr != nil {
		return zero, errx.ServiceUnavailableDetail("角色信息查询失败，请稍后重试", rerr)
	}
	return middleware.TokenPrincipal{
		UserID:      user.ID,
		Username:    user.Username,
		Role:        user.Role,
		Roles:       roles,
		Scopes:      scopes,
		TokenID:     token.ID,
		TokenPrefix: token.Prefix,
		FirstUse:    token.LastUsedAt == nil,
	}, nil
}

// RecordUse 记录一次使用：更新 last_used_at；首次使用写审计（防刷量）。
// 认证中间件在请求通过后异步调用，失败仅记应用日志
func (s *TokenService) RecordUse(ctx context.Context, principal middleware.TokenPrincipal, ip string, requestID string) {
	touchCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.tokens.TouchUsed(touchCtx, principal.TokenID, time.Now()); err != nil {
		logger.L.Warn("更新 token 使用时间失败", zap.String("token_id", principal.TokenID), zap.Error(err))
	}
	if principal.FirstUse {
		s.writeAudit(ctx, "token.use", principal.TokenPrefix, principal.UserID, principal.Username, principal.Role, ip, requestID)
	}
}

// generateTokenSecret 生成随机 secret（不含 unid_ 前缀）：32 字节 CSPRNG → hex
func generateTokenSecret() (string, error) {
	buf := make([]byte, tokenRandomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// hashTokenSecret SHA256 hex（64 字符）：明文不落库，查表走唯一索引
func hashTokenSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// writeAudit token 生命周期审计（创建/删除/首次使用）；写入失败只记应用日志
func (s *TokenService) writeAudit(ctx context.Context, action, resourceID, actorID, actorUsername, actorRole, ip, requestID string) {
	if s.audit == nil {
		return
	}
	_ = ctx
	entry := &model.AuditLog{
		Action:        action,
		ResourceType:  "api_token",
		ResourceID:    resourceID,
		ActorID:       &actorID,
		ActorUsername: actorUsername,
		ActorRole:     actorRole,
		IP:            ip,
		RequestID:     requestID,
	}
	auditCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	key := "token:" + action + ":" + resourceID
	if err := s.audit.RecordAudit(auditCtx, key, entry); err != nil {
		logger.L.Warn("token 审计写入失败", zap.String("action", action), zap.Error(err))
	}
}
