// Private HTTP surface of the browser worker. Every route needs the bearer token.
import { createHash, timingSafeEqual } from 'node:crypto'
import { createReadStream, existsSync } from 'node:fs'
import { mkdir, stat } from 'node:fs/promises'
import { createServer } from 'node:http'
import type { IncomingMessage, Server, ServerResponse } from 'node:http'
import { connect } from 'node:net'
import type { Duplex } from 'node:stream'
import path from 'node:path'
import { pathToFileURL } from 'node:url'
import { chromium } from 'playwright'
import { WebSocketServer } from 'ws'
import { WorkerError } from './browser.js'
import { budgetFor } from './budget.js'
import { loadConfig } from './config.js'
import type { Config } from './config.js'
import { runTask } from './crawl.js'
import { LoginSessions, SESSION_ID, interactiveAvailable, novncDir } from './login.js'
import type { WorkerEvent } from './protocol.js'
import { ItemReleases, ReleaseError } from './releases.js'
import { ProfileLocks, Spool } from './spool.js'
import { TASK_ID, asLogin, asTask, loginIssues, ruleIssues, taskIssues } from './validate.js'

const BODY_LIMIT = 1024 * 1024
const HEARTBEAT_MS = 15_000
// The quota never removes a spool this recent: the engine may still be reading it.
const SPOOL_GRACE_MS = 60 * 60_000

