export type DeploymentStatus =
  | 'pending'
  | 'running'
  | 'success'
  | 'failed'
  | 'rollback'
  | 'pending_approval'
  | 'approved'
  | 'rejected'

export interface DeploymentApproval {
  id: string
  deployment_id: string
  status: 'pending' | 'approved' | 'rejected' | 'expired'
  approvers: string[]
  approved_by: string | null
  rejected_by: string | null
  comment: string | null
  expires_at: string
  created_at: string
}

export interface DeploymentRecord {
  id: string
  application_id: string
  environment_id: string
  image_tag: string
  status: DeploymentStatus
  description: string
  operator: string
  started_at: string | null
  finished_at: string | null
  duration_seconds: number | null
  argocd_application_name: string
  rollback_from: string | null
  created_at: string
  application?: { id: string; name: string } | null
  environment?: { id: string; name: string } | null
}

export interface DeploymentListParams {
  application_id?: string
  environment_id?: string
  status?: string
  start_time?: string
  end_time?: string
  page?: number
  page_size?: number
}

export interface CreateDeploymentPayload {
  application_id: string
  environment_id: string
  image_tag: string
  target_revision?: string
  path?: string
  description?: string
}

export interface ArgoCDLiveStatus {
  health: string
  sync: string
}

export interface ResourceNode {
  group: string
  kind: string
  namespace: string
  name: string
  health: string
}

export interface DeploymentStatusResult {
  record: DeploymentRecord
  argocd?: ArgoCDLiveStatus | null
  resources?: ResourceNode[] | null
  error?: string
}
