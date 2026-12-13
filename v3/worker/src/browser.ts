// Launches the browser for one task or sign-in and installs the request guard.
import path from 'node:path'
import { chromium } from 'playwright'
import type { BrowserContext, Download, Page } from 'playwright'
import { cacheBytes } from './budget.js'
import type { Config } from './config.js'
import { hostAllowed, resolverRules, urlProblem } from './net.js'
import type { Pins } from './net.js'

export interface OpenOptions {
  profile: string
  pins: Pins
  /** Directory for in-progress downloads and the throwaway HTTP cache. */
  scratchDir: string
  headless: boolean
  display?: string
}

export async function openContext(config: Config, options: OpenOptions): Promise<BrowserContext> {
  const env: Record<string, string> = {}
  for (const [key, value] of Object.entries(process.env)) {
    if (value !== undefined) env[key] = value
  }
  if (options.display) env.DISPLAY = options.display
  return chromium.launchPersistentContext(path.join(config.profileDir, options.profile), {
    headless: options.headless,
    // Chromium's own sandbox needs a kernel permission Docker withholds by default.
    // The worker container is the wall instead: it holds no database and no files.
    chromiumSandbox: false,
    acceptDownloads: true,
    downloadsPath: path.join(options.scratchDir, 'downloads'),
    serviceWorkers: 'block',
    env,
    args: [
      `--host-resolver-rules=${resolverRules(options.pins, config.fixtureOrigin)}`,
      // Cookies and sign-in state stay in the profile; the HTTP cache does not.
      `--disk-cache-dir=${path.join(options.scratchDir, 'cache')}`,
      // The cache shares the spool's disk; the budget counts this much for every live task.
      `--disk-cache-size=${cacheBytes(config)}`,
      // Keep every connection on paths the resolver rules and the route guard cover.
      '--disable-quic',
      '--force-webrtc-ip-handling-policy=disable_non_proxied_udp',
      '--disable-background-networking',
      '--disable-sync',
      '--no-first-run',
      '--no-default-browser-check',
    ],
  })
}

/**
 * Aborts every request that is not HTTPS to an allow-listed host (or the fixture
 * origin). Reports each refused host once; never reports a full URL.
 */
export async function installGuard(
  context: BrowserContext,
  allowed: readonly string[],
  fixture: URL | null,
  onBlocked: (host: string) => void,
): Promise<void> {
  const reported = new Set<string>()
  await context.route('**/*', async (route) => {
    const raw = route.request().url()
    if (raw.startsWith('data:') || raw.startsWith('blob:') || raw.startsWith('about:')) {
      await route.continue()
      return
    }
    if (urlProblem(raw, allowed, fixture) === null) {
      await route.continue()
      return
    }
    let host = 'unknown'
    try {
      host = new URL(raw).hostname || 'unknown'
    } catch {
      // Keep the placeholder.
    }
    if (!reported.has(host)) {
      reported.add(host)
      onBlocked(host)
    }
    await route.abort('blockedbyclient')
  })
  // Context-level routes also cover popup pages. WebSockets need their own guard.
  await context.routeWebSocket(/.*/, (socket) => {
    const raw = socket.url().replace(/^ws(s?):/i, 'http$1:')
    if (urlProblem(raw, allowed, fixture) === null) {
      socket.connectToServer()
      return
    }
    let host = 'unknown'
    try {
      host = new URL(raw).hostname || 'unknown'
    } catch {
      // Keep the placeholder.
    }
    if (!reported.has(host)) {
      reported.add(host)
      onBlocked(host)
    }
    void socket.close({ code: 1008, reason: 'blocked' })
  })
}

/**
 * Collects downloads from every page of a context. A download that nobody is
 * waiting for is cancelled at once.
 */
export class DownloadHub {
  private waiter: ((download: Download) => void) | null = null
  private readonly live = new Set<Download>()

  constructor(context: BrowserContext) {
    const attach = (page: Page): void => {
      page.on('download', (download) => this.handle(download))
    }
    for (const page of context.pages()) attach(page)
    context.on('page', attach)
  }

  private handle(download: Download): void {
    const waiter = this.waiter
    if (!waiter) {
      void download.cancel().catch(() => undefined)
      return
    }
    this.waiter = null
    this.live.add(download)
    waiter(download)
  }

  /** Resolves with the next download, or rejects after the timeout. Arm it before clicking. */
  next(timeoutMs: number): Promise<Download> {
    return new Promise<Download>((resolve, reject) => {
      const timer = setTimeout(() => {
        this.waiter = null
        reject(new WorkerError('download-not-started', 'The download did not start in time.'))
      }, timeoutMs)
      this.waiter = (download) => {
        clearTimeout(timer)
        resolve(download)
      }
    })
  }

  done(download: Download): void {
    this.live.delete(download)
  }

  async cancelAll(): Promise<void> {
    this.waiter = null
    const pending = [...this.live]
    this.live.clear()
    await Promise.all(pending.map((download) => download.cancel().catch(() => undefined)))
  }
}

export function downloadHostAllowed(download: Download, allowed: readonly string[], fixture: URL | null): boolean {
  try {
    const url = new URL(download.url())
    if (fixture && url.origin === fixture.origin) return true
    return url.protocol === 'https:' && url.port === '' && hostAllowed(url.hostname, allowed)
  } catch {
    return false
  }
}

export function downloadHost(download: Download): string {
  try {
    return new URL(download.url()).hostname
  } catch {
    return 'unknown'
  }
}

/** A failure with a machine-readable kind and a message that carries no URL or secret. */
export class WorkerError extends Error {
  readonly kind: string

  constructor(kind: string, message: string) {
    super(message)
    this.name = 'WorkerError'
    this.kind = kind
  }
}

const URL_TEXT = /\b[a-z][a-z0-9+.-]*:\/\/[^\s"'<>]+/gi

export function scrub(message: string): string {
  return message.replace(URL_TEXT, '<address removed>').slice(0, 500)
}

export function toWorkerError(err: unknown, fallbackKind: string): WorkerError {
  if (err instanceof WorkerError) return err
  const message = err instanceof Error ? err.message : String(err)
  const firstLine = message.split('\n')[0] ?? ''
  const kind = /Timeout .* exceeded|timed out/i.test(message) ? 'timeout' : fallbackKind
  return new WorkerError(kind, scrub(firstLine))
}
