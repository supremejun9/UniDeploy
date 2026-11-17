package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ApprovalRepository struct {
	db *gorm.DB
	// eventSink 平台事件发布器（R27，可选）：注入后在业务事务内同步发布审批事件；
	// nil 时跳过事件发布（部分测试场景），生产装配必须注入
	eventSink EventSink
}

func NewApprovalRepository(db *gorm.DB) *ApprovalRepository {
	return &ApprovalRepository{db: db}
}

// SetEventSink 注入平台事件发布器（与业务同事务写 platform_events）
func (r *ApprovalRepository) SetEventSink(sink EventSink) {
	r.eventSink = sink
}

// publishEventTx 事务内发布事件：sink 未注入时跳过（发布失败将回滚整个业务事务，
// 事件与业务写入原子一致）
func (r *ApprovalRepository) publishEventTx(tx *gorm.DB, topic string, aggregateID string, payload model.JSONValue) error {
	if r.eventSink == nil {
		return nil
	}
	return r.eventSink.PublishEventTx(tx, topic, model.AggregateApproval, aggregateID, payload)
}

// publishDeploymentCreatedTx 部署记录创建事件（审批路径与业务同事务）。
// app/env 为调用方作用域内已加载的关联，payload 补充应用名/环境名等可读字段，
// 与免审批路径（deployment_service.publishDeploymentEvent）对齐（D9）
func (r *ApprovalRepository) publishDeploymentCreatedTx(tx *gorm.DB, record *model.DeploymentRecord, app *model.Application, env *model.Environment) error {
	payload := model.JSONValue{
		"deployment_id":  record.ID,
		"application_id": record.ApplicationID,
		"environment_id": record.EnvironmentID,
		"image_tag":      record.ImageTag,
		"operator":       record.Operator,
		"status":         record.Status,
		"namespace":      record.Namespace,
	}
	if app != nil {
		payload["application_name"] = app.Name
	} else {
		payload["application_name"] = record.AppName()
	}
	if env != nil {
		payload["environment_name"] = env.Name
	}
	if record.RollbackFrom != nil {
		payload["rollback_from"] = *record.RollbackFrom
	}
	return r.publishEventTx(tx, model.TopicDeploymentCreated, record.ID, payload)
}

// publishApprovalRequestedTx 审批申请事件（审批人列表随 payload 携带，
// 通知订阅者转写审批申请通知时依赖）
func (r *ApprovalRepository) publishApprovalRequestedTx(tx *gorm.DB, deploymentID string, approvers model.StringList) error {
	return r.publishEventTx(tx, model.TopicApprovalRequested, deploymentID, model.JSONValue{
		"approvers": approvers,
	})
}

func (r *ApprovalRepository) Create(ctx context.Context, approval *model.DeploymentApproval) error {
	return r.db.WithContext(ctx).Create(approval).Error
}

// CreateWithDeploymentTx 部署记录 + 审批单原子创建（单事务）：
// 审批单创建失败时整体回滚，避免留下无审批单的 pending_approval 孤儿记录
// （孤儿会持续占用 app+env 在途部署唯一互斥索引，且不被审批超时扫描器覆盖）。
// buildApproval 在部署记录插入后调用（此时 record.ID 已由 BeforeCreate 生成）。
// steps 非空时（R22 多级审批）在同一事务展开写入步骤链并置头表 current_step 为首步；
// 事务内同步发布 deployment.created / approval.requested（+链模式的首步
// approval.step_requested）事件，事件发布失败随业务整体回滚，不产生幽灵事件
func (r *ApprovalRepository) CreateWithDeploymentTx(
	ctx context.Context,
	record *model.DeploymentRecord,
	buildApproval func(record *model.DeploymentRecord) *model.DeploymentApproval,
	app *model.Application,
	env *model.Environment,
	steps ...model.ApprovalStep,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(record).Error; err != nil {
			return err
		}
		approval := buildApproval(record)
		if len(steps) > 0 {
			first := steps[0].StepOrder
			approval.CurrentStep = &first
		}
		if err := tx.Create(approval).Error; err != nil {
			return err
		}
		if err := r.publishDeploymentCreatedTx(tx, record, app, env); err != nil {
			return err
		}
		if err := r.publishApprovalRequestedTx(tx, record.ID, approval.Approvers); err != nil {
			return err
		}
		// R22：展开写入步骤链并通知首步审批人
		if len(steps) > 0 {
			for i := range steps {
				steps[i].ApprovalID = approval.ID
			}
			if err := tx.Create(&steps).Error; err != nil {
				return err
			}
			if err := r.publishStepRequestedTx(tx, record.ID, &steps[0]); err != nil {
				return err
			}
		}
		return nil
	})
}

