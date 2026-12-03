// Copyright (c) 2026 clxtch.dev
export type Session = { csrfToken: string; expiresAt: string; user: { id: string; email: string; platformAdmin: boolean } }
export type Server = { id: string; name: string; loader: string; minecraftVersion: string; javaMajor: number; state: string; memoryBytes: string; heapBytes: string; cpuMillis: number; diskBytes: string; gameAddress: string | null; nodeId: string; restartOnCrash: boolean; updateOnRestart: boolean; jvmPreset: string }
export type Job = { id: string; serverId: string | null; state: string; result: { output?: string; changed?: boolean } | null; failure: { detail?: string } | null }
export type Page<T> = { items: T[]; nextCursor: string | null }
export type Node = { id: string; name: string; draining: boolean; revoked: boolean; capacity: { memoryBytes: string; cpuMillis: number; diskBytes: string } | null; lastSeenAt: string | null }
export type Telemetry = { state: string; cpuPercent: number | null; memoryBytes: string | null; memoryLimitBytes: string; diskBytes: string | null; diskLimitBytes: string; tps: number | null; onlinePlayers: number | null; stale: boolean }
export type Line = { at: string; line: string; sequence: string; streamId: string }
export class APIError extends Error { constructor(message: string, readonly status: number) { super(message) } }

export async function request<T>(path: string, options: RequestInit = {}, csrf?: string): Promise<{ data: T; response: Response }> {
  const headers = new Headers(options.headers)
  if (csrf && options.method && options.method !== 'GET') headers.set('X-CSRF-Token', csrf)
  if (typeof options.body === 'string' && !headers.has('Content-Type')) headers.set('Content-Type', 'application/json')
  const response = await fetch('/api/v1' + path, { ...options, headers })
  if (!response.ok) {
    const problem = await response.json().catch(() => ({})) as { detail?: string }
    throw new APIError(problem.detail ?? ('Request failed (' + response.status + ')'), response.status)
  }
  const data = response.status === 204 ? undefined : await response.json() as T
  return { data: data as T, response }
}
export type Client = <T>(path: string, options?: RequestInit) => Promise<{ data: T; response: Response }>
export const payload = (method: string, body?: unknown): RequestInit => ({ method, body: body === undefined ? undefined : JSON.stringify(body) })
export const action = (method: string, body?: unknown, headers?: HeadersInit): RequestInit => ({
  ...payload(method, body), headers: { 'Idempotency-Key': crypto.randomUUID(), ...headers },
})
export const quantity = (value: string | null | undefined) => {
  if (value == null) return '—'
  const n = Number(value)
  if (n >= 1024 ** 3) return (n / 1024 ** 3).toFixed(1).replace(/\.0$/, '') + ' GiB'
  return (n / 1024 ** 2).toFixed(0) + ' MiB'
}
export const title = (v: string) => v.replace(/_/g, ' ').replace(/^./, c => c.toUpperCase())
export const errorText = (error: unknown) => error instanceof Error ? error.message : 'Request failed.'
