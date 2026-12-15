// Who is signed in. A username and password give a cookie this page cannot read, which
// lasts across reloads. An access token is kept in the API client's memory only.
import { computed, reactive } from 'vue'
import { ApiFailure, clearToken, errorMessage, onUnauthorized, setToken } from '../api/client'
import { api } from '../api/endpoints'
import type { Session } from '../api/types'

interface SessionState {
  status: 'starting' | 'signed_out' | 'checking' | 'signed_in'
  info: Session | null
  message: string
  /** Whether a username and password have been set on this installation. */
  configured: boolean
  /** After a sign-in with the admin token: offer to set a username and password. */
  offerLogin: boolean
}

export const session = reactive<SessionState>({ status: 'starting', info: null, message: '', configured: false, offerLogin: false })

/** Admins may change things; viewers and agents see a read-only interface. */
export const canWrite = computed<boolean>(() => session.info?.role === 'admin')

/** Picks up the sign-in this browser already has, or shows the right sign-in form. */
export async function restore(): Promise<void> {
  try {
    const state = await api.loginState()
    session.configured = state.configured
    if (state.signedIn) {
      session.info = await api.session()
      session.status = 'signed_in'
      return
    }
  } catch (err) {
    session.message = errorMessage(err)
  }
  session.status = 'signed_out'
}

async function finish(start: () => Promise<void>, refused: string): Promise<boolean> {
  session.status = 'checking'
  session.message = ''
  try {
    await start()
    session.info = await api.session()
    session.status = 'signed_in'
    return true
  } catch (err) {
    clearToken()
    session.info = null
    session.status = 'signed_out'
    session.message = err instanceof ApiFailure && (err.status === 401 || err.status === 403) ? refused : errorMessage(err)
    return false
  }
}

export async function signIn(username: string, password: string): Promise<void> {
  clearToken()
  await finish(async () => {
    await api.login(username, password)
  }, 'The username or password is not right.')
}

export async function signInWithToken(token: string): Promise<void> {
  const trimmed = token.trim()
  if (!trimmed) {
    session.message = 'Enter the access token.'
    return
  }
  const done = await finish(async () => setToken(trimmed), 'That token was not accepted.')
  session.offerLogin = done && session.info?.role === 'admin'
}

/** Saves a username and password. This browser is then signed in with them. */
export async function saveLogin(username: string, password: string): Promise<void> {
  await api.setLogin(username, password)
  clearToken()
  session.configured = true
  session.offerLogin = false
}

/** Forgets the sign-in on this page only: it has already ended on the server. */
export function signedOut(message = ''): void {
  clearToken()
  session.info = null
  session.offerLogin = false
  session.status = 'signed_out'
  session.message = message
}

export async function signOut(everywhere = false): Promise<void> {
  try {
    await (everywhere ? api.logoutEverywhere() : api.logout())
  } catch (err) {
    // Staying on this page is honest: the browser still has a sign-in that works.
    if (!(err instanceof ApiFailure && err.status === 401)) throw err
  }
  signedOut()
}

const ENDED = 'The sign-in ended. Sign in again.'

export function sessionEnded(): void {
  if (session.status === 'signed_in') signedOut(ENDED)
}

onUnauthorized(sessionEnded)
