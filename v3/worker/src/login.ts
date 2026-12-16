// User-started sign-in sessions. Ordinary Chromium, with no automation attached, runs on a
// private X display and is shown through noVNC. When the person chooses Finish, it is
// closed and the sign-in is checked with the same kind of browser a run uses. No password
// passes through this code, and nothing a sign-in saves is kept.
import { spawn } from 'node:child_process'
import type { ChildProcess } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { accessSync, constants, existsSync } from 'node:fs'
import { mkdir, mkdtemp, rm } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { connect } from 'node:net'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { WorkerError, installGuard, openContext } from './browser.js'
import type { Config } from './config.js'
import type { BrowserContext } from 'playwright'
import { startGuardProxy, startPlainBrowser } from './plain-browser.js'
import type { GuardProxy, PlainBrowser } from './plain-browser.js'
import type { LoginRequest, LoginSession } from './protocol.js'
import type { ProfileLocks } from './spool.js'

/** How long a sign-in window stays open. The engine has the same limit. */
const LEASE_MS = 30 * 60_000
export const SESSION_ID = /^[0-9a-f]{32}$/

export type LoginState = 'waiting' | 'connected' | 'expired' | 'failed'

interface Live {
  id: string
  request: LoginRequest
  browser: PlainBrowser | null
  proxy: GuardProxy | null
  /** Set while Finish checks the sign-in; the visible browser is closed then. */
  checking: boolean
  /** The check or reopening under way. It has the profile open, so ending waits for it. */
  work: Promise<unknown>
  checkContext: BrowserContext | null
  processes: ChildProcess[]
  scratch: string
  expiresAt: number
  state: LoginState
  message?: string
  timer: ReturnType<typeof setTimeout>
}

function onPath(command: string): boolean {
  for (const dir of (process.env.PATH ?? '').split(path.delimiter)) {
    if (dir === '') continue
    try {
      accessSync(path.join(dir, command), constants.X_OK)
      return true
    } catch {
      // Try the next directory.
    }
  }
  return false
}

/** Directory of the packaged noVNC client, or null when it is not installed as expected. */
export function novncDir(): string | null {
  try {
    // noVNC's package.json "exports" only its entry, ./core/rfb.js, so asking for
    // "@novnc/novnc/package.json" fails with ERR_PACKAGE_PATH_NOT_EXPORTED. Resolve
    // the entry instead; the package directory is two levels up from it.
    const require = createRequire(import.meta.url)
    const dir = path.dirname(path.dirname(require.resolve('@novnc/novnc')))
    return existsSync(path.join(dir, 'core', 'rfb.js')) ? dir : null
  } catch {
    return null
  }
}

/** True only where a headed browser can really be shown remotely. */
export function interactiveAvailable(): boolean {
  return process.platform === 'linux' && onPath('Xvfb') && onPath('x11vnc') && novncDir() !== null
}

function waitForPort(port: number, timeoutMs: number): Promise<void> {
  const started = Date.now()
  return new Promise((resolve, reject) => {
    const attempt = (): void => {
      const socket = connect({ host: '127.0.0.1', port })
      socket.once('connect', () => {
        socket.destroy()
        resolve()
      })
      socket.once('error', () => {
        socket.destroy()
        if (Date.now() - started > timeoutMs) reject(new WorkerError('interactive-unavailable', 'The remote display did not start.'))
        else setTimeout(attempt, 200)
      })
    }
    attempt()
  })
}

export class LoginSessions {
  private readonly config: Config
  private readonly locks: ProfileLocks
  /** One visible session per display. */
  private live: Live | null = null
  private readonly ended = new Map<string, { state: LoginState; message?: string }>()

  constructor(config: Config, locks: ProfileLocks) {
    this.config = config
    this.locks = locks
  }

  has(id: string): boolean {
    return this.live?.id === id
  }

  get vncPort(): number {
    return this.config.vncPort
  }

  async create(request: LoginRequest): Promise<LoginSession> {
    if (!interactiveAvailable()) {
      throw new WorkerError('interactive-unavailable', 'Interactive sign-in needs Xvfb, x11vnc and noVNC, which are not present here.')
    }
    if (this.live) throw new WorkerError('display-busy', 'Another sign-in session is open. Finish or close it first.')
    const id = randomBytes(16).toString('hex')
    if (!this.locks.acquire(request.profile, id)) {
      throw new WorkerError('profile-busy', 'This browser profile is in use by a running task.')
    }
    const scratch = await mkdtemp(path.join(tmpdir(), 'fb3-login-'))
    const session: Live = {
      id,
      request,
      browser: null,
      proxy: null,
      checking: false,
      work: Promise.resolve(),
      checkContext: null,
      processes: [],
      scratch,
      expiresAt: Date.now() + LEASE_MS,
      state: 'waiting',
      timer: setTimeout(() => void this.finish(id, 'expired', 'The sign-in session timed out.'), LEASE_MS),
    }
    this.live = session
    try {
      const display = this.config.display
      session.processes.push(spawn('Xvfb', [display, '-screen', '0', '1280x900x24', '-nolisten', 'tcp'], { stdio: 'ignore' }))
      session.processes.push(
        spawn('x11vnc', ['-display', display, '-localhost', '-rfbport', String(this.config.vncPort), '-forever', '-shared', '-nopw', '-quiet'], {
          stdio: 'ignore',
        }),
      )
      await waitForPort(this.config.vncPort, 10_000)
      session.proxy = await startGuardProxy(this.config.fixtureOrigin)
      await this.show(session, request.rule.auth.loginUrl)
    } catch (err) {
      await this.finish(id, 'failed', 'The sign-in browser could not be started.')
      if (err instanceof WorkerError) throw err
      throw new WorkerError('login-start-failed', 'The sign-in browser could not be started.')
    }
    return { id, path: `/v1/interactive/${id}/`, expiresAt: new Date(session.expiresAt).toISOString() }
  }

