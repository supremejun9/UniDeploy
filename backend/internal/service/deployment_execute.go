package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

func (s *DeploymentService) goExecuteDeployment(recordID string) {
	ctx, cancel := context.WithTimeout(context.Background(), s.pollTimeout+30*time.Second)
	s.executing.Store(recordID, struct{}{})
	safego.Go("deployment.execute", func() {
		defer cancel()
		defer s.executing.Delete(recordID)
		chainCtx := logger.WithDeploymentID(ctx, recordID)
		if err := s.executeDeployment(chainCtx, recordID); err != nil {
			s.finish(recordID, model.DeploymentStatusFailed, err.Error())
		}
	})
}

// executeDeployment 受理记录的后台执行：首次启动 CAS（复核 + started_at 条件写，
// 非幂等入口）→ 幂等 apply-and-track 链（applyAndTrack）。
// 业务错误（40901 等）原样收敛；ArgoCD 调用类裸错误包装为 503 语义
func (s *DeploymentService) executeDeployment(ctx context.Context, recordID string) error {
	// 全局并发上限（批次 3.5）：排队等待发生在 started_at 写入之前，等待中的
	// 记录保持 pending 且 started_at 为空（列表按此装配「排队中 #N」位次）；
	// 排队超过后台链预算（pollTimeout+30s）即放弃，收敛 failed
	if err := s.acquireInflight(ctx); err != nil {
		return errx.Conflict("部署并发已满，排队超时，请稍后重试")
	}
	defer s.releaseInflight()
	record, err := s.deploys.FindByID(ctx, recordID)
	if err != nil {
		return err
	}
	// 执行前复核（批次 3.5 排队窗口防误执行，第一道防线）：排队等待期间记录可能
	// 已脱离 pending（如 Webhook 携带外部 sync 旧终态误收敛），已非 pending 时
	// 快速放弃执行——不写 ArgoCD、不写 started_at、不发布事件，同时省信号量占用
	if record.Status != model.DeploymentStatusPending || record.StartedAt != nil {
		return nil
	}
	app, env := record.Application, record.Environment
	if app == nil || env == nil {
		return errx.Conflict("应用或环境已删除，无法执行部署")
	}
	binding, err := s.envBinding(ctx, app, record.EnvironmentID)
	if err != nil {
		return err
	}
	if _, err := deploymentTargetForRecord(record, app, env, binding); err != nil {
		return err
	}
	// 执行起点落库（第二道防线，TOCTOU 条件写闭环）：仅当记录仍为 pending 且
	// started_at 为空时写入——覆盖复核通过后、ArgoCD 写入前 Webhook 将记录标
	// 终态的并发窗口；耗时统计（finish/轮询终态与 Webhook 快速终态的
	// duration_seconds 均以 started_at 为基准）+ 记录脱离「排队」态（重启恢复
	// 改走幂等 apply-and-track 而非仅重挂轮询）。命中 0 行即记录已脱离可执行态，
	// 放弃执行（不写 ArgoCD、不 finish），与复核失败路径同处理
	started, err := s.deploys.UpdateStartedAtIfPending(ctx, recordID, time.Now())
	if err != nil {
		return err
	}
	if !started {
		logger.L.Info("部署记录已脱离排队态（条件写未命中），放弃执行",
			zap.String("deployment", recordID))
		return nil
	}
	return s.applyAndTrack(ctx, recordID, false)
}

