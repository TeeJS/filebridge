// One place for the bearer header, JSON handling and error mapping.
// The token lives in this module's memory only: never in storage, cookies or URLs.
import type { ApiError } from './types'

const BASE = '/api/v1'

let token = ''
let unauthorizedHandler: (() => void) | null = null

export function setToken(value: string): void {
  token = value
}

export function clearToken(): void {
  token = ''
}

export function onUnauthorized(handler: () => void): void {
  unauthorizedHandler = handler
}

export function authHeaders(): Record<string, string> {
  return token ? { Authorization: `Bearer ${token}` } : {}
}

export function apiUrl(path: string): string {
  return BASE + path
}

export class ApiFailure extends Error {
  readonly status: number
  readonly code: string
  readonly fields: Record<string, string>

  constructor(status: number, code: string, message: string, fields: Record<string, string> = {}) {
    super(message)
    this.name = 'ApiFailure'
    this.status = status
    this.code = code
    this.fields = fields
  }
}

/** Text safe to show for any thrown value. */
export function errorMessage(err: unknown): string {
  if (err instanceof ApiFailure) return err.message
  if (err instanceof Error && err.message) return err.message
  return 'Something went wrong.'
}

export function errorFields(err: unknown): Record<string, string> {
  return err instanceof ApiFailure ? err.fields : {}
}

export function isAbort(err: unknown): boolean {
  return err instanceof DOMException && err.name === 'AbortError'
}

export type QueryValue = string | number | boolean | undefined

export function query(params: Record<string, QueryValue>): string {
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined && value !== '') search.set(key, String(value))
  }
  const text = search.toString()
  return text ? `?${text}` : ''
}

/** Works on plain-HTTP LAN addresses, where crypto.randomUUID is not available. */
export function newRequestId(): string {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID()
  const bytes = new Uint8Array(16)
  crypto.getRandomValues(bytes)
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

function isApiError(value: unknown): value is ApiError {
  if (typeof value !== 'object' || value === null) return false
  const inner = (value as { error?: unknown }).error
  if (typeof inner !== 'object' || inner === null) return false
  const e = inner as { code?: unknown; message?: unknown }
  return typeof e.code === 'string' && typeof e.message === 'string'
}

function fallbackMessage(status: number): string {
  if (status === 401) return 'Sign in again to continue.'
  if (status === 403) return 'This sign-in is not allowed to do that.'
  if (status === 404) return 'That item no longer exists.'
  if (status === 503) return 'The FileBridge engine is not available right now.'
  return `The request failed (HTTP ${status}).`
}

export async function request<T>(
  method: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE',
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  const usedToken = token
  const headers: Record<string, string> = { Accept: 'application/json', ...authHeaders() }
  // same-origin lets a front proxy (Authelia) receive its own cookie; the API itself trusts only the bearer token.
  const init: RequestInit = { method, headers, cache: 'no-store', credentials: 'same-origin' }
  if (signal) init.signal = signal
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    init.body = JSON.stringify(body)
  }

  let response: Response
  try {
    response = await fetch(apiUrl(path), init)
  } catch (err) {
    if (isAbort(err)) throw err
    // The outcome is unknown: the caller must refetch rather than assume success.
    throw new ApiFailure(0, 'network', 'The FileBridge engine could not be reached. Check the result before trying again.')
  }

  let payload: unknown = null
  const text = await response.text()
  if (text) {
    try {
      payload = JSON.parse(text)
    } catch {
      payload = null
    }
  }

  if (!response.ok) {
    // A late 401 for an earlier token must not end a newer sign-in.
    if (response.status === 401 && unauthorizedHandler && usedToken === token) unauthorizedHandler()
    if (isApiError(payload)) {
      throw new ApiFailure(response.status, payload.error.code, payload.error.message, payload.error.fields ?? {})
    }
    throw new ApiFailure(response.status, 'http', fallbackMessage(response.status))
  }
  if (payload === null) {
    throw new ApiFailure(response.status, 'bad_response', 'The engine returned a reply this page could not read.')
  }
  return payload as T
}
