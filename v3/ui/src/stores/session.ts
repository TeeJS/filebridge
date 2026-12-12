// Who is signed in. The token is handed to the API client and kept nowhere else,
// so a page reload always returns to the sign-in screen.
import { computed, reactive } from 'vue'
import { ApiFailure, clearToken, errorMessage, onUnauthorized, setToken } from '../api/client'
import { api } from '../api/endpoints'
import type { Session } from '../api/types'

interface SessionState {
  status: 'signed_out' | 'checking' | 'signed_in'
  info: Session | null
  message: string
}

export const session = reactive<SessionState>({ status: 'signed_out', info: null, message: '' })

/** Admins may change things; viewers and agents see a read-only interface. */
export const canWrite = computed<boolean>(() => session.info?.role === 'admin')

export async function signIn(token: string): Promise<void> {
  const trimmed = token.trim()
  if (!trimmed) {
    session.message = 'Enter the access token.'
    return
  }
  session.status = 'checking'
  session.message = ''
  setToken(trimmed)
  try {
    session.info = await api.session()
    session.status = 'signed_in'
  } catch (err) {
    clearToken()
    session.info = null
    session.status = 'signed_out'
    session.message =
      err instanceof ApiFailure && (err.status === 401 || err.status === 403)
        ? 'That token was not accepted.'
        : errorMessage(err)
  }
}

export function signOut(message = ''): void {
  clearToken()
  session.info = null
  session.status = 'signed_out'
  session.message = message
}

onUnauthorized(() => {
  if (session.status === 'signed_in') signOut('The sign-in ended. Enter the access token again.')
})