// publishStepRequestedTx 步骤开始事件：通知该步审批人（roles 原样随 payload 携带）
func (r *ApprovalRepository) publishStepRequestedTx(tx *gorm.DB, deploymentID string, step *model.ApprovalStep) error {
	return r.publishEventTx(tx, model.TopicApprovalStepRequested, deploymentID, model.JSONValue{
		"step":      step.StepOrder,
		"mode":      step.Mode,
		"approvers": step.ApproverUserIDs,
		"roles":     step.ApproverRoles,
	})
}

// ExpireOrphanPendingApprovals 清理「无审批单的 pending_approval 孤儿部署记录」：
// 异常路径可能留下无审批单的 pending_approval 记录，持续占用并发互斥唯一索引；
// 超过 olderThan 仍未关联（未软删的）审批单的记录判定为孤儿，置为 rejected。
func (r *ApprovalRepository) ExpireOrphanPendingApprovals(ctx context.Context, now time.Time, olderThan time.Duration) (int64, error) {
	res := r.db.WithContext(ctx).Exec(`
		UPDATE deployment_records SET status = ?, updated_at = ?
		WHERE status = ? AND created_at < ?
		  AND NOT EXISTS (
			SELECT 1 FROM deployment_approvals a
			WHERE a.deployment_id = deployment_records.id AND a.deleted_at IS NULL
		  )
	`, model.DeploymentStatusRejected, now, model.DeploymentStatusPendingApproval, now.Add(-olderThan))
	if res.Error == nil && res.RowsAffected > 0 {
		metrics.IncDeploymentResult(model.DeploymentStatusRejected)
	}
	return res.RowsAffected, res.Error
}

func (r *ApprovalRepository) FindByDeploymentID(ctx context.Context, deploymentID string) (*model.DeploymentApproval, error) {
	var approval model.DeploymentApproval
	if err := r.db.WithContext(ctx).
		Where("deployment_id = ?", deploymentID).
		First(&approval).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrApprovalNotFound
		}
		return nil, err
	}
	return &approval, nil
}

// FindStepsByApproval 审批链步骤（R22，按 step_order 升序）
func (r *ApprovalRepository) FindStepsByApproval(ctx context.Context, approvalID string) ([]model.ApprovalStep, error) {
	steps := make([]model.ApprovalStep, 0, 4)
	err := r.db.WithContext(ctx).
		Where("approval_id = ?", approvalID).
		Order("step_order ASC").
		Find(&steps).Error
	return steps, err
}

// Approve 审批通过（仅 pending 可操作）
func (r *ApprovalRepository) Approve(ctx context.Context, deploymentID string, approver string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.DeploymentApproval{}).
		Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
		Updates(map[string]any{
			"status":      model.ApprovalStatusApproved,
			"approved_by": approver,
			"updated_at":  time.Now(),
		})
	return res.RowsAffected > 0, res.Error
}

// Reject 审批拒绝（仅 pending 可操作）
func (r *ApprovalRepository) Reject(ctx context.Context, deploymentID string, rejecter string, comment string) (bool, error) {
	updates := map[string]any{
		"status":      model.ApprovalStatusRejected,
		"rejected_by": rejecter,
		"updated_at":  time.Now(),
	}
	if comment != "" {
		updates["comment"] = comment
	}
	res := r.db.WithContext(ctx).Model(&model.DeploymentApproval{}).
		Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
		Updates(updates)
	return res.RowsAffected > 0, res.Error
}

