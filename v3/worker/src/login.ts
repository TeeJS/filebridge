// User-started sign-in sessions. A headed browser runs on a private X display and is
// shown through noVNC. No password passes through this code, and no download is accepted.
import { spawn } from 'node:child_process'
import type { ChildProcess } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { accessSync, constants, existsSync } from 'node:fs'
import { mkdtemp, rm } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { connect } from 'node:net'
import { tmpdir } from 'node:os'
import path from 'node:path'
import type { BrowserContext } from 'playwright'
import { WorkerError, installGuard, openContext } from './browser.js'
import type { Config } from './config.js'
import { pinHosts } from './net.js'
import type { LoginRequest, LoginSession } from './protocol.js'
import type { ProfileLocks } from './spool.js'

const LEASE_MS = 10 * 60_000
export const SESSION_ID = /^[0-9a-f]{32}$/

export type LoginState = 'waiting' | 'connected' | 'expired' | 'failed'

interface Live {
  id: string
  request: LoginRequest
  context: BrowserContext | null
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
      context: null,
      processes: [],
      scratch,
      expiresAt: Date.now() + LEASE_MS,
      state: 'waiting',
      timer: setTimeout(() => void this.finish(id, 'expired', 'The sign-in session timed out.'), LEASE_MS),
    }
    this.live = session
    try {
      const hosts = [...request.rule.hosts, ...request.rule.auth.hosts]
      const pins = await pinHosts(hosts, this.config.fixtureOrigin)
      const display = this.config.display
      session.processes.push(spawn('Xvfb', [display, '-screen', '0', '1280x900x24', '-nolisten', 'tcp'], { stdio: 'ignore' }))
      session.processes.push(
        spawn('x11vnc', ['-display', display, '-localhost', '-rfbport', String(this.config.vncPort), '-forever', '-shared', '-nopw', '-quiet'], {
          stdio: 'ignore',
        }),
      )
      await waitForPort(this.config.vncPort, 10_000)
      const context = await openContext(this.config, { profile: request.profile, pins, scratchDir: scratch, headless: false, display })
      session.context = context
      await installGuard(context, hosts, this.config.fixtureOrigin, () => undefined)
      // A sign-in session never accepts files.
      const refuse = (page: import('playwright').Page): void => {
        page.on('download', (download) => void download.cancel().catch(() => undefined))
      }
      for (const page of context.pages()) refuse(page)
      context.on('page', refuse)
      context.on('close', () => {
        if (this.live?.id === id) void this.finish(id, 'failed', 'The sign-in browser was closed.')
      })
      const page = context.pages()[0] ?? (await context.newPage())
      await page.goto(request.rule.auth.loginUrl, { waitUntil: 'domcontentloaded', timeout: 60_000 })
    } catch (err) {
      await this.finish(id, 'failed', 'The sign-in browser could not be started.')
      if (err instanceof WorkerError) throw err
      throw new WorkerError('login-start-failed', 'The sign-in browser could not be started.')
    }
    return { id, path: `/v1/interactive/${id}/`, expiresAt: new Date(session.expiresAt).toISOString() }
  }

  /** Looks for the signed-in marker on the pages already open. Never navigates. */
  private async probeOpenPages(session: Live): Promise<boolean> {
    if (!session.context) return false
    const rule = session.request.rule
    for (const page of session.context.pages()) {
      try {
        const host = new URL(page.url()).hostname
        const onSite = rule.hosts.includes(host) || (this.config.fixtureOrigin !== null && host === this.config.fixtureOrigin.hostname)
        if (!onSite) continue
        if (rule.auth.loggedOutUrlIncludes.some((fragment) => page.url().includes(fragment))) continue
        if ((await page.locator(rule.auth.signedInSelector).count()) > 0) return true
      } catch {
        // A page that is navigating cannot be probed right now.
      }
    }
    return false
  }

  async status(id: string): Promise<{ state: LoginState; message?: string } | null> {
    const session = this.live?.id === id ? this.live : null
    if (!session) return this.ended.get(id) ?? null
    if (await this.probeOpenPages(session)) return { state: 'connected' }
    return { state: 'waiting' }
  }

  /** Confirms the sign-in by loading the start page, then closes the browser and frees the profile. */
  async complete(id: string): Promise<{ state: LoginState; message?: string } | null> {
    const session = this.live?.id === id ? this.live : null
    if (!session) return this.ended.get(id) ?? null
    if (!session.context) return { state: 'waiting', message: 'The sign-in browser is still starting.' }
    const rule = session.request.rule
    const page = await session.context.newPage()
    try {
      await page.goto(session.request.startUrl, { waitUntil: 'domcontentloaded', timeout: 60_000 })
      const loggedOut = rule.auth.loggedOutUrlIncludes.some((fragment) => page.url().includes(fragment))
      const marker = loggedOut
        ? false
        : await page
            .locator(rule.auth.signedInSelector)
            .first()
            .waitFor({ state: 'attached', timeout: 15_000 })
            .then(() => true, () => false)
      if (!marker) {
        await page.close().catch(() => undefined)
        return { state: 'waiting', message: 'The site still shows its sign-in page. Finish signing in, then try again.' }
      }
    } catch {
      await page.close().catch(() => undefined)
      return { state: 'waiting', message: 'The site could not be checked. Try again in a moment.' }
    }
    await this.finish(id, 'connected')
    return { state: 'connected' }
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
    await session.context?.close().catch(() => undefined)
    for (const child of session.processes.reverse()) child.kill('SIGTERM')
    await rm(session.scratch, { recursive: true, force: true }).catch(() => undefined)
    this.locks.release(session.request.profile, id)
  }
}
