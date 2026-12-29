package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// ApplicationScaler 抽象应用休眠/唤醒扩缩容执行器（*ApplicationService 原生满足）。
type ApplicationScaler interface {
	ScaleApplication(ctx context.Context, appID string, in ScaleApplicationInput, user middleware.CurrentUser) (*ConfigChangeResult, error)
}

// EnvAutoSleepScheduler 非生产 GitOps 环境定时自动休眠与自动唤醒调度器（FinOps）：
//   - 每 60s 在 leader 副本巡检一次活跃的非生产 gitops 环境（env.AutoSleepEnabled == true）；
//   - 同时支持精简 "HH:MM"（休眠每日触发、唤醒周一至周五触发，本地时区）与标准 5 段 Cron（min hour dom mon dow）；
//   - 内存维护 envID+action -> "YYYY-MM-DD HH:MM" 分钟级去重，防止同一分钟内重复触发；
//   - 休眠触发时仅对非休眠（replicas > 0）的 Deployment/StatefulSet 绑定调用 ScaleApplication("sleep", "system:auto-sleep")；
//   - 唤醒触发时仅对已休眠（replicas == 0）的绑定调用 ScaleApplication("wake", "system:auto-wake")。
type EnvAutoSleepScheduler struct {
	envs           *repository.EnvironmentRepository
	gitopsBindings *repository.ApplicationGitOpsBindingRepository
	deploys        *repository.DeploymentRepository
	appSvc         *ApplicationService
	scaler         ApplicationScaler
	isSleepingFn   func(ctx context.Context, env *model.Environment, binding *model.ApplicationGitOpsBinding) (bool, error)
	nowFn          func() time.Time
	loc            *time.Location

	mu        sync.Mutex
	lastFired map[string]string
}

func NewEnvAutoSleepScheduler(
	envs *repository.EnvironmentRepository,
	gitopsBindings *repository.ApplicationGitOpsBindingRepository,
	deploys *repository.DeploymentRepository,
	appSvc *ApplicationService,
) *EnvAutoSleepScheduler {
	var scaler ApplicationScaler
	if appSvc != nil {
		scaler = appSvc
	}
	return &EnvAutoSleepScheduler{
		envs:           envs,
		gitopsBindings: gitopsBindings,
		deploys:        deploys,
		appSvc:         appSvc,
		scaler:         scaler,
		nowFn:          time.Now,
		loc:            time.Local,
		lastFired:      make(map[string]string),
	}
}

// SetScaler 覆盖扩缩容执行器（供单测注入 fake scaler）。
func (s *EnvAutoSleepScheduler) SetScaler(scaler ApplicationScaler) {
	s.scaler = scaler
}

// SetIsSleepingFn 覆盖应用休眠态探测器（供无 GitLab 的轻量单测直接控制休眠态）。
func (s *EnvAutoSleepScheduler) SetIsSleepingFn(fn func(ctx context.Context, env *model.Environment, binding *model.ApplicationGitOpsBinding) (bool, error)) {
	s.isSleepingFn = fn
}

// SetClock 覆盖当前时间与时区（供单测精确验证整点/工作日触发与分钟去重）。
func (s *EnvAutoSleepScheduler) SetClock(nowFn func() time.Time, loc *time.Location) {
	if nowFn != nil {
		s.nowFn = nowFn
	}
	if loc != nil {
		s.loc = loc
	}
}

// RunOnce 执行一轮定时休眠/唤醒扫描。
func (s *EnvAutoSleepScheduler) RunOnce(ctx context.Context) error {
	if s == nil || s.envs == nil || s.gitopsBindings == nil || s.scaler == nil {
		return nil
	}
	active := true
	envList, err := s.envs.List(ctx, repository.EnvironmentListFilter{IsActive: &active})
	if err != nil {
		return err
	}
	loc := s.loc
	if loc == nil {
		loc = time.Local
	}
	now := s.nowFn().In(loc)
	minuteKey := now.Format("2006-01-02 15:04")

	for i := range envList {
		env := &envList[i]
		if !env.IsActive || env.IsProduction || env.IsHost() || env.IsFrozen || !env.AutoSleepEnabled {
			continue
		}

		// 依次判断 sleep 与 wake
		for _, spec := range []struct {
			action   string
			expr     string
			operator string
			reason   string
		}{
			{
				action:   "sleep",
				expr:     strings.TrimSpace(env.AutoSleepCron),
				operator: "system:auto-sleep",
				reason:   "非生产环境定时自动休眠 (FinOps)",
			},
			{
				action:   "wake",
				expr:     strings.TrimSpace(env.AutoWakeCron),
				operator: "system:auto-wake",
				reason:   "非生产环境定时自动唤醒 (FinOps)",
			},
		} {
			if spec.expr == "" {
				continue
			}
			matched, merr := MatchesAutoSleepSchedule(spec.expr, spec.action, now)
			if merr != nil {
				logger.L.Warn("环境定时休眠/唤醒表达式非法，跳过执行",
					zap.String("environment", env.Name),
					zap.String("action", spec.action),
					zap.String("cron", spec.expr),
					zap.Error(merr),
				)
				continue
			}
			if !matched || !s.claimMinute(env.ID, spec.action, minuteKey) {
				continue
			}
			s.executeEnvironmentAction(ctx, env, spec.action, spec.operator, spec.reason)
		}
	}
	return nil
}