// ApproveTx 审批通过 + 部署状态迁移（单事务）：
// 两步写入原子化，避免第二步失败留下永久 pending 审批单（多步写死局）。
// 返回 false 表示审批单已被处理或部署记录不处于 pending_approval；
// 事务内校验审批人与部署发起人（operator）不同：相同返回 ErrCannotApproveOwnDeployment
// 并整体回滚（自审批防护，杜绝「把自己的部署批给自己」的越权路径）。
// 链模式（R22）：校验并推进当前步骤；any 一人通过进下一步，all 全员通过才推进；
// 任一步 reject 即整体 rejected（见 RejectTx）；最后一步完成时头表/部署 → approved。
// 事务内同步发布 approval.approved / approval.step_requested 事件（R27）
func (r *ApprovalRepository) ApproveTx(ctx context.Context, deploymentID string, approver string, comment string) (bool, error) {
	updated := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 行锁读取部署记录：与后续状态更新同一事务，operator 校验与状态迁移间无竞态窗口
		var record model.DeploymentRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "operator").
			Where("id = ?", deploymentID).
			First(&record).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return model.ErrDeploymentNotFound
			}
			return err
		}
		if record.Operator == approver {
			return model.ErrCannotApproveOwnDeployment
		}
		// 行锁读取审批头表：status 与 current_step 判定基于锁后最新值
		var head model.DeploymentApproval
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("deployment_id = ?", deploymentID).
			First(&head).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return model.ErrApprovalNotFound
			}
			return err
		}
		if head.Status != model.ApprovalStatusPending {
			return nil
		}
		// 3.7: 链判定按步骤行存在性——current_step 值不可信（数据旁路写入
		// order=0 首步时 *CurrentStep > 0 不成立，整链退化单级审批）
		hasSteps, err := hasApprovalStepsTx(tx, head.ID)
		if err != nil {
			return err
		}
		if hasSteps {
			return r.approveChainStepTx(tx, &head, deploymentID, approver, comment, &updated)
		}
		// 单级路径（向后兼容，旧数据不迁移）
		res := tx.Model(&model.DeploymentApproval{}).
			Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
			Updates(map[string]any{
				"status":      model.ApprovalStatusApproved,
				"approved_by": approver,
				"updated_at":  time.Now(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		res2 := tx.Model(&model.DeploymentRecord{}).
			Where("id = ? AND status = ?", deploymentID, model.DeploymentStatusPendingApproval).
			Updates(map[string]any{
				"status":     model.DeploymentStatusApproved,
				"updated_at": time.Now(),
			})
		if res2.Error != nil {
			return res2.Error
		}
		updated = res2.RowsAffected > 0
		// R13：审批等待时长打点（创建 → 批准）
		if updated {
			observeApprovalWaitTx(tx, deploymentID)
			if err := r.publishEventTx(tx, model.TopicApprovalApproved, deploymentID, model.JSONValue{
				"status":  model.ApprovalStatusApproved,
				"comment": comment,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated, nil
}

// approveChainStepTx 链模式通过（R22）：在 ApproveTx 事务内执行。
// updated=true 表示「有可观察变化」（步骤完成推进 / 整链通过 / all 模式记录了一票）；
// 部署记录是否进入 approved 以状态转移结果为准
func (r *ApprovalRepository) approveChainStepTx(
	tx *gorm.DB,
	head *model.DeploymentApproval,
	deploymentID string,
	approver string,
	comment string,
	updated *bool,
) error {
	// 锁定当前步骤行：与并发 approve / reject 串行化
	var step model.ApprovalStep
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("approval_id = ? AND step_order = ? AND status = ?",
			head.ID, *head.CurrentStep, model.StepStatusPending).
		First(&step).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil // 无 pending 当前步骤：审批单已收敛，等价于重复处理
		}
		return err
	}
	// 审批人校验：username 在步骤 user_ids 中，或用户角色在步骤 roles 中
	role, err := userRoleByUsernameTx(tx, approver)
	if err != nil {
		return err
	}
	if !step.ApproverUserIDs.Contains(approver) && !step.ApproverRoles.Contains(role) {
		return model.ErrNotAnApprover
	}

	// all 模式累积通过成员；any 模式一人通过即整步完成
	done := true
	list := step.ApprovedByList
	if list == nil {
		list = model.StringList{}
	}
	if step.Mode == model.StepModeAll {
		if !list.Contains(approver) {
			list = append(list, approver)
		}
		var err error
		done, err = allStepMembersDoneTx(tx, step, list)
		if err != nil {
			return err
		}
	}

	stepUpdates := map[string]any{
		"approved_by_list": list,
		"updated_at":       time.Now(),
	}
	if done {
		stepUpdates["status"] = model.StepStatusApproved
		stepUpdates["decided_by"] = approver
		stepUpdates["decided_at"] = time.Now()
		if comment != "" {
			stepUpdates["comment"] = comment
		}
	}
	res := tx.Model(&model.ApprovalStep{}).
		Where("id = ? AND status = ?", step.ID, model.StepStatusPending).
		Updates(stepUpdates)
	if res.Error != nil {
		return res.Error
	}
	*updated = true
	if !done {
		// all 模式记录一票但未满足全员：链不推进，部署保持 pending_approval
		return nil
	}

	// 推进到下一步（status=pending 的最小 step_order 中大于当前的）
	var next model.ApprovalStep
	err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("approval_id = ? AND step_order > ? AND status = ?",
			head.ID, step.StepOrder, model.StepStatusPending).
		Order("step_order ASC").
		First(&next).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// 最后一步完成：头表 → approved，部署 → approved
		return r.finalizeChainApprovalTx(tx, head, deploymentID, approver, comment)
	}
	if err != nil {
		return err
	}
	if err := tx.Model(&model.DeploymentApproval{}).
		Where("id = ? AND status = ?", head.ID, model.ApprovalStatusPending).
		Updates(map[string]any{
			"current_step": next.StepOrder,
			"updated_at":   time.Now(),
		}).Error; err != nil {
		return err
	}
	return r.publishStepRequestedTx(tx, deploymentID, &next)
}

// finalizeChainApprovalTx 链收尾：头表 → approved，部署 → approved，发布整链通过事件
func (r *ApprovalRepository) finalizeChainApprovalTx(tx *gorm.DB, head *model.DeploymentApproval, deploymentID string, approver string, comment string) error {
	if err := tx.Model(&model.DeploymentApproval{}).
		Where("id = ? AND status = ?", head.ID, model.ApprovalStatusPending).
		Updates(map[string]any{
			"status":      model.ApprovalStatusApproved,
			"approved_by": approver,
			"updated_at":  time.Now(),
		}).Error; err != nil {
		return err
	}
	res2 := tx.Model(&model.DeploymentRecord{}).
		Where("id = ? AND status = ?", deploymentID, model.DeploymentStatusPendingApproval).
		Updates(map[string]any{
			"status":     model.DeploymentStatusApproved,
			"updated_at": time.Now(),
		})
	if res2.Error != nil {
		return res2.Error
	}
	if res2.RowsAffected > 0 {
		observeApprovalWaitTx(tx, deploymentID)
		return r.publishEventTx(tx, model.TopicApprovalApproved, deploymentID, model.JSONValue{
			"status":  model.ApprovalStatusApproved,
			"comment": comment,
		})
	}
	return nil
}

// allStepMembersDoneTx all 模式完成判定（事务内）：
// 全部 user_ids 已通过，且每个 role 至少有一名通过者（按 users 表回查通过者角色）
func allStepMembersDoneTx(tx *gorm.DB, step model.ApprovalStep, list model.StringList) (bool, error) {
	for _, u := range step.ApproverUserIDs {
		if !list.Contains(u) {
			return false, nil
		}
	}
	if len(step.ApproverRoles) == 0 {
		return true, nil
	}
	// 去重角色列表
	uniqRoles := make([]string, 0, len(step.ApproverRoles))
	seen := map[string]struct{}{}
	for _, r := range step.ApproverRoles {
		if _, dup := seen[r]; dup {
			continue
		}
		seen[r] = struct{}{}
		uniqRoles = append(uniqRoles, r)
	}
	var covered int64
	if err := tx.Model(&model.User{}).
		Where("username IN ? AND role IN ?", []string(list), uniqRoles).
		Distinct("role").
		Count(&covered).Error; err != nil {
		return false, err
	}
	return int(covered) == len(uniqRoles), nil
}

// hasApprovalStepsTx 判定审批单是否存在步骤链行（3.7 链模式判定依据：
// current_step 值可能被数据旁路的 order=0 首步置为 0，不可作为链判定）
func hasApprovalStepsTx(tx *gorm.DB, approvalID string) (bool, error) {
	var n int64
	if err := tx.Model(&model.ApprovalStep{}).
		Where("approval_id = ?", approvalID).
		Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// userRoleByUsernameTx 事务内按用户名回查角色（审批步骤 roles 匹配用）
func userRoleByUsernameTx(tx *gorm.DB, username string) (string, error) {
	var user model.User
	if err := tx.Select("role").
		Where("username = ?", username).
		First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", model.ErrNotAnApprover
		}
		return "", err
	}
	return user.Role, nil
}

// RejectTx 审批拒绝 + 部署状态迁移（单事务，语义同 ApproveTx）；
// 链模式（R22）：任一步 reject 即整体 rejected（当前步骤 + 头表 + 部署记录
// 在同一事务收敛）；事务内同步发布 approval.rejected 事件（R27）
func (r *ApprovalRepository) RejectTx(ctx context.Context, deploymentID string, rejecter string, comment string) (bool, error) {
	updated := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{
			"status":      model.ApprovalStatusRejected,
			"rejected_by": rejecter,
			"updated_at":  time.Now(),
		}
		if comment != "" {
			updates["comment"] = comment
		}
		// 行锁读取审批头表：区分单级 / 链模式
		var head model.DeploymentApproval
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("deployment_id = ?", deploymentID).
			First(&head).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return model.ErrApprovalNotFound
			}
			return err
		}
		if head.Status != model.ApprovalStatusPending {
			return nil
		}
		// 3.7: 链判定按步骤行存在性（同 ApproveTx）
		hasSteps, err := hasApprovalStepsTx(tx, head.ID)
		if err != nil {
			return err
		}
		if hasSteps {
			if err := r.rejectChainStepTx(tx, &head, deploymentID, rejecter, comment); err != nil {
				return err
			}
			updated = true
			metrics.IncDeploymentResult(model.DeploymentStatusRejected)
			observeApprovalWaitTx(tx, deploymentID)
			return r.publishEventTx(tx, model.TopicApprovalRejected, deploymentID, model.JSONValue{
				"status":  model.ApprovalStatusRejected,
				"comment": comment,
			})
		}
		// 单级路径（向后兼容）
		res := tx.Model(&model.DeploymentApproval{}).
			Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
			Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		res2 := tx.Model(&model.DeploymentRecord{}).
			Where("id = ? AND status = ?", deploymentID, model.DeploymentStatusPendingApproval).
			Updates(map[string]any{
				"status":     model.DeploymentStatusRejected,
				"updated_at": time.Now(),
			})
		if res2.Error != nil {
			return res2.Error
		}
		if res2.RowsAffected > 0 {
			metrics.IncDeploymentResult(model.DeploymentStatusRejected)
		}
		updated = res2.RowsAffected > 0
		// R13：审批等待时长打点（创建 → 拒绝）
		if updated {
			observeApprovalWaitTx(tx, deploymentID)
			if err := r.publishEventTx(tx, model.TopicApprovalRejected, deploymentID, model.JSONValue{
				"status":  model.ApprovalStatusRejected,
				"comment": comment,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated, nil
}

// rejectChainStepTx 链模式拒绝（R22）：校验拒绝者是当前步骤审批人后，
// 当前步骤 → rejected、头表 → rejected、部署记录 → rejected（同一事务）
func (r *ApprovalRepository) rejectChainStepTx(tx *gorm.DB, head *model.DeploymentApproval, deploymentID string, rejecter string, comment string) error {
	var step model.ApprovalStep
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("approval_id = ? AND step_order = ? AND status = ?",
			head.ID, *head.CurrentStep, model.StepStatusPending).
		First(&step).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.ErrApprovalNotFound
		}
		return err
	}
	role, err := userRoleByUsernameTx(tx, rejecter)
	if err != nil {
		return err
	}
	if !step.ApproverUserIDs.Contains(rejecter) && !step.ApproverRoles.Contains(role) {
		return model.ErrNotAnApprover
	}
	stepUpdates := map[string]any{
		"status":     model.StepStatusRejected,
		"decided_by": rejecter,
		"decided_at": time.Now(),
		"updated_at": time.Now(),
	}
	if comment != "" {
		stepUpdates["comment"] = comment
	}
	if err := tx.Model(&model.ApprovalStep{}).
		Where("id = ? AND status = ?", step.ID, model.StepStatusPending).
		Updates(stepUpdates).Error; err != nil {
		return err
	}
	headUpdates := map[string]any{
		"status":      model.ApprovalStatusRejected,
		"rejected_by": rejecter,
		"updated_at":  time.Now(),
	}
	if comment != "" {
		headUpdates["comment"] = comment
	}
	if err := tx.Model(&model.DeploymentApproval{}).
		Where("id = ? AND status = ?", head.ID, model.ApprovalStatusPending).
		Updates(headUpdates).Error; err != nil {
		return err
	}
	return tx.Model(&model.DeploymentRecord{}).
		Where("id = ? AND status = ?", deploymentID, model.DeploymentStatusPendingApproval).
		Updates(map[string]any{
			"status":     model.DeploymentStatusRejected,
			"updated_at": time.Now(),
		}).Error
}