const VIEWER = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>FileBridge sign-in</title>
<meta name="viewport" content="width=device-width, initial-scale=1">
<style>html,body{height:100%;margin:0;background:#0e1014;color:#f4f6f8;font-family:"Avenir Next","Segoe UI",sans-serif}
#bar{padding:.6rem 1rem;background:#15181e;border-bottom:1px solid #2c323c}#screen{height:calc(100% - 2.8rem)}</style></head>
<body><div id="bar" role="status">Connecting to the sign-in browser…</div><div id="screen"></div>
<script type="module" src="./viewer.js"></script></body></html>
`

const VIEWER_SCRIPT = `
import RFB from './novnc/core/rfb.js'
const bar = document.getElementById('bar')
const url = new URL('./websockify', location.href)
url.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:'
const rfb = new RFB(document.getElementById('screen'), url.href)
rfb.scaleViewport = true
rfb.addEventListener('connect', () => { bar.textContent = 'Sign in to the site in the window below. Return to FileBridge when you are done.' })
rfb.addEventListener('disconnect', () => { bar.textContent = 'The sign-in window has closed. You can close this tab.' })
`

const MIME: Record<string, string> = {
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.html': 'text/html; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.json': 'application/json',
  '.wasm': 'application/wasm',
}

class HttpError extends Error {
  readonly status: number
  readonly code: string
  readonly issues?: unknown

  constructor(status: number, code: string, message: string, issues?: unknown) {
    super(message)
    this.status = status
    this.code = code
    this.issues = issues
  }
}

function digest(value: string): Buffer {
  return createHash('sha256').update(value).digest()
}

function sendJson(res: ServerResponse, status: number, body: unknown): void {
  const text = JSON.stringify(body)
  res.writeHead(status, { 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(text), 'Cache-Control': 'no-store' })
  res.end(text)
}

async function readJson(req: IncomingMessage): Promise<unknown> {
  const chunks: Buffer[] = []
  let size = 0
  for await (const chunk of req) {
    const buffer = chunk as Buffer
    size += buffer.length
    if (size > BODY_LIMIT) throw new HttpError(413, 'too_large', 'The request body is larger than 1 MiB.')
    chunks.push(buffer)
  }
  try {
    return JSON.parse(Buffer.concat(chunks).toString('utf8')) as unknown
  } catch {
    throw new HttpError(400, 'bad_json', 'The request body is not valid JSON.')
  }
}

export interface Worker {
  server: Server
  close: () => Promise<void>
}

export function createWorker(config: Config): Worker {
  const expected = digest(config.token)
  const spool = new Spool(config.stagingDir)
  const budget = budgetFor(config, spool)
  const releases = new ItemReleases()
  const locks = new ProfileLocks()
  const logins = new LoginSessions(config, locks)
  const tasks = new Map<string, AbortController>()
  const removeOnFinish = new Set<string>()
  const bridge = new WebSocketServer({ noServer: true })

  const authorized = (req: IncomingMessage): boolean => {
    const header = req.headers.authorization ?? ''
    if (!header.startsWith('Bearer ')) return false
    return timingSafeEqual(digest(header.slice(7)), expected)
  }

  const health = (): unknown => {
    let browserAvailable = false
    try {
      browserAvailable = existsSync(chromium.executablePath())
    } catch {
      browserAvailable = false
    }
    return { status: 'ok', protocol: 1, browserAvailable, interactiveAvailable: interactiveAvailable(), spoolMaxBytes: config.spoolMaxBytes }
  }

  const startTask = async (req: IncomingMessage, res: ServerResponse): Promise<void> => {
    const body = await readJson(req)
    const issues = taskIssues(body, config.fixtureOrigin)
    if (issues.length > 0) throw new HttpError(400, 'validation', 'The task is not valid.', issues)
    const task = asTask(body)
    if (config.spoolMaxBytes > 0) task.limits.maxFileBytes = Math.min(task.limits.maxFileBytes, config.spoolMaxBytes)
    if (tasks.has(task.taskId)) throw new HttpError(409, 'task_running', 'This task is already running.')
    // Clear abandoned spools first; refuse rather than fill the disk.
    await mkdir(config.stagingDir, { recursive: true, mode: 0o750 })
    await spool.sweep({ ttlMs: config.spoolTtlMs, maxBytes: config.spoolMaxBytes, graceMs: SPOOL_GRACE_MS, live: new Set(tasks.keys()) })
    await budget.refresh()
    if (!(await budget.canStart())) {
      throw new HttpError(507, 'spool_full', 'The download spool is full. Finish or delete earlier tasks first.')
    }
    if (tasks.has(task.taskId)) throw new HttpError(409, 'task_running', 'This task is already running.')

    releases.start(task.taskId)
    const controller = new AbortController()
    tasks.set(task.taskId, controller)
    res.writeHead(200, { 'Content-Type': 'application/x-ndjson', 'Cache-Control': 'no-store', 'X-Accel-Buffering': 'no' })
    const emit = (event: WorkerEvent): void => {
      releases.observe(event)
      if (!res.writableEnded) res.write(`${JSON.stringify(event)}\n`)
    }
    const heartbeat = setInterval(() => {
      if (!res.writableEnded) res.write('\n')
    }, HEARTBEAT_MS)
    // The engine going away cancels the task.
    res.on('close', () => {
      if (!res.writableEnded) controller.abort()
    })
    try {
      await runTask(task, { config, spool, locks, emit, signal: controller.signal, budget })
    } finally {
      clearInterval(heartbeat)
      releases.observe({ type: 'end', taskId: task.taskId })
      tasks.delete(task.taskId)
      if (removeOnFinish.delete(task.taskId)) {
        try {
          await spool.removeTask(task.taskId)
          releases.forget(task.taskId)
          await budget.refresh()
        } catch {
          // Preserve unknown entries; later retention may retry owned cleanup.
        }
      }
      if (!res.writableEnded) res.end()
    }
  }

  const serveInteractive = async (res: ServerResponse, id: string, rest: string): Promise<void> => {
    if (!SESSION_ID.test(id) || !logins.has(id)) throw new HttpError(404, 'not_found', 'This sign-in session is not open.')
    if (rest === '' || rest === 'index.html') {
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store', 'X-Frame-Options': 'DENY', 'Referrer-Policy': 'no-referrer' })
      res.end(VIEWER)
      return
    }
    if (rest === 'viewer.js') {
      res.writeHead(200, { 'Content-Type': 'text/javascript; charset=utf-8', 'Cache-Control': 'no-store' })
      res.end(VIEWER_SCRIPT)
      return
    }
    const base = novncDir()
    if (!base || !rest.startsWith('novnc/')) throw new HttpError(404, 'not_found', 'Not found.')
    const relative = decodeURIComponent(rest.slice('novnc/'.length))
    const file = path.resolve(base, relative)
    const allowedRoots = [path.join(base, 'core') + path.sep, path.join(base, 'vendor') + path.sep]
    if (!allowedRoots.some((root) => file.startsWith(root))) throw new HttpError(404, 'not_found', 'Not found.')
    const info = await stat(file).catch(() => null)
    if (!info || !info.isFile()) throw new HttpError(404, 'not_found', 'Not found.')
    res.writeHead(200, {
      'Content-Type': MIME[path.extname(file)] ?? 'application/octet-stream',
      'Content-Length': info.size,
      'Cache-Control': 'no-store',
    })
    createReadStream(file).pipe(res)
  }

  const route = async (req: IncomingMessage, res: ServerResponse): Promise<void> => {
    if (!authorized(req)) throw new HttpError(401, 'unauthorized', 'A valid worker token is required.')
    const url = new URL(req.url ?? '/', 'http://worker.invalid')
    const parts = url.pathname.split('/').filter((part) => part !== '')
    const method = req.method ?? 'GET'
    if (parts[0] !== 'v1') throw new HttpError(404, 'not_found', 'Not found.')

    if (method === 'GET' && parts[1] === 'health' && parts.length === 2) {
      sendJson(res, 200, health())
      return
    }
    if (parts[1] === 'tasks') {
      if (method === 'POST' && parts.length === 2) {
        await startTask(req, res)
        return
      }
      const taskId = parts[2]
      if (method === 'POST' && parts.length === 4 && parts[3] === 'release' && taskId !== undefined) {
        if (!TASK_ID.test(taskId)) throw new HttpError(400, 'validation', 'The task id is not valid.')
        const input = await readJson(req)
        if (typeof input !== 'object' || input === null || Array.isArray(input) || Object.keys(input).length !== 1 || !('itemId' in input) || typeof input.itemId !== 'string' || !input.itemId.startsWith('/') || Buffer.byteLength(input.itemId) > 2048 || /\p{Cc}/u.test(input.itemId)) {
          throw new HttpError(400, 'validation', 'Name exactly one completed item identity.')
        }
        await releases.release(taskId, input.itemId, (index) => spool.removeItem(taskId, index), (bytes) => budget.released(taskId, bytes))
        sendJson(res, 200, { ok: true })
        return
      }
      if (method === 'DELETE' && parts.length === 3 && taskId !== undefined) {
        if (!TASK_ID.test(taskId)) throw new HttpError(400, 'validation', 'The task id is not valid.')
        const running = tasks.get(taskId)
        if (running) {
          removeOnFinish.add(taskId)
          running.abort()
        } else {
          await spool.removeTask(taskId)
          releases.forget(taskId)
          await budget.refresh()
        }
        sendJson(res, 200, { ok: true })
        return
      }
    }
    if (method === 'POST' && parts[1] === 'rules' && parts[2] === 'validate' && parts.length === 3) {
      const body = await readJson(req)
      const definition = typeof body === 'object' && body !== null ? (body as { definition?: unknown }).definition : undefined
      const issues = ruleIssues(definition, config.fixtureOrigin)
      sendJson(res, 200, { valid: issues.length === 0, issues })
      return
    }
    if (parts[1] === 'login-sessions') {
      if (method === 'POST' && parts.length === 2) {
        const body = await readJson(req)
        const issues = loginIssues(body, config.fixtureOrigin)
        if (issues.length > 0) throw new HttpError(400, 'validation', 'The sign-in request is not valid.', issues)
        sendJson(res, 200, await logins.create(asLogin(body)))
        return
      }
      const id = parts[2]
      if (id !== undefined && SESSION_ID.test(id)) {
        if (method === 'GET' && parts[3] === 'status' && parts.length === 4) {
          const status = await logins.status(id)
          if (!status) throw new HttpError(404, 'not_found', 'This sign-in session does not exist.')
          sendJson(res, 200, status)
          return
        }
        if (method === 'POST' && parts[3] === 'complete' && parts.length === 4) {
          const status = await logins.complete(id)
          if (!status) throw new HttpError(404, 'not_found', 'This sign-in session does not exist.')
          sendJson(res, 200, status)
          return
        }
        if (method === 'DELETE' && parts.length === 3) {
          await logins.abandon(id)
          sendJson(res, 200, { ok: true })
          return
        }
      }
    }
    if (method === 'GET' && parts[1] === 'interactive' && parts[2] !== undefined) {
      const prefix = `/v1/interactive/${parts[2]}`
      // The viewer uses relative addresses, so the session address must end with a slash.
      if (url.pathname === prefix) {
        res.writeHead(308, { Location: `${prefix}/` })
        res.end()
        return
      }
      await serveInteractive(res, parts[2], url.pathname.slice(prefix.length + 1))
      return
    }
    throw new HttpError(404, 'not_found', 'Not found.')
  }

  const server = createServer((req, res) => {
    route(req, res).catch((err: unknown) => {
      if (res.headersSent) {
        res.end()
        return
      }
      if (err instanceof HttpError) {
        sendJson(res, err.status, { error: { code: err.code, message: err.message, ...(err.issues ? { issues: err.issues } : {}) } })
      } else if (err instanceof WorkerError) {
        const status = err.kind === 'interactive-unavailable' ? 503 : err.kind === 'display-busy' || err.kind === 'profile-busy' ? 409 : 500
        sendJson(res, status, { error: { code: err.kind, message: err.message } })
      } else if (err instanceof ReleaseError) {
        sendJson(res, err.status, { error: { code: 'release_unavailable', message: err.message } })
      } else {
        sendJson(res, 500, { error: { code: 'internal', message: 'The worker hit an unexpected error.' } })
      }
    })
  })

  // noVNC WebSocket -> local RFB port of the one live sign-in session.
  server.on('upgrade', (req: IncomingMessage, socket: Duplex, head: Buffer) => {
    const url = new URL(req.url ?? '/', 'http://worker.invalid')
    const match = /^\/v1\/interactive\/([0-9a-f]{32})\/websockify$/.exec(url.pathname)
    const id = match?.[1]
    if (!authorized(req) || id === undefined || !logins.has(id)) {
      socket.write('HTTP/1.1 404 Not Found\r\nConnection: close\r\n\r\n')
      socket.destroy()
      return
    }
    bridge.handleUpgrade(req, socket, head, (client) => {
      const rfb = connect({ host: '127.0.0.1', port: logins.vncPort })
      rfb.on('data', (data) => {
        if (client.readyState === client.OPEN) client.send(data, { binary: true })
      })
      client.on('message', (data) => {
        if (Buffer.isBuffer(data)) rfb.write(data)
        else if (Array.isArray(data)) rfb.write(Buffer.concat(data))
        else rfb.write(Buffer.from(data))
      })
      const closeBoth = (): void => {
        rfb.destroy()
        client.close()
      }
      rfb.on('close', closeBoth)
      rfb.on('error', closeBoth)
      client.on('close', closeBoth)
      client.on('error', closeBoth)
    })
  })

  const close = async (): Promise<void> => {
    for (const controller of tasks.values()) controller.abort()
    await logins.closeAll()
    bridge.close()
    await new Promise<void>((resolve) => server.close(() => resolve()))
  }

  return { server, close }
}

const entry = process.argv[1]
if (entry !== undefined && import.meta.url === pathToFileURL(entry).href) {
  // The engine writes the shared token on its first start; wait for it rather than
  // exiting, so the two containers can start in either order.
  const tokenFile = process.env.FILEBRIDGE_WORKER_TOKEN_FILE
  if (tokenFile && !existsSync(tokenFile)) {
    console.log('Waiting for the engine to create the worker token.')
    while (!existsSync(tokenFile)) await new Promise((resolve) => setTimeout(resolve, 1000))
  }
  const config = loadConfig()
  const worker = createWorker(config)
  worker.server.listen(config.port, config.host, () => {
    // No token, path or address detail is logged.
    console.log('FileBridge browser worker is listening.')
  })
  const stop = (): void => {
    void worker.close().then(() => process.exit(0))
  }
  process.on('SIGTERM', stop)
  process.on('SIGINT', stop)
}
