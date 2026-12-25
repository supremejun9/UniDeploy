export interface ProjectGroup {
  id: string
  name: string
  code?: string
  description?: string
  created_by?: string
  created_at: string
  updated_at: string
  application_count?: number
  member_count?: number
}

export interface ProjectGroupPayload {
  name: string
  code?: string
  description?: string
}

export interface ProjectGroupMember {
  id?: string
  project_group_id?: string
  user_id: string
  username: string
  email?: string
  role: 'owner' | 'member'
  created_at: string
}

export interface AddProjectGroupMemberPayload {
  user_id: string
  role: 'owner' | 'member'
}