// observeApprovalWaitTx 在事务内回查审批单创建时间并打点等待时长；
// 查询失败仅跳过打点，不影响审批主流程
func observeApprovalWaitTx(tx *gorm.DB, deploymentID string) {
	var approval model.DeploymentApproval
	if err := tx.Select("created_at").
		Where("deployment_id = ?", deploymentID).
		First(&approval).Error; err != nil {
		return
	}
	metrics.ObserveApprovalWait(time.Since(approval.CreatedAt).Seconds())
}

// ExpireOverdue 将超时审批单标记为 expired，并同步将关联部署记录置为 rejected（单事务）；
// 返回实际被置为 expired 的审批单数量
func (r *ApprovalRepository) ExpireOverdue(ctx context.Context, now time.Time) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var approvals []model.DeploymentApproval
		if err := tx.
			Where("status = ? AND expires_at < ?", model.ApprovalStatusPending, now).
			Find(&approvals).Error; err != nil {
			return err
		}
		if len(approvals) == 0 {
			return nil
		}
		// 审批单 → expired（status 守卫防竞态覆盖，见 ExpireApprovals）；
		// RETURNING 收集实际过期的单据 ID，仅对真实过期的单发布 approval.expired 事件
		expiredIDs, err := expireApprovalsReturning(tx, approvalIDs(approvals), now)
		if err != nil {
			return err
		}
		deploymentIDs := make([]string, 0, len(approvals))
		for _, a := range approvals {
			deploymentIDs = append(deploymentIDs, a.DeploymentID)
		}
		// 部署记录 → rejected（仅 pending_approval 可标记，避免覆盖其他状态；
		// 与上面同竞态：间隙中被批准的部署记录已是 approved，状态守卫使其跳过）
		res2 := tx.Model(&model.DeploymentRecord{}).
			Where("id IN ? AND status = ?", deploymentIDs, model.DeploymentStatusPendingApproval).
			Updates(map[string]any{
				"status":     model.DeploymentStatusRejected,
				"updated_at": time.Now(),
			})
		if res2.Error != nil {
			return res2.Error
		}
		if res2.RowsAffected > 0 {
			metrics.IncDeploymentResult(model.DeploymentStatusRejected)
		}
		// 以守卫后的实际过期数为准（READ COMMITTED 下部分单据可能在间隙中被批准）
		count = int64(len(expiredIDs))
		// R27：对实际过期的审批单发布事件（与过期写入同一事务）
		for _, id := range expiredIDs {
			if err := r.publishEventTx(tx, model.TopicApprovalExpired, id, model.JSONValue{
				"status": model.ApprovalStatusExpired,
			}); err != nil {
				return err
			}
		}
		// R13：审批等待时长打点（创建 → 超时收敛）。
		// 仅在全量过期（无竞态间隙）时打点，避免部分过期时无法确定哪些单被收敛而误记
		if count == int64(len(approvals)) {
			for _, a := range approvals {
				metrics.ObserveApprovalWait(now.Sub(a.CreatedAt).Seconds())
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// ExpireApprovals 在给定事务中将指定审批单置为 expired（生产 ExpireOverdue 与
// 竞态回归测试共用同一实现）。UPDATE 带 status='pending' 守卫：
// READ COMMITTED 下 ExpireOverdue 的 SELECT 与 UPDATE 之间，ApproveTx 可能已把
// 审批单置为 approved 并提交，无守卫的 id IN 更新会把已批准的单覆盖为 expired
// （EvalPlanQual 会按最新已提交行重估 WHERE）。守卫使已处理的单被跳过，
// RowsAffected 仅统计真正过期的单，调用方据此返回准确的过期计数
func ExpireApprovals(tx *gorm.DB, ids []string, now time.Time) (int64, error) {
	expired, err := expireApprovalsReturning(tx, ids, now)
	return int64(len(expired)), err
}

// expireApprovalsReturning ExpireApprovals 的 RETURNING 版本：返回实际被置为
// expired 的审批单 ID（竞态间隙中已被处理的单不会出现），供过期事件发布精确对齐
func expireApprovalsReturning(tx *gorm.DB, ids []string, now time.Time) ([]string, error) {
	var expiredIDs []string
	err := tx.Raw(`
		UPDATE deployment_approvals SET status = ?, updated_at = ?
		WHERE id IN ? AND status = ?
		RETURNING id`,
		model.ApprovalStatusExpired, time.Now(), ids, model.ApprovalStatusPending,
	).Scan(&expiredIDs).Error
	return expiredIDs, err
}

func approvalIDs(approvals []model.DeploymentApproval) []string {
	ids := make([]string, 0, len(approvals))
	for _, a := range approvals {
		ids = append(ids, a.ID)
	}
	return ids
}