func (s *DeploymentService) applyAndTrack(ctx context.Context, recordID string, approved bool) error {
	record, err := s.deploys.FindByID(ctx, recordID)
	if err != nil {
		return err
	}
	if record.StartedAt == nil || (record.Status != model.DeploymentStatusPending && record.Status != model.DeploymentStatusRunning) {
		return nil
	}
	if record.UnconfirmedArgoWrite() != "" {
		uid, err := s.confirmArgoWrite(ctx, record, nil)
		if uid != "" {
			s.mirrorConfirmedDeploymentImage(ctx, record, uid)
			err = s.trackConfirmedArgoWrite(ctx, record.ID, approved)
		}
		return err
	}
	app, env := record.Application, record.Environment
	if app == nil || env == nil {
		return errx.Conflict("应用或环境已删除，无法执行部署")
	}
	binding, err := s.envBinding(ctx, app, env.ID)
	if err != nil {
		return err
	}
	target, err := deploymentTargetForRecord(record, app, env, binding)
	if err != nil {
		return err
	}
	rollback := record.RollbackFrom != nil
	if record.AppliedAt == nil {
		if record.CanaryEnabled || record.ChangeType == model.DeploymentChangeTypeCanary {
			return s.executeApprovedCanaryDeployment(ctx, record, app, env, binding, target)
		}
		applied, noChange, err := s.applyDeployment(ctx, record, app, env, target, approved)
		if err != nil || !applied {
			return err
		}
		record, err = s.deploys.FindByID(ctx, recordID)
		if err != nil {
			return err
		}
		if model.IsTerminalDeploymentStatus(record.Status) {
			return nil
		}
		// 同 Tag 重部署没有新 rollout：若 ArgoCD 当前已 Healthy+Synced，
		// 直接以成功收敛，避免轮询按镜像列表匹配失败后误判超时失败（B12）
		if noChange && s.finishNoChangeDeployment(ctx, record) {
			return nil
		}
	}
	s.trackAppliedDeployment(ctx, record, approved, rollback)
	return nil
}

// finishNoChangeDeployment 处理「spec 未改动」的部署：仅当 ArgoCD 已成功终态时立即收敛成功，
// 其余状态（Progressing / Degraded）仍交回轮询继续跟踪。返回是否已收敛。
func (s *DeploymentService) finishNoChangeDeployment(ctx context.Context, record *model.DeploymentRecord) bool {
	binding, err := s.envBinding(ctx, record.Application, record.EnvironmentID)
	if err != nil {
		return false
	}
	target, err := deploymentObservationTarget(record, binding)
	if err != nil {
		return false
	}
	live, _, err := readDeploymentApplication(ctx, s.argo(record.Environment), record, target)
	if err != nil {
		return false
	}
	status := argocd.StatusFromApplication(live)
	if status.Health != model.ArgoHealthHealthy || status.Sync != model.ArgoSyncSynced {
		return false
	}
	now := time.Now()
	updated, err := s.deploys.UpdateObservedStatus(ctx, record.ID, model.DeploymentStatusSuccess, &now)
	if err != nil || !updated {
		return false
	}
	record.Status, record.FinishedAt = model.DeploymentStatusSuccess, &now
	s.onDeploymentTerminal(record, now)
	return true
}

func (s *DeploymentService) trackConfirmedArgoWrite(ctx context.Context, id string, approved bool) error {
	record, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if deploymentCanTrack(record) {
		s.trackAppliedDeployment(ctx, record, approved, record.RollbackFrom != nil)
	}
	return nil
}

func (s *DeploymentService) trackAppliedDeployment(ctx context.Context, record *model.DeploymentRecord, approved, rollback bool) {
	topic := model.TopicDeploymentCreated
	if approved {
		topic = model.TopicDeploymentStarted
	} else if rollback {
		topic = model.TopicDeploymentRolledBack
	}
	s.publishDeploymentEvent(ctx, topic, record, record.Application, record.Environment)
	if !s.pollers.Running(record.ID) {
		s.startPolling(record)
	}
}

