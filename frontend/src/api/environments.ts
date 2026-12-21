import { apiDelete, apiGet, apiPost, apiPut } from './client'

import type {
  ConnectionTestResult,
  CreateEnvironmentPayload,
  Environment,
  UpdateEnvironmentPayload,
} from '../types/environment'

export async function listEnvironments(params?: { is_active?: boolean }): Promise<Environment[]> {
  const res = await apiGet<Environment[]>(
    '/v1/environments',
    { params },
  )
  return res.data
}

export async function listEnvironmentNamespaces(id: string): Promise<string[]> {
  const res = await apiGet<string[]>(
    `/v1/environments/${id}/namespaces`,
  )
  return res.data
}

export async function createEnvironment(payload: CreateEnvironmentPayload): Promise<Environment> {
  const res = await apiPost<Environment>(
    '/v1/environments',
    payload,
  )
  return res.data
}

export async function updateEnvironment(
  id: string,
  payload: UpdateEnvironmentPayload,
): Promise<Environment> {
  const res = await apiPut<Environment>(
    `/v1/environments/${id}`,
    payload,
  )
  return res.data
}

export async function deleteEnvironment(id: string): Promise<void> {
  await apiDelete<void>(`/v1/environments/${id}`)
}

export async function testEnvironmentConnection(id: string): Promise<ConnectionTestResult> {
  const res = await apiPost<ConnectionTestResult>(`/v1/environments/${id}/test-connection`)
  return res.data
}
