package repository

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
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
// 通知订阅者转写审批申请通知时依赖）。multiStep=true 表示多级审批链：
// 头表审批人是全链并集，申请通知须按「当前步骤」由 approval.step_requested
// 逐级发送，通知订阅者据此跳过本条通用申请通知避免越步/重复
func (r *ApprovalRepository) publishApprovalRequestedTx(tx *gorm.DB, deploymentID string, approvers model.StringList, multiStep bool) error {
	payload := model.JSONValue{
		"approvers": approvers,
	}
	if multiStep {
		payload["multi_step"] = true
	}
	return r.publishEventTx(tx, model.TopicApprovalRequested, deploymentID, payload)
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
		if err := lockCurrentDAGDeploymentAttempt(tx, record.IdempotencyKey); err != nil {
			return err
		}
		if err := guardDeploymentAdmission(tx, record); err != nil {
			return err
		}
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
		if err := r.publishApprovalRequestedTx(tx, record.ID, approval.Approvers, len(steps) > 0); err != nil {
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

// DAG decisions lock run → node before deployment → approval → steps, like retry and cancellation.
func lockPendingDeploymentDecision(tx *gorm.DB, deploymentID string) (*model.DeploymentRecord, *model.DeploymentApproval, error) {
	var record model.DeploymentRecord
	if err := tx.Select("idempotency_key", "status").Take(&record, "id = ?", deploymentID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, model.ErrDeploymentNotFound
		}
		return nil, nil, err
	}
	if record.Status != model.DeploymentStatusPendingApproval {
		return &record, nil, nil
	}
	if err := lockCurrentDAGDeploymentAttempt(tx, record.IdempotencyKey); err != nil {
		return nil, nil, err
	}
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "operator", "status").Take(&record, "id = ?", deploymentID).Error; err != nil {
		return nil, nil, err
	}
	if record.Status != model.DeploymentStatusPendingApproval {
		return &record, nil, nil
	}
	var head model.DeploymentApproval
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&head, "deployment_id = ?", deploymentID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, model.ErrApprovalNotFound
		}
		return nil, nil, err
	}
	if head.Status == model.ApprovalStatusExpired || (head.Status == model.ApprovalStatusPending && !head.ExpiresAt.After(time.Now())) {
		return nil, nil, model.ErrApprovalExpired
	}
	if head.Status != model.ApprovalStatusPending {
		return &record, nil, nil
	}
	return &record, &head, nil
}