func (s *DeploymentService) applyConfigChangeDeployment(ctx context.Context, client *argocd.Client, record *model.DeploymentRecord, app *model.Application, env *model.Environment, target model.DeploymentTarget) (bool, bool, error) {
	if s.applicationSvc == nil {
		return false, false, errx.ServiceUnavailable("GitOps 配置服务未装配，无法执行配置变更单")
	}
	sha, err := s.applicationSvc.CommitPendingFiles(
		ctx,
		app.ID,
		env.ID,
		record.PendingFiles,
		record.BaseCommitSHA,
		record.ChangeType,
		record.Description,
		record.Operator,
	)
	if err != nil {
		return false, false, err
	}
	if sha != "" {
		record.GitCommitSHA = sha
		if uerr := s.deploys.UpdateGitCommitSHA(ctx, record.ID, sha); uerr != nil {
			logger.WithCtx(ctx).Warn("记录配置变更 Commit SHA 失败（不影响部署执行）",
				zap.String("deployment", record.ID), zap.String("commit_sha", sha), zap.Error(uerr))
		}
	}
	appliedAt := time.Now()
	if strings.TrimSpace(env.ArgoCDURL) == "" || client == nil {
		ok, merr := s.deploys.MarkApplied(ctx, record.ID, appliedAt)
		if merr != nil || !ok {
			return ok, false, merr
		}
		if updated, uerr := s.deploys.UpdateObservedStatus(ctx, record.ID, model.DeploymentStatusSuccess, &appliedAt); uerr == nil && updated {
			record.Status, record.FinishedAt = model.DeploymentStatusSuccess, &appliedAt
			s.onDeploymentTerminal(record, appliedAt)
		}
		return true, true, nil
	}
	live, lerr := client.GetApplicationInProject(ctx, target.Name, target.Project)
	if errors.Is(lerr, argocd.ErrApplicationAbsent) {
		ok, merr := s.deploys.MarkApplied(ctx, record.ID, appliedAt)
		if merr != nil || !ok {
			return ok, false, merr
		}
		if updated, uerr := s.deploys.UpdateObservedStatus(ctx, record.ID, model.DeploymentStatusSuccess, &appliedAt); uerr == nil && updated {
			record.Status, record.FinishedAt = model.DeploymentStatusSuccess, &appliedAt
			s.onDeploymentTerminal(record, appliedAt)
		}
		return true, true, nil
	}
	if lerr != nil {
		return false, false, deploymentArgoWriteError(lerr)
	}
	if target.ArgoUID != "" {
		if err := checkDeploymentArgoUID(live, target.ArgoUID); err != nil {
			return false, false, err
		}
	}
	if rerr := client.RefreshApplicationInProject(ctx, target.Name, target.Project); rerr != nil {
		logger.WithCtx(ctx).Warn("配置变更触发 ArgoCD 硬刷新失败（等待定时轮询收敛）",
			zap.String("deployment", record.ID), zap.String("argocd_app", target.Name), zap.Error(rerr))
	}
	if !liveHasAutomatedSync(live) {
		if serr := client.SyncApplicationInProjectWithRevision(ctx, target.Name, target.Project, sha); serr != nil {
			return false, false, deploymentArgoWriteError(serr)
		}
	}
	ok, err := s.deploys.MarkApplied(ctx, record.ID, appliedAt)
	return ok, false, err
}