func (s *EnvAutoSleepScheduler) claimMinute(envID, action, minuteKey string) bool {
	dedupKey := envID + ":" + action
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastFired[dedupKey] == minuteKey {
		return false
	}
	if len(s.lastFired) > 2048 {
		for k, v := range s.lastFired {
			if v != minuteKey {
				delete(s.lastFired, k)
			}
		}
	}
	s.lastFired[dedupKey] = minuteKey
	return true
}

func (s *EnvAutoSleepScheduler) executeEnvironmentAction(ctx context.Context, env *model.Environment, action, operator, reason string) {
	bindings, err := s.gitopsBindings.FindByEnvironment(ctx, env.ID)
	if err != nil {
		logger.L.Warn("查询环境 GitOps 绑定列表失败，跳过定时休眠/唤醒",
			zap.String("environment", env.Name),
			zap.String("action", action),
			zap.Error(err),
		)
		return
	}
	if len(bindings) == 0 {
		return
	}

	sysUser := middleware.CurrentUser{
		Username: operator,
		Role:     model.RoleAdmin,
		Roles:    []string{model.RoleAdmin},
	}

	scaledCount := 0
	for i := range bindings {
		b := &bindings[i]
		if ctx.Err() != nil {
			return
		}
		if b.HPAManaged {
			continue
		}
		kind := b.EffectiveWorkloadKind()
		if kind != model.WorkloadKindDeployment && kind != model.WorkloadKindStatefulSet {
			continue
		}
		if s.deploys != nil {
			if active, aerr := s.deploys.FindActiveByAppAndEnv(ctx, b.ApplicationID, env.ID); aerr == nil && active != nil {
				continue
			}
		}
		sleeping, serr := s.detectBindingSleeping(ctx, env, b)
		if serr != nil {
			logger.L.Warn("探测应用当前休眠状态失败，跳过定时扩缩容",
				zap.String("environment", env.Name),
				zap.String("application_id", b.ApplicationID),
				zap.String("action", action),
				zap.Error(serr),
			)
			continue
		}
		if action == "sleep" && sleeping {
			continue
		}
		if action == "wake" && !sleeping {
			continue
		}

		_, scaleErr := s.scaler.ScaleApplication(ctx, b.ApplicationID, ScaleApplicationInput{
			EnvironmentID: env.ID,
			Action:        action,
			Replicas:      nil,
			Reason:        reason,
		}, sysUser)
		if scaleErr != nil {
			logger.L.Warn("定时休眠/唤醒应用执行失败",
				zap.String("environment", env.Name),
				zap.String("application_id", b.ApplicationID),
				zap.String("action", action),
				zap.Error(scaleErr),
			)
			continue
		}
		scaledCount++
	}
	if scaledCount > 0 {
		logger.L.Info("非生产环境定时休眠/唤醒执行完成",
			zap.String("environment", env.Name),
			zap.String("action", action),
			zap.Int("scaled_apps", scaledCount),
		)
	}
}

func (s *EnvAutoSleepScheduler) detectBindingSleeping(ctx context.Context, env *model.Environment, b *model.ApplicationGitOpsBinding) (bool, error) {
	if s.isSleepingFn != nil {
		return s.isSleepingFn(ctx, env, b)
	}
	if s.appSvc != nil {
		inspectCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		t, err := s.appSvc.resolveEnvAppTarget(inspectCtx, b.ApplicationID, env.ID)
		if err == nil && t != nil && t.client != nil {
			snap, rerr := readEnvAppDir(inspectCtx, t.client, t.project, t.dir, t.branch)
			if rerr != nil {
				return false, rerr
			}
			sum, ierr := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
			if ierr != nil {
				return false, ierr
			}
			return sum.Replicas == 0, nil
		}
	}
	// 无实时 GitOps 客户端时的数据库回退：检查该应用在此环境最新一条成功发布/扩缩容记录
	if s.deploys != nil {
		rec, err := s.deploys.FindLatestSuccessByAppAndEnv(ctx, b.ApplicationID, env.ID)
		if err != nil {
			return false, err
		}
		if rec != nil && rec.ChangeType == model.DeploymentChangeTypeScale &&
			strings.HasPrefix(strings.ToLower(strings.TrimSpace(rec.Description)), "scale to 0") {
			return true, nil
		}
	}
	return false, nil
}