  /** Opens the browser the person sees. */
  private async show(session: Live, url: string): Promise<void> {
    const profileDir = path.join(this.config.profileDir, session.request.profile)
    await mkdir(profileDir, { recursive: true })
    if (!session.proxy) return
    const browser = await startPlainBrowser({ profileDir, url, proxyPort: session.proxy.port, scratchDir: session.scratch, display: this.config.display })
    // The session may have ended while the browser was starting.
    if (this.live !== session) {
      await browser.stop()
      return
    }
    session.browser = browser
    browser.child.once('exit', () => {
      // Closed by the person, or crashed; FileBridge clears session.browser first.
      if (this.live === session && session.browser === browser) void this.finish(session.id, 'failed', 'The sign-in browser was closed.')
    })
  }

  /** Loads the start page with the saved profile and looks for the signed-in marker. */
  private async signedIn(session: Live): Promise<boolean> {
    const rule = session.request.rule
    const context = await openContext(this.config, { profile: session.request.profile, scratchDir: session.scratch, headless: true })
    session.checkContext = context
    try {
      // Cancelled or expired while the browser was starting.
      if (this.live !== session) return false
      await installGuard(context, this.config.fixtureOrigin, () => undefined)
      const page = context.pages()[0] ?? (await context.newPage())
      await page.goto(session.request.startUrl, { waitUntil: 'domcontentloaded', timeout: 20_000 })
      if (rule.auth.loggedOutUrlIncludes.some((fragment) => page.url().includes(fragment))) return false
      return await page
        .locator(rule.auth.signedInSelector)
        .first()
        .waitFor({ state: 'attached', timeout: 12_000 })
        .then(() => true, () => false)
    } finally {
      session.checkContext = null
      await context.close().catch(() => undefined)
    }
  }

  async status(id: string): Promise<{ state: LoginState; message?: string } | null> {
    // Nothing watches the visible browser, so only Finish can tell that it is signed in.
    if (this.live?.id === id) return { state: 'waiting' }
    return this.ended.get(id) ?? null
  }

  /**
   * Closes the visible browser, which saves its cookies, and checks the sign-in. Signed in:
   * the session ends. Otherwise the browser opens again for the person to carry on.
   */
  async complete(id: string): Promise<{ state: LoginState; message?: string } | null> {
    const session = this.live?.id === id ? this.live : null
    if (!session) return this.ended.get(id) ?? null
    if (!session.browser) {
      return { state: 'waiting', message: session.checking ? 'The sign-in is still being checked.' : 'The sign-in browser is still starting.' }
    }
    const browser = session.browser
    session.browser = null
    session.checking = true
    let message = 'The site still shows its sign-in page. Finish signing in, then try again.'
    let connected = false
    try {
      const check = browser.stop().then(() => this.signedIn(session))
      session.work = check.catch(() => undefined)
      connected = await check
    } catch {
      message = 'The site could not be checked. Try again in a moment.'
    }
    if (this.live !== session) return this.ended.get(id) ?? null
    if (connected) {
      await this.finish(id, 'connected')
      return { state: 'connected' }
    }
    try {
      const reopen = this.show(session, session.request.startUrl)
      session.work = reopen.catch(() => undefined)
      await reopen
    } catch {
      await this.finish(id, 'failed', 'The sign-in browser could not be reopened.')
      return this.ended.get(id) ?? null
    }
    session.checking = false
    return { state: 'waiting', message }
  }

  async abandon(id: string): Promise<void> {
    if (this.live?.id === id) await this.finish(id, 'failed', 'The sign-in session was closed.')
  }

  async closeAll(): Promise<void> {
    if (this.live) await this.finish(this.live.id, 'failed', 'The worker is shutting down.')
  }

  private async finish(id: string, state: LoginState, message?: string): Promise<void> {
    const session = this.live
    if (!session || session.id !== id) return
    this.live = null
    clearTimeout(session.timer)
    this.ended.set(id, message === undefined ? { state } : { state, message })
    if (this.ended.size > 50) {
      const oldest = this.ended.keys().next().value
      if (oldest !== undefined) this.ended.delete(oldest)
    }
    const browser = session.browser
    session.browser = null
    await browser?.stop()
    await session.checkContext?.close().catch(() => undefined)
    await session.work
    await session.proxy?.close()
    for (const child of session.processes.reverse()) child.kill('SIGTERM')
    await rm(session.scratch, { recursive: true, force: true }).catch(() => undefined)
    this.locks.release(session.request.profile, id)
  }
}