// applyDeployment 写入 ArgoCD 应用并标记 applied。noChange 表示本次 spec 未发生改动
// （同 Tag 重部署），调用方无需等待新 rollout，可直接按当前 ArgoCD 健康状态收敛（B12）。
func (s *DeploymentService) applyDeployment(ctx context.Context, record *model.DeploymentRecord, app *model.Application, env *model.Environment, target model.DeploymentTarget, approved bool) (applied bool, noChange bool, err error) {
	var client *argocd.Client
	if s.argo != nil && strings.TrimSpace(env.ArgoCDURL) != "" {
		client = s.argo(env)
	}
	if len(record.PendingFiles) > 0 {
		return s.applyConfigChangeDeployment(ctx, client, record, app, env, target)
	}
	// 审批通过后的常规发布执行前自动回收任何仍在 verifying 态的旧金丝雀工作负载
	if verifying, verr := s.deploys.FindVerifyingCanaryByAppAndEnv(ctx, app.ID, env.ID); verr == nil && verifying != nil && verifying.ID != record.ID {
		s.cleanupActiveVerifyingCanary(ctx, app, env, verifying)
	}
	if client == nil {
		client = s.argo(env)
	}
	spec := deploymentSpec(target, app, record.ImageTag)
	rollback := record.RollbackFrom != nil
	if target.ArgoUID == "" {
		if !rollback && target.ArgoCreateState == model.ArgoCreateAllowed {
			ok, err := s.createDeploymentApplication(ctx, client, record, app, env, target, spec)
			return ok, false, err
		}
		return false, false, errx.Conflict("发布记录缺少受理时的 ArgoCD 应用身份，请重新发起")
	}
	envHasPullCredential := false
	if s.applicationSvc != nil {
		cfg, cerr := s.applicationSvc.effectiveBuildConfig(ctx, app, env.ID)
		if cerr != nil {
			return false, false, errx.InternalDetail("读取目标环境构建配置失败: ", cerr)
		}
		envHasPullCredential = cfg.RegistryCredentialID != ""
	}
	if rollback || envHasPullCredential || spec.PureGitOps {
		live, err := client.GetApplicationInProject(ctx, spec.Name, spec.Project)
		if err != nil {
			return false, false, deploymentArgoWriteError(err)
		}
		if err := checkDeploymentArgoUID(live, target.ArgoUID); err != nil {
			return false, false, err
		}
		if rollback {
			if _, err := rollbackDeploymentSource(live, spec, true); err != nil {
				return false, false, err
			}
			if takeoverArgoOperationActive(live) {
				return false, false, errx.Conflict("ArgoCD 应用正在执行其他操作，暂不能回滚")
			}
		} else {
			if _, err := liveDeploymentSource(live, spec, approved || spec.Kustomize); err != nil {
				return false, false, err
			}
		}
	}
	if _, err := s.ensureRegistryPullSecret(ctx, app, env, target.Namespace); err != nil {
		return false, false, err
	}
	// 纯 GitOps 单一真相源：Git Kustomize 清单优先强一致提交；失败直接中止部署，不触碰 ArgoCD
	gitChanged := false
	if spec.PureGitOps {
		gitChanged, err = s.commitPureGitOpsImageTag(ctx, app, env, target, record)
		if err != nil {
			return false, false, err
		}
	}
	patchTag := spec.ImageTag
	if spec.PureGitOps {
		patchTag = ""
	}
	specChanged := false
	if rollback {
		err = client.EnsureApplicationChecked(ctx, spec, false, func(live, _ map[string]any) (bool, error) {
			change, err := func() (bool, error) {
				if _, err := rollbackDeploymentSource(live, spec, true); err != nil {
					return false, err
				}
				if err := checkDeploymentArgoUID(live, target.ArgoUID); err != nil {
					return false, err
				}
				if takeoverArgoOperationActive(live) {
					return false, errx.Conflict("ArgoCD 应用正在执行其他操作，暂不能回滚")
				}
				if spec.Kustomize || spec.PureGitOps {
					return false, nil
				}
				return argocd.SetSpecInfoValue(live, "image.tag", patchTag), nil
			}()
			if err == nil && change {
				specChanged = true
			}
			return change, err
		}, func(live map[string]any) error {
			if err := checkDeploymentArgoUID(live, target.ArgoUID); err != nil {
				return err
			}
			if _, err := rollbackDeploymentSource(live, spec, true); err != nil {
				return err
			}
			return verifyDeploymentImageSpec(live, spec)
		})
	} else {
		specChanged, err = s.updateDeploymentApplication(ctx, client, app, env, spec, target.ArgoUID, record.Force, approved)
	}
	if err != nil {
		return false, false, deploymentArgoWriteError(err)
	}
	appliedAt := time.Now()
	syncedOutOfSync := false
	if spec.PureGitOps && gitChanged {
		if rerr := client.RefreshApplicationInProject(ctx, target.Name, target.Project); rerr != nil {
			logger.WithCtx(ctx).Warn("纯 GitOps 触发 ArgoCD 刷新失败（等待 ArgoCD 定时轮询收敛）",
				zap.String("deployment", record.ID), zap.String("argocd_app", target.Name), zap.Error(rerr))
		}
		if !rollback && !spec.AutomatedEnabled() {
			if serr := client.SyncApplicationInProjectWithRevision(ctx, target.Name, target.Project, strings.TrimSpace(record.GitCommitSHA)); serr != nil {
				return false, false, deploymentArgoWriteError(serr)
			}
		}
	} else if spec.PureGitOps && !gitChanged && !rollback && !spec.AutomatedEnabled() {
		if live, lerr := client.GetApplicationInProject(ctx, target.Name, target.Project); lerr == nil {
			if argocd.StatusFromApplication(live).Sync == "OutOfSync" {
				if rerr := client.RefreshApplicationInProject(ctx, target.Name, target.Project); rerr != nil {
					logger.WithCtx(ctx).Warn("纯 GitOps 触发 ArgoCD 刷新失败（等待 ArgoCD 定时轮询收敛）",
						zap.String("deployment", record.ID), zap.String("argocd_app", target.Name), zap.Error(rerr))
				}
				if serr := client.SyncApplicationInProjectWithRevision(ctx, target.Name, target.Project, strings.TrimSpace(record.GitCommitSHA)); serr != nil {
					return false, false, deploymentArgoWriteError(serr)
				}
				syncedOutOfSync = true
			}
		}
	}
	if rollback {
		live, err := readAppliedDeployment(ctx, client, record, spec)
		if err != nil {
			return false, false, err
		}
		if !liveHasAutomatedSync(live) {
			if takeoverArgoOperationActive(live) {
				return false, false, errx.Conflict("ArgoCD 应用正在执行其他操作，未发送回滚同步")
			}
			if spec.PureGitOps && !gitChanged {
				if rerr := client.RefreshApplicationInProject(ctx, target.Name, target.Project); rerr != nil {
					logger.WithCtx(ctx).Warn("纯 GitOps 回滚触发 ArgoCD 刷新失败（等待 ArgoCD 定时轮询收敛）",
						zap.String("deployment", record.ID), zap.String("argocd_app", target.Name), zap.Error(rerr))
				}
			}
			claimed, err := s.deploys.ClaimRollbackSync(ctx, record.ID, appliedAt)
			if err != nil || !claimed {
				return false, false, err
			}
			rollbackRev := ""
			if spec.PureGitOps && strings.TrimSpace(record.GitCommitSHA) != "" {
				rollbackRev = strings.TrimSpace(record.GitCommitSHA)
			}
			sendErr := client.SyncApplicationTrackedWithRevision(ctx, target.Name, target.Project, "rollback:"+record.ID, rollbackRev)
			ok, err := s.confirmAfterArgoDispatch(ctx, record.ID, sendErr)
			return ok, false, err
		}
	}
	ok, err := s.deploys.MarkApplied(ctx, record.ID, appliedAt)
	return ok, !specChanged && !gitChanged && !syncedOutOfSync, err
}

