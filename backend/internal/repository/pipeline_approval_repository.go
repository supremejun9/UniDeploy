package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/pkg/errx"
)

// PipelineApprovalFilter DAG 节点审批单分页查询条件（供统一「待审批」中心与角标计数）
type PipelineApprovalFilter struct {
	Status        string
	MemberUserID  string
	MemberIsAdmin bool
	Page          int
	PageSize      int
}

// PipelineApprovalItem 带运行/应用/节点上下文的 DAG 审批单行
type PipelineApprovalItem struct {
	ID              string           `json:"id"`
	RunID           string           `json:"run_id"`
	NodeRunID       string           `json:"node_run_id"`
	Attempt         int              `json:"attempt"`
	Status          string           `json:"status"`
	Approvers       model.StringList `json:"approvers"`
	ApprovedBy      *string          `json:"approved_by"`
	RejectedBy      *string          `json:"rejected_by"`
	Comment         *string          `json:"comment"`
	ExpiresAt       time.Time        `json:"expires_at"`
	CreatedAt       time.Time        `json:"created_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
	ApplicationID   string           `json:"application_id"`
	ApplicationName string           `json:"application_name"`
	NodeName        string           `json:"node_name"`
	TriggeredBy     string           `json:"triggered_by"`
	RunStatus       string           `json:"run_status"`
}

// PipelineApprovalPage DAG 审批单分页结果
type PipelineApprovalPage struct {
	Items    []PipelineApprovalItem `json:"items"`
	Total    int64                  `json:"total"`
	Page     int                    `json:"page"`
	PageSize int                    `json:"page_size"`
}

type PipelineApprovalRepository struct {
	db        *gorm.DB
	eventSink EventSink
}

func (r *PipelineApprovalRepository) SetEventSink(sink EventSink) { r.eventSink = sink }

func NewPipelineApprovalRepository(db *gorm.DB) *PipelineApprovalRepository {
	return &PipelineApprovalRepository{db: db}
}

func (r *PipelineApprovalRepository) FindByNodeRunID(ctx context.Context, nodeRunID string) (*model.PipelineApproval, error) {
	var approval model.PipelineApproval
	err := r.db.WithContext(ctx).Take(&approval, "node_run_id = ?", nodeRunID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, model.ErrApprovalNotFound
	}
	return &approval, err
}

// OpenForAttempt reuses a decision only on replay of the same execution attempt.
func (r *PipelineApprovalRepository) OpenForAttempt(ctx context.Context, desired *model.PipelineApproval, lease pipeline.RunLease) (*model.PipelineApproval, bool, error) {
	var approval model.PipelineApproval
	var opened bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockApprovalNodeTx(tx, desired.RunID, desired.NodeRunID, desired.Attempt, &lease); err != nil {
			return err
		}
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&approval, "node_run_id = ? AND run_id = ?", desired.NodeRunID, desired.RunID).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			approval = *desired
			opened = true
			return tx.Create(&approval).Error
		case err != nil:
			return err
		case approval.Attempt == desired.Attempt:
			return nil
		case approval.Attempt > desired.Attempt:
			return model.ErrApprovalNotCurrent
		}
		opened = true
		return tx.Model(&approval).Clauses(clause.Returning{}).Updates(map[string]any{
			"attempt": desired.Attempt, "approvers": desired.Approvers, "expires_at": desired.ExpiresAt,
			"status": model.ApprovalStatusPending, "approved_by": nil, "rejected_by": nil, "comment": nil,
		}).Error
	})
	return &approval, opened && err == nil, err
}

func (r *PipelineApprovalRepository) Decide(ctx context.Context, runID, nodeRunID string, attempt int, decision, userID, comment string) (*model.PipelineApproval, error) {
	var approval model.PipelineApproval
	var expired bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		run, err := lockApprovalRunTx(tx, runID)
		if err != nil {
			return err
		}
		permission := model.PermApprovalsApprove
		if decision == model.ApprovalStatusRejected {
			permission = model.PermApprovalsReject
		}
		actor, err := lockApprovalActorTx(tx, userID, permission)
		if err != nil {
			return err
		}
		appID, err := requireApprovalMembershipTx(tx, run.PipelineID, actor)
		if err != nil {
			return err
		}
		if err := checkApprovalNodeTx(tx, run, nodeRunID, attempt, nil); err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&approval, "node_run_id = ? AND run_id = ?", nodeRunID, runID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return model.ErrApprovalNotFound
			}
			return err
		}
		if approval.Attempt != attempt {
			return model.ErrApprovalNotCurrent
		}
		if !approval.Approvers.Contains(actor.Username) && !approval.Approvers.Contains(actor.Role) {
			return model.ErrNotAnApprover
		}
		if decision == model.ApprovalStatusApproved && run.TriggeredBy == actor.Username {
			return model.ErrCannotApproveOwnRun
		}
		if approval.Status == model.ApprovalStatusExpired {
			return model.ErrApprovalExpired
		}
		if approval.Status != model.ApprovalStatusPending {
			return model.ErrApprovalNotCurrent
		}
		expired, err = expirePipelineApprovalTx(tx, &approval)
		if err != nil || expired {
			return err
		}
		updates := map[string]any{"status": decision, "comment": comment}
		switch decision {
		case model.ApprovalStatusApproved:
			updates["approved_by"] = actor.Username
		case model.ApprovalStatusRejected:
			updates["rejected_by"] = actor.Username
		default:
			return errors.New("invalid pipeline approval decision")
		}
		// Check the deadline at the decision write as well, not at transaction start.
		res := tx.Model(&approval).Clauses(clause.Returning{}).Where("expires_at > clock_timestamp()").Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			if decision != model.ApprovalStatusRejected {
				return nil
			}
			// The rejection must survive owner exit or cancellation before the next poll.
			rejectReason := strings.TrimSpace(comment)
			summary := fmt.Sprintf("审批被 %s 拒绝", actor.Username)
			if rejectReason != "" {
				summary = fmt.Sprintf("审批被 %s 拒绝：%s", actor.Username, rejectReason)
			}
			failureDetail := model.FailureDetail{
				Stage:      "人工审批",
				Category:   "rejected",
				Summary:    summary,
				Evidence:   rejectReason,
				Source:     model.SourcePlatform,
				OccurredAt: time.Now(),
			}
			if err := tx.Model(&model.PipelineRunNode{}).Where("id = ?", nodeRunID).Updates(map[string]any{
				"status": model.NodeStatusFailed, "finished_at": gorm.Expr("clock_timestamp()"), "external_ref": approval.ID,
				"duration_seconds": gorm.Expr("GREATEST(0, EXTRACT(EPOCH FROM (clock_timestamp() - COALESCE(started_at, created_at)))::int)"),
				"failure_detail":   failureDetail,
				"log_snapshot":     gorm.Expr("RIGHT(COALESCE(log_snapshot, '') || ?, ?)", "[失败] "+summary+"\n", logSnapshotMaxChars),
			}).Error; err != nil {
				return err
			}
			if r.eventSink != nil {
				return publishDAGNodeStatusTx(tx, r.eventSink, runID, appID, nodeRunID, model.NodeStatusFailed)
			}
			return nil
		}
		expired, err = expirePipelineApprovalTx(tx, &approval)
		if err == nil && !expired {
			return model.ErrApprovalNotCurrent
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if expired {
		return nil, model.ErrApprovalExpired
	}
	return &approval, nil
}

func (r *PipelineApprovalRepository) ExpireForAttempt(ctx context.Context, approval *model.PipelineApproval, lease pipeline.RunLease) (bool, error) {
	var expired bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockApprovalNodeTx(tx, approval.RunID, approval.NodeRunID, approval.Attempt, &lease); err != nil {
			return err
		}
		var err error
		expired, err = expirePipelineApprovalTx(tx, approval)
		return err
	})
	return expired && err == nil, err
}

func expirePipelineApprovalTx(tx *gorm.DB, approval *model.PipelineApproval) (bool, error) {
	res := tx.Model(&model.PipelineApproval{}).Where("id = ? AND attempt = ? AND status = ? AND expires_at <= clock_timestamp()",
		approval.ID, approval.Attempt, model.ApprovalStatusPending).Update("status", model.ApprovalStatusExpired)
	return res.RowsAffected == 1, res.Error
}

// Lock in the same order as cancellation, retry and run convergence: run, node, approval.
func lockApprovalNodeTx(tx *gorm.DB, runID, nodeRunID string, attempt int, lease *pipeline.RunLease) (*model.PipelineRun, error) {
	run, err := lockApprovalRunTx(tx, runID)
	if err != nil {
		return nil, err
	}
	return run, checkApprovalNodeTx(tx, run, nodeRunID, attempt, lease)
}

func lockApprovalRunTx(tx *gorm.DB, runID string) (*model.PipelineRun, error) {
	var run model.PipelineRun
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "pipeline_id", "provider", "status", "cancel_requested", "triggered_by", "lease_owner", "lease_generation").
		Take(&run, "id = ?", runID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineRunNotFound
		}
		return nil, err
	}
	return &run, nil
}

func requireApprovalMembershipTx(tx *gorm.DB, pipelineID string, actor *model.User) (string, error) {
	var definition model.Pipeline
	if err := tx.Select("application_id").Take(&definition, "id = ?", pipelineID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", model.ErrPipelineRunNotFound
		}
		return "", err
	}
	isAdmin, roleErr := effectiveRoleAllowedTx(tx, actor.ID, model.RoleAdmin)
	if roleErr != nil {
		return "", errx.ServiceUnavailableDetail("角色信息查询失败，请稍后重试", roleErr)
	}
	if !isAdmin {
		// Do not take the app lock: retry and deletion take it before the run lock.
		var member model.ApplicationMember
		err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id").Take(&member,
			"application_id = ? AND user_id = ?", definition.ApplicationID, actor.ID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", model.ErrPipelineRunNotFound
		}
		if err != nil {
			return "", err
		}
	}
	return definition.ApplicationID, nil
}

func checkApprovalNodeTx(tx *gorm.DB, run *model.PipelineRun, nodeRunID string, attempt int, lease *pipeline.RunLease) error {
	var node model.PipelineRunNode
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "status", "attempt").
		Take(&node, "id = ? AND run_id = ? AND node_type = ?", nodeRunID, run.ID, model.NodeTypeApproval).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.ErrPipelineRunNodeNotFound
		}
		return err
	}
	if lease != nil && (lease.Owner == "" || run.LeaseOwner != lease.Owner || run.LeaseGeneration != lease.Generation) {
		return pipeline.ErrLeaseLost
	}
	if run.Provider != model.PipelineProviderDAG || run.Status != model.PipelineRunStatusRunning || run.CancelRequested || node.Status != model.NodeStatusRunning || node.Attempt != attempt {
		return model.ErrApprovalNotCurrent
	}
	return nil
}

// List 分页查询 DAG 流水线审批单（统一待审批中心数据源）：
//   - status=pending 时与 checkApprovalNodeTx 同口径，仅返回运行中、当前轮次、未取消且未过期的真实待审批单；
//   - R01 应用成员隔离：非 admin 仅返回其参与应用的审批单（与 requireApprovalMembershipTx 同口径）。
func (r *PipelineApprovalRepository) List(ctx context.Context, filter PipelineApprovalFilter) (*PipelineApprovalPage, error) {
	page := ClampPage(filter.Page)
	pageSize := ClampPageSize(filter.PageSize, 20, 100)

	base := r.db.WithContext(ctx).
		Table("pipeline_approvals pa").
		Joins("JOIN pipeline_runs pr ON pr.id = pa.run_id").
		Joins("JOIN pipelines p ON p.id = pr.pipeline_id AND p.deleted_at IS NULL").
		Joins("JOIN pipeline_run_nodes prn ON prn.id = pa.node_run_id").
		Joins("LEFT JOIN applications a ON a.id = p.application_id")

	if filter.Status != "" {
		base = base.Where("pa.status = ?", filter.Status)
		if filter.Status == model.ApprovalStatusPending {
			base = base.Where(
				"pr.provider = ? AND pr.status = ? AND pr.cancel_requested = FALSE AND prn.status = ? AND pa.attempt = prn.attempt AND pa.expires_at > clock_timestamp()",
				model.PipelineProviderDAG,
				model.PipelineRunStatusRunning,
				model.NodeStatusRunning,
			)
		}
	}
	if !filter.MemberIsAdmin {
		if filter.MemberUserID == "" {
			return &PipelineApprovalPage{Items: []PipelineApprovalItem{}, Total: 0, Page: page, PageSize: pageSize}, nil
		}
		base = base.Where(
			"EXISTS (SELECT 1 FROM application_members am WHERE am.application_id = p.application_id AND am.user_id = ? AND am.deleted_at IS NULL)",
			filter.MemberUserID,
		)
	}

	var total int64
	if err := base.Count(&total).Error; err != nil {
		return nil, err
	}

	orderBy := "pa.updated_at DESC, pa.created_at DESC"
	if filter.Status == model.ApprovalStatusPending {
		orderBy = "pa.expires_at ASC, pa.created_at ASC"
	}

	var items []PipelineApprovalItem
	if err := base.Select(
		"pa.id, pa.run_id, pa.node_run_id, pa.attempt, pa.status, pa.approvers, " +
			"pa.approved_by, pa.rejected_by, pa.comment, pa.expires_at, pa.created_at, pa.updated_at, " +
			"p.application_id, COALESCE(NULLIF(pr.application_name, ''), a.name, '') AS application_name, " +
			"prn.node_name, pr.triggered_by, pr.status AS run_status",
	).
		Order(orderBy).
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Scan(&items).Error; err != nil {
		return nil, err
	}
	if items == nil {
		items = []PipelineApprovalItem{}
	}
	return &PipelineApprovalPage{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}
