package model

import "errors"

var (
	ErrApplicationNotFound = errors.New("application not found")
	ErrEnvironmentNotFound = errors.New("environment not found")
	ErrDeploymentNotFound  = errors.New("deployment not found")
	ErrPipelineNotFound    = errors.New("pipeline not found")
	ErrPipelineRunNotFound = errors.New("pipeline run not found")
	// ErrPipelineRunActiveConflict 在途互斥部分唯一索引（migrations/0070）冲突：
	// 同应用并发触发构建/发布时后者被拒
	ErrPipelineRunActiveConflict = errors.New("pipeline run active conflict")
	ErrApprovalNotFound          = errors.New("approval not found")
	ErrApprovalExpired           = errors.New("approval expired")
	ErrApprovalNotCurrent        = errors.New("approval attempt is no longer active")
	ErrCannotApproveOwnRun       = errors.New("cannot approve own pipeline run")
	ErrObsoleteDAGDeployment     = errors.New("pipeline deployment attempt is no longer active")
	// ErrPipelineRunNodeNotFound 流水线运行节点行不存在（审批接口归属判定）
	ErrPipelineRunNodeNotFound = errors.New("pipeline run node not found")
	ErrNotAnApprover           = errors.New("current user is not an approver")
	// ErrCannotApproveOwnDeployment 审批人试图审批自己发起的部署（自审批，越权）
	ErrCannotApproveOwnDeployment = errors.New("cannot approve own deployment")
	ErrCredentialNotFound         = errors.New("credential not found")
	ErrAPITokenNotFound           = errors.New("api token not found")
)