func checkDeploymentArgoUID(live map[string]any, uid string) error {
	meta, _ := live["metadata"].(map[string]any)
	if uid != "" && meta["uid"] != uid {
		return errx.Conflict("ArgoCD 应用在受理后已被替换")
	}
	return nil
}

func readAppliedDeployment(ctx context.Context, client *argocd.Client, record *model.DeploymentRecord, spec argocd.ApplicationSpec) (map[string]any, error) {
	live, err := client.GetApplicationInProject(ctx, spec.Name, spec.Project)
	if err != nil {
		return nil, errx.ServiceUnavailableDetail("无法读取 ArgoCD 应用: ", err)
	}
	if record.Target != nil {
		if err := checkDeploymentArgoUID(live, record.Target.ArgoUID); err != nil {
			return nil, err
		}
	}
	if _, err := liveDeploymentSource(live, spec, true); err != nil {
		return nil, err
	}
	paramTag := argocd.SpecInfoValue(live, "image.tag")
	if spec.PureGitOps {
		// 纯 GitOps 允许无 image.tag 参数（标准态）或与本次一致的旧在途兼容态，
		// 仅拒绝残留其他版本的覆盖参数
		if paramTag != "" && paramTag != record.ImageTag {
			return nil, errx.Conflict("ArgoCD 仍存在与本次部署不一致的 image.tag 参数覆盖")
		}
	} else if paramTag != record.ImageTag {
		return nil, errx.Conflict("本次部署的目标镜像尚未写入 ArgoCD")
	}
	return live, nil
}

func deploymentArgoWriteError(err error) error {
	var appErr *errx.AppError
	if errors.As(err, &appErr) {
		return err
	}
	if errors.Is(err, argocd.ErrApplicationExists) || errors.Is(err, argocd.ErrConflict) {
		return errx.Conflict("ArgoCD 应用已存在或正在被修改，请核对发布目标后重试")
	}
	return errx.ServiceUnavailableDetail("ArgoCD 调用失败: ", err)
}
