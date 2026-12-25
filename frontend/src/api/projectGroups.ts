import { apiDelete, apiGet, apiPost, apiPut } from './client'
import type {
  AddProjectGroupMemberPayload,
  ProjectGroup,
  ProjectGroupMember,
  ProjectGroupPayload,
} from '../types/projectGroup'

export async function listProjectGroups(): Promise<ProjectGroup[]> {
  const res = await apiGet<ProjectGroup[]>('/v1/project-groups')
  return res.data
}

export async function createProjectGroup(payload: ProjectGroupPayload): Promise<ProjectGroup> {
  const res = await apiPost<ProjectGroup>('/v1/project-groups', payload)
  return res.data
}

export async function updateProjectGroup(
  id: string,
  payload: Partial<ProjectGroupPayload>,
): Promise<ProjectGroup> {
  const res = await apiPut<ProjectGroup>(`/v1/project-groups/${id}`, payload)
  return res.data
}

export async function deleteProjectGroup(id: string): Promise<void> {
  await apiDelete<void>(`/v1/project-groups/${id}`)
}

export async function listProjectGroupMembers(id: string): Promise<ProjectGroupMember[]> {
  const res = await apiGet<ProjectGroupMember[]>(`/v1/project-groups/${id}/members`)
  return res.data
}

export async function addProjectGroupMember(
  id: string,
  payload: AddProjectGroupMemberPayload,
): Promise<ProjectGroupMember> {
  const res = await apiPost<ProjectGroupMember>(`/v1/project-groups/${id}/members`, payload)
  return res.data
}

export async function removeProjectGroupMember(id: string, userId: string): Promise<void> {
  await apiDelete<void>(`/v1/project-groups/${id}/members/${userId}`)
}
