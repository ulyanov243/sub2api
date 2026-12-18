import { apiClient } from './client'

export interface PlusMihomoSource {
  id: number
  name: string
  url_configured: boolean
  url_masked: string
  is_enabled: boolean
  is_active: boolean
  last_fetched_at?: string | null
  last_status: string
  last_error?: string
  created_at: string
  updated_at: string
}

export interface PlusMihomoSnapshot {
  id: number
  source_id: number
  fetched_at: string
  format: string
  content_type: string
  payload_sha256: string
  node_count: number
  rule_count: number
  status: string
  error_message?: string
}

export interface PlusMihomoNode {
  id: number
  snapshot_id: number
  ordinal: number
  name: string
  node_type: string
  raw_config: string
  raw_uri?: string
}

export interface PlusMihomoRule {
  id: number
  snapshot_id: number
  ordinal: number
  rule_text: string
}

export async function listPlusMihomoSources(): Promise<PlusMihomoSource[]> {
  const response = await apiClient.get<PlusMihomoSource[]>('/admin/plus/mihomo/sources')
  return response.data
}

export async function createPlusMihomoSource(name: string, url: string): Promise<{ id: number }> {
  const response = await apiClient.post<{ id: number }>('/admin/plus/mihomo/sources', { name, url })
  return response.data
}

export async function revealPlusMihomoSource(id: number): Promise<{ id: number; url: string }> {
  const response = await apiClient.post<{ id: number; url: string }>(`/admin/plus/mihomo/sources/${id}/reveal`)
  return response.data
}

export async function activatePlusMihomoSource(id: number): Promise<void> {
  await apiClient.post(`/admin/plus/mihomo/sources/${id}/activate`)
}

export async function refreshPlusMihomoSource(id: number): Promise<{ snapshot_id: number; node_count: number; rule_count: number; format: string }> {
  const response = await apiClient.post<{ snapshot_id: number; node_count: number; rule_count: number; format: string }>(`/admin/plus/mihomo/sources/${id}/refresh`)
  return response.data
}

export async function listPlusMihomoSnapshots(id: number): Promise<PlusMihomoSnapshot[]> {
  const response = await apiClient.get<PlusMihomoSnapshot[]>(`/admin/plus/mihomo/sources/${id}/snapshots`)
  return response.data
}

export async function listPlusMihomoNodes(snapshotId: number): Promise<PlusMihomoNode[]> {
  const response = await apiClient.get<PlusMihomoNode[]>(`/admin/plus/mihomo/snapshots/${snapshotId}/nodes`)
  return response.data
}

export async function listPlusMihomoRules(snapshotId: number): Promise<PlusMihomoRule[]> {
  const response = await apiClient.get<PlusMihomoRule[]>(`/admin/plus/mihomo/snapshots/${snapshotId}/rules`)
  return response.data
}

export interface PlusMihomoMeasurement {
  id: number
  node_id: number
  snapshot_id: number
  measured_at: string
  status: string
  latency_ms?: number | null
  exit_ip?: string
  country?: string
  country_code?: string
  region?: string
  city?: string
  ip_quality_score?: number | null
  proxy_quality_score?: number | null
  quality_grade?: string
  error_message?: string
}

export interface PlusMihomoRuntimeRule {
  id: number
  name: string
  provider: string
  match_type: string
  pattern: string
  target_group: string
  enabled: boolean
  priority: number
  created_at: string
  updated_at: string
}

export async function measurePlusMihomoNode(id: number): Promise<PlusMihomoMeasurement> {
  const response = await apiClient.post<PlusMihomoMeasurement>(`/admin/plus/mihomo/nodes/${id}/measure`)
  return response.data
}

export async function listPlusMihomoMeasurements(countryCode = ''): Promise<PlusMihomoMeasurement[]> {
  const response = await apiClient.get<PlusMihomoMeasurement[]>('/admin/plus/mihomo/measurements', { params: countryCode ? { country_code: countryCode } : undefined })
  return response.data
}

export async function listPlusMihomoRuntimeRules(): Promise<PlusMihomoRuntimeRule[]> {
  const response = await apiClient.get<PlusMihomoRuntimeRule[]>('/admin/plus/mihomo/rules')
  return response.data
}

export async function generatePlusMihomoRuntimeConfig(): Promise<unknown> {
  const response = await apiClient.post('/admin/plus/mihomo/config/generate')
  return response.data
}

export async function publishPlusMihomoRuntimeConfig(): Promise<void> {
  await apiClient.post('/admin/plus/mihomo/config/publish')
}

export interface PlusMihomoPolicyGroup {
  name: string
  type?: string
  now?: string
  all?: string[]
}

export async function getPlusMihomoPolicyGroup(group = 'AI'): Promise<PlusMihomoPolicyGroup> {
  const response = await apiClient.get<PlusMihomoPolicyGroup>('/admin/plus/mihomo/policy-group', { params: { group } })
  return response.data
}

export async function selectPlusMihomoPolicyNode(group: string, node: string): Promise<void> {
  await apiClient.put('/admin/plus/mihomo/policy-group', { group, node })
}

export interface PlusMihomoAccountRoute {
  account_id: number
  account_name: string
  platform: string
  account_type: string
  node_id: number
  node_name: string
  enabled: boolean
  notes: string
  updated_at: string
}

export async function createPlusMihomoRuntimeRule(input: {
  name: string
  provider: string
  match_type?: string
  pattern: string
  target_group?: string
  priority?: number
}): Promise<{ id: number }> {
  const response = await apiClient.post<{ id: number }>('/admin/plus/mihomo/rules', input)
  return response.data
}

export async function listPlusMihomoAccountRoutes(): Promise<PlusMihomoAccountRoute[]> {
  const response = await apiClient.get<PlusMihomoAccountRoute[]>('/admin/plus/mihomo/account-routes')
  return response.data
}

export async function setPlusMihomoAccountRoute(input: {
  account_id: number
  node_id: number
  enabled: boolean
  notes?: string
}): Promise<void> {
  await apiClient.put('/admin/plus/mihomo/account-routes', input)
}

export async function deletePlusMihomoAccountRoute(accountId: number): Promise<void> {
  await apiClient.delete(`/admin/plus/mihomo/account-routes/${accountId}`)
}

export async function updatePlusMihomoRuntimeRule(id: number, input: Partial<Pick<PlusMihomoRuntimeRule, 'name' | 'provider' | 'match_type' | 'pattern' | 'target_group' | 'enabled' | 'priority'>>): Promise<void> {
  await apiClient.patch(`/admin/plus/mihomo/rules/${id}`, input)
}

export async function deletePlusMihomoRuntimeRule(id: number): Promise<void> {
  await apiClient.delete(`/admin/plus/mihomo/rules/${id}`)
}