// ApproveTx 审批通过 + 部署状态迁移（单事务）：
// 两步写入原子化，避免第二步失败留下永久 pending 审批单（多步写死局）。
// 返回 false 表示审批单已被处理或部署记录不处于 pending_approval；
// 事务内校验审批人与部署发起人（operator）不同：相同返回 ErrCannotApproveOwnDeployment
// 并整体回滚（自审批防护，杜绝「把自己的部署批给自己」的越权路径）。
// 链模式（R22）：校验并推进当前步骤；any 一人通过进下一步，all 全员通过才推进；
// 任一步 reject 即整体 rejected（见 RejectTx）；最后一步完成时头表/部署 → approved。
// 事务内同步发布 approval.approved / approval.step_requested 事件（R27）
func (r *ApprovalRepository) ApproveTx(ctx context.Context, deploymentID, userID, comment string) (bool, error) {
	updated := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		record, head, err := lockPendingDeploymentDecision(tx, deploymentID)
		if err != nil || head == nil {
			return err
		}
		actor, actorRoles, err := authorizeDeploymentDecision(tx, head, userID, model.PermApprovalsApprove)
		if err != nil {
			return err
		}
		approver := actor.Username
		if record.Operator == approver {
			return model.ErrCannotApproveOwnDeployment
		}
		hasSteps, err := hasApprovalStepsTx(tx, head.ID)
		if err != nil {
			return err
		}
		if hasSteps {
			if head.CurrentStep == nil {
				return model.ErrApprovalNotFound
			}
			return r.approveChainStepTx(tx, head, deploymentID, actor, actorRoles, comment, &updated)
		}
		// 单级路径（向后兼容，旧数据不迁移）
		res := tx.Model(&model.DeploymentApproval{}).
			Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
			Updates(approvalHeadUpdates(map[string]any{
				"status":      model.ApprovalStatusApproved,
				"approved_by": approver,
			}, comment))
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

// approvalHeadUpdates 审批头表更新公共字段：updated_at 恒带，comment 非空才写
// （与 RejectTx 的条件写法对齐；通过意见此前在单级/链尾两条路径都被丢弃）
func approvalHeadUpdates(base map[string]any, comment string) map[string]any {
	base["updated_at"] = time.Now()
	if comment != "" {
		base["comment"] = comment
	}
	return base
}

// approveChainStepTx 链模式通过（R22）：在 ApproveTx 事务内执行。
// updated=true 表示「有可观察变化」（步骤完成推进 / 整链通过 / all 模式记录了一票）；
// 部署记录是否进入 approved 以状态转移结果为准
func (r *ApprovalRepository) approveChainStepTx(
	tx *gorm.DB,
	head *model.DeploymentApproval,
	deploymentID string,
	actor *model.User,
	actorRoles []string,
	comment string,
	updated *bool,
) error {
	approver := actor.Username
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
	if !step.ApproverUserIDs.Contains(approver) && !rolesMatchStringList(step.ApproverRoles, actorRoles) {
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
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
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
		Updates(approvalHeadUpdates(map[string]any{
			"status":      model.ApprovalStatusApproved,
			"approved_by": approver,
		}, comment)).Error; err != nil {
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
	if len(list) == 0 {
		return false, nil
	}
	// 按用户有效角色并集统计（显式 user_roles 优先，无分配回退 users.role），与审批资格判定同口径
	var covered int64
	if err := tx.Raw(`
		SELECT COUNT(DISTINCT effective_role) FROM (
			SELECT r.name AS effective_role
			FROM users u
			JOIN user_roles ur ON ur.user_id = u.id
			JOIN roles r ON r.id = ur.role_id AND r.deleted_at IS NULL
			WHERE u.deleted_at IS NULL AND u.username IN ? AND r.name IN ?
			UNION
			SELECT u.role AS effective_role
			FROM users u
			WHERE u.deleted_at IS NULL AND u.username IN ? AND u.role IN ?
			  AND NOT EXISTS (SELECT 1 FROM user_roles ur WHERE ur.user_id = u.id)
		) t
	`, []string(list), uniqRoles, []string(list), uniqRoles).Scan(&covered).Error; err != nil {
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

func rolesMatchStringList(allowed model.StringList, roles []string) bool {
	for _, r := range roles {
		if r != "" && allowed.Contains(r) {
			return true
		}
	}
	return false
}

func actorEffectiveRolesTx(tx *gorm.DB, actor *model.User) ([]string, error) {
	ctx := context.Background()
	if tx.Statement != nil && tx.Statement.Context != nil {
		ctx = tx.Statement.Context
	}
	roles, err := NewRoleRepository(tx).EffectiveRoles(ctx, actor.ID)
	if err != nil {
		return nil, err
	}
	if len(roles) == 0 && actor.Role != "" {
		return []string{actor.Role}, nil
	}
	return roles, nil
}

func authorizeDeploymentDecision(tx *gorm.DB, head *model.DeploymentApproval, userID, permission string) (*model.User, []string, error) {
	actor, err := lockApprovalActorTx(tx, userID, permission)
	if err != nil {
		return nil, nil, err
	}
	actorRoles, err := actorEffectiveRolesTx(tx, actor)
	if err != nil {
		return nil, nil, err
	}
	if !head.Approvers.Contains(actor.Username) && !rolesMatchStringList(head.Approvers, actorRoles) {
		return nil, nil, model.ErrNotAnApprover
	}
	var live bool
	if err := tx.Raw("SELECT ? > clock_timestamp()", head.ExpiresAt).Scan(&live).Error; err != nil {
		return nil, nil, err
	}
	if !live {
		return nil, nil, model.ErrApprovalExpired
	}
	return actor, actorRoles, nil
}

func lockLifecycleAdminTx(tx *gorm.DB, audit *model.AuditLog, permission string) (*model.User, error) {
	if audit == nil || audit.ActorID == nil {
		return nil, errx.Forbidden("仅管理员可核对外部操作回执")
	}
	actor, err := lockApprovalActorTx(tx, *audit.ActorID, permission)
	if errors.Is(err, model.ErrNotAnApprover) {
		return nil, errx.Forbidden("仅管理员可核对外部操作回执")
	}
	if err != nil {
		return nil, err
	}
	isAdmin, rerr := effectiveRoleAllowedTx(tx, actor.ID, model.RoleAdmin)
	if rerr != nil {
		return nil, errx.ServiceUnavailableDetail("角色信息查询失败，请稍后重试", rerr)
	}
	if !isAdmin {
		return nil, errx.Forbidden("仅管理员可核对外部操作回执")
	}
	return actor, nil
}

func recordLifecycleAuditTx(tx *gorm.DB, audit *model.AuditLog, permission string, evidence model.JSONValue) error {
	actor, err := lockLifecycleAdminTx(tx, audit, permission)
	if err != nil {
		return err
	}
	entry := *audit
	entry.ActorUsername, entry.ActorRole = actor.Username, actor.Role
	entry.Detail = make(model.JSONValue, len(audit.Detail)+len(evidence))
	for key, value := range audit.Detail {
		entry.Detail[key] = value
	}
	for key, value := range evidence {
		entry.Detail[key] = value
	}
	return tx.Create(&entry).Error
}

func lockApprovalActorTx(tx *gorm.DB, userID, permission string) (*model.User, error) {
	if userID == "" {
		return nil, model.ErrNotAnApprover
	}
	var actor model.User
	// 同角色分配锁用户行；角色权限编辑则与下方角色行共享锁互斥。
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "username", "role").Take(&actor, "id = ?", userID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrNotAnApprover
		}
		return nil, err
	}
	var links []model.UserRole
	if err := tx.Select("role_id").Where("user_id = ?", actor.ID).Find(&links).Error; err != nil {
		return nil, err
	}
	if len(links) == 0 {
		if slices.Contains(model.BuiltinPermissions(actor.Role), permission) {
			return &actor, nil
		}
		return nil, model.ErrNotAnApprover
	}
	roleIDs := make([]string, 0, len(links))
	for _, link := range links {
		roleIDs = append(roleIDs, link.RoleID)
	}
	var roles []model.Role
	if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id", "permissions").Where("id IN ?", roleIDs).Order("id").Find(&roles).Error; err != nil {
		return nil, err
	}
	for _, role := range roles {
		if role.Permissions.Contains(permission) {
			return &actor, nil
		}
	}
	return nil, model.ErrNotAnApprover
}

// RejectTx 审批拒绝 + 部署状态迁移（单事务，语义同 ApproveTx）；
// 链模式（R22）：任一步 reject 即整体 rejected（当前步骤 + 头表 + 部署记录
// 在同一事务收敛）；事务内同步发布 approval.rejected 事件（R27）
func (r *ApprovalRepository) RejectTx(ctx context.Context, deploymentID, userID, comment string) (bool, error) {
	updated := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, head, err := lockPendingDeploymentDecision(tx, deploymentID)
		if err != nil || head == nil {
			return err
		}
		actor, actorRoles, err := authorizeDeploymentDecision(tx, head, userID, model.PermApprovalsReject)
		if err != nil {
			return err
		}
		updates := map[string]any{
			"status":      model.ApprovalStatusRejected,
			"rejected_by": actor.Username,
			"updated_at":  time.Now(),
		}
		if comment != "" {
			updates["comment"] = comment
		}
		// 链判定按步骤行存在性（同 ApproveTx）
		hasSteps, err := hasApprovalStepsTx(tx, head.ID)
		if err != nil {
			return err
		}
		if hasSteps {
			if head.CurrentStep == nil {
				return model.ErrApprovalNotFound
			}
			if err := r.rejectChainStepTx(tx, head, deploymentID, actor, actorRoles, comment); err != nil {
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
		now := time.Now()
		res2 := tx.Model(&model.DeploymentRecord{}).
			Where("id = ? AND status = ?", deploymentID, model.DeploymentStatusPendingApproval).
			Updates(map[string]any{
				"status":      model.DeploymentStatusRejected,
				"finished_at": now,
				"updated_at":  now,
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
func (r *ApprovalRepository) rejectChainStepTx(tx *gorm.DB, head *model.DeploymentApproval, deploymentID string, actor *model.User, actorRoles []string, comment string) error {
	rejecter := actor.Username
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
	if !step.ApproverUserIDs.Contains(rejecter) && !rolesMatchStringList(step.ApproverRoles, actorRoles) {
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
	now := time.Now()
	if err := closePendingApprovalSteps(tx, []string{head.ID}, model.StepStatusSkipped, now); err != nil {
		return err
	}
	return tx.Model(&model.DeploymentRecord{}).
		Where("id = ? AND status = ?", deploymentID, model.DeploymentStatusPendingApproval).
		Updates(map[string]any{
			"status":      model.DeploymentStatusRejected,
			"finished_at": now,
			"updated_at":  now,
		}).Error
}

func closePendingApprovalSteps(tx *gorm.DB, approvalIDs []string, status string, now time.Time) error {
	if len(approvalIDs) == 0 {
		return nil
	}
	return tx.Model(&model.ApprovalStep{}).
		Where("approval_id IN ? AND status = ?", approvalIDs, model.StepStatusPending).
		Updates(map[string]any{"status": status, "decided_at": now, "updated_at": now}).Error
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

// ExpireOverdue settles the actual expired heads, steps and deployment records in one transaction.
func (r *ApprovalRepository) ExpireOverdue(ctx context.Context, now time.Time) (int64, error) {
	var expired []model.DeploymentApproval
	var rejected int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var candidates []string
		// Match the approval lock order, then recheck both predicates in the UPDATE's fresh snapshot.
		if err := tx.Raw(`
			SELECT d.id FROM deployment_records d JOIN deployment_approvals a ON a.deployment_id = d.id
			WHERE a.deleted_at IS NULL AND a.status = ? AND a.expires_at <= ?
			ORDER BY d.id FOR UPDATE OF d`, model.ApprovalStatusPending, now).Scan(&candidates).Error; err != nil || len(candidates) == 0 {
			return err
		}
		if err := tx.Raw(`
			UPDATE deployment_approvals SET status = ?, updated_at = ?
			WHERE deployment_id IN ? AND deleted_at IS NULL AND status = ? AND expires_at <= ?
			RETURNING id, deployment_id, created_at`,
			model.ApprovalStatusExpired, now, candidates, model.ApprovalStatusPending, now).Scan(&expired).Error; err != nil || len(expired) == 0 {
			return err
		}
		approvalIDs, deploymentIDs := make([]string, 0, len(expired)), make([]string, 0, len(expired))
		for _, head := range expired {
			approvalIDs = append(approvalIDs, head.ID)
			deploymentIDs = append(deploymentIDs, head.DeploymentID)
		}
		if err := closePendingApprovalSteps(tx, approvalIDs, model.StepStatusExpired, now); err != nil {
			return err
		}
		res := tx.Model(&model.DeploymentRecord{}).
			Where("id IN ? AND status = ?", deploymentIDs, model.DeploymentStatusPendingApproval).
			Updates(map[string]any{"status": model.DeploymentStatusRejected, "finished_at": now, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		rejected = res.RowsAffected
		for _, head := range expired {
			if err := r.publishEventTx(tx, model.TopicApprovalExpired, head.DeploymentID, model.JSONValue{
				"status": model.ApprovalStatusExpired,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for range rejected {
		metrics.IncDeploymentResult(model.DeploymentStatusRejected)
	}
	for _, head := range expired {
		metrics.ObserveApprovalWait(now.Sub(head.CreatedAt).Seconds())
	}
	return int64(len(expired)), nil
}