// MatchesAutoSleepSchedule 判断给定本地时间 now 是否命中休眠/唤醒时间表达式：
//   - "HH:MM" 简写：sleep 每天 HH:MM 触发；wake 仅周一至周五 HH:MM 触发；
//   - 标准 5 段 Cron（"min hour dom mon dow"）：按分、时、日、月、周匹配当前分钟（0 与 7 均代表周日）。
func MatchesAutoSleepSchedule(expr, action string, now time.Time) (bool, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return false, nil
	}
	fields := strings.Fields(expr)
	if len(fields) == 1 && strings.Contains(fields[0], ":") {
		parts := strings.Split(fields[0], ":")
		if len(parts) != 2 {
			return false, fmt.Errorf("时间格式非法（应为 HH:MM）: %s", expr)
		}
		hour, herr := strconv.Atoi(parts[0])
		minute, merr := strconv.Atoi(parts[1])
		if herr != nil || merr != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
			return false, fmt.Errorf("时间取值超出范围（00:00-23:59）: %s", expr)
		}
		if now.Hour() != hour || now.Minute() != minute {
			return false, nil
		}
		if strings.EqualFold(strings.TrimSpace(action), "wake") {
			wd := now.Weekday()
			return wd >= time.Monday && wd <= time.Friday, nil
		}
		return true, nil
	}

	if len(fields) != 5 {
		return false, fmt.Errorf("Cron 表达式须为 HH:MM 或 5 段式 'min hour dom mon dow': %s", expr)
	}

	minMatch, err := matchCronField(fields[0], now.Minute(), 0, 59, nil, false)
	if err != nil {
		return false, fmt.Errorf("Cron 分钟段非法: %w", err)
	}
	hourMatch, err := matchCronField(fields[1], now.Hour(), 0, 23, nil, false)
	if err != nil {
		return false, fmt.Errorf("Cron 小时段非法: %w", err)
	}
	domMatch, err := matchCronField(fields[2], now.Day(), 1, 31, nil, false)
	if err != nil {
		return false, fmt.Errorf("Cron 日期段非法: %w", err)
	}
	monMatch, err := matchCronField(fields[3], int(now.Month()), 1, 12, cronMonthNames, false)
	if err != nil {
		return false, fmt.Errorf("Cron 月份段非法: %w", err)
	}
	dowMatch, err := matchCronField(fields[4], int(now.Weekday()), 0, 7, cronDowNames, true)
	if err != nil {
		return false, fmt.Errorf("Cron 星期段非法: %w", err)
	}

	if !minMatch || !hourMatch || !monMatch {
		return false, nil
	}
	domWild := fields[2] == "*"
	dowWild := fields[4] == "*"
	if !domWild && !dowWild {
		return domMatch || dowMatch, nil
	}
	return domMatch && dowMatch, nil
}

var cronMonthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var cronDowNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

func matchCronField(field string, value, minVal, maxVal int, aliases map[string]int, sundaySeven bool) (bool, error) {
	field = strings.ToLower(strings.TrimSpace(field))
	if field == "" {
		return false, fmt.Errorf("空字段")
	}
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return false, fmt.Errorf("包含空列表项")
		}
		step := 1
		rangePart := part
		if base, stepStr, hasStep := strings.Cut(part, "/"); hasStep {
			s, err := strconv.Atoi(stepStr)
			if err != nil || s <= 0 {
				return false, fmt.Errorf("步长非法 %q", part)
			}
			step = s
			rangePart = base
		}

		var start, end int
		switch {
		case rangePart == "*":
			start, end = minVal, maxVal
		case strings.Contains(rangePart, "-"):
			loStr, hiStr, _ := strings.Cut(rangePart, "-")
			lo, err1 := parseCronAtom(loStr, minVal, maxVal, aliases)
			hi, err2 := parseCronAtom(hiStr, minVal, maxVal, aliases)
			if err1 != nil || err2 != nil || lo > hi {
				return false, fmt.Errorf("范围非法 %q", part)
			}
			start, end = lo, hi
		default:
			v, err := parseCronAtom(rangePart, minVal, maxVal, aliases)
			if err != nil {
				return false, err
			}
			if strings.Contains(part, "/") {
				start, end = v, maxVal
			} else {
				start, end = v, v
			}
		}

		for cur := start; cur <= end; cur += step {
			normalized := cur
			if sundaySeven && normalized == 7 {
				normalized = 0
			}
			if normalized == value {
				return true, nil
			}
		}
	}
	return false, nil
}

func parseCronAtom(raw string, minVal, maxVal int, aliases map[string]int) (int, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if aliases != nil {
		if v, ok := aliases[raw]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal || v > maxVal {
		return 0, fmt.Errorf("取值 %q 超出 [%d,%d]", raw, minVal, maxVal)
	}
	return v, nil
}
