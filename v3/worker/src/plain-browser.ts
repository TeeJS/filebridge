// The browser a person signs in with: ordinary Chromium, started with no automation
// attached. Google refuses to sign in a browser that a program is driving. Nothing is
// attached to watch its requests, so it reaches the network through a small proxy in
// this process that keeps the one network rule: never the local network.
import { spawn } from 'node:child_process'
import type { ChildProcess } from 'node:child_process'
import { lookup } from 'node:dns'
import { rm } from 'node:fs/promises'
import { createServer, request as httpRequest } from 'node:http'
import { connect, isIP } from 'node:net'
import type { AddressInfo, LookupFunction, Socket } from 'node:net'
import path from 'node:path'
import { chromium } from 'playwright'
import { isPublicAddress, urlProblem } from './net.js'

export interface GuardProxy {
  port: number
  close: () => Promise<void>
}

/**
 * Resolves a name for one connection and refuses it when any answer is private. The
 * connection uses exactly these answers, so a name cannot change between check and use.
 */
const publicLookup: LookupFunction = (hostname, options, callback) => {
  lookup(hostname, { ...options, all: true }, (err, answers) => {
    const first = answers?.[0]
    if (err || !first) {
      callback(err ?? new Error('the name does not resolve'), '')
      return
    }
    if (answers.some((entry) => !isPublicAddress(entry.address))) {
      callback(new Error('a local network address'), '')
      return
    }
    if (options.all) callback(null, answers)
    else callback(null, first.address, first.family)
  })
}

/** How to reach an address the sign-in browser asks for, or null when it may not. */
function route(raw: string, fixture: URL | null): { host: string; port: number; lookup?: LookupFunction } | null {
  if (urlProblem(raw, fixture) !== null) return null
  const url = new URL(raw)
  const host = url.hostname.replace(/^\[|\]$/g, '')
  const port = Number(url.port || (url.protocol === 'https:' ? 443 : 80))
  if (fixture && url.origin === fixture.origin) return { host, port }
  // urlProblem has already refused a private IP address written out.
  if (isIP(host) !== 0) return { host, port }
  return { host, port, lookup: publicLookup }
}

export async function startGuardProxy(fixture: URL | null): Promise<GuardProxy> {
  const sockets = new Set<Socket>()
  const track = (socket: Socket): void => {
    sockets.add(socket)
    socket.once('close', () => sockets.delete(socket))
  }

  // Plain http: the browser sends the whole address as the request path.
  const server = createServer((req, res) => {
    const target = route(req.url ?? '', fixture)
    if (!target) {
      res.writeHead(403).end()
      return
    }
    const url = new URL(req.url ?? '')
    const upstream = httpRequest(
      { host: target.host, port: target.port, lookup: target.lookup, method: req.method, path: url.pathname + url.search, headers: req.headers },
      (answer) => {
        res.writeHead(answer.statusCode ?? 502, answer.headers)
        answer.pipe(res)
      },
    )
    upstream.on('error', () => {
      if (!res.headersSent) res.writeHead(502)
      res.end()
    })
    req.pipe(upstream)
  })
  server.on('connection', track)

  // https and secure WebSockets: a tunnel to one host and port.
  server.on('connect', (req, client: Socket, head: Buffer) => {
    client.on('error', () => client.destroy())
    const fixtureTunnel = fixture !== null && req.url === fixture.host
    const target = route(`${fixtureTunnel ? fixture.protocol : 'https:'}//${req.url ?? ''}`, fixture)
    if (!target) {
      client.end('HTTP/1.1 403 Forbidden\r\n\r\n')
      return
    }
    const upstream = connect({ host: target.host, port: target.port, lookup: target.lookup }, () => {
      client.write('HTTP/1.1 200 Connection Established\r\n\r\n')
      upstream.write(head)
      upstream.pipe(client)
      client.pipe(upstream)
    })
    track(upstream)
    upstream.on('error', () => client.destroy())
    upstream.on('close', () => client.destroy())
    client.on('close', () => upstream.destroy())
  })

  await new Promise<void>((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  return {
    port: (server.address() as AddressInfo).port,
    close: () =>
      new Promise<void>((resolve) => {
        server.close(() => resolve())
        for (const socket of sockets) socket.destroy()
      }),
  }
}

export interface PlainBrowserOptions {
  profileDir: string
  url: string
  proxyPort: number
  /** Deleted after the sign-in. It is the browser's home, so anything saved goes with it. */
  scratchDir: string
  display?: string
  extraArgs?: string[]
}

export interface PlainBrowser {
  child: ChildProcess
  /** Asks the browser to quit, which saves its cookies, and waits until it has. */
  stop: () => Promise<void>
}

export async function startPlainBrowser(options: PlainBrowserOptions): Promise<PlainBrowser> {
  // Left behind by a browser that was killed; the caller holds the profile's lock.
  for (const name of ['SingletonLock', 'SingletonCookie', 'SingletonSocket']) {
    await rm(path.join(options.profileDir, name), { force: true })
  }
  const env: Record<string, string | undefined> = { ...process.env, HOME: options.scratchDir }
  if (options.display) env.DISPLAY = options.display
  const child = spawn(
    chromium.executablePath(),
    [
      `--user-data-dir=${options.profileDir}`,
      // The same cookie storage Playwright uses, so later runs can read the sign-in.
      '--password-store=basic',
      '--use-mock-keychain',
      // As for tasks: the container is the wall.
      '--no-sandbox',
      `--proxy-server=http://127.0.0.1:${options.proxyPort}`,
      // Send local addresses to the proxy too, so that it refuses them.
      '--proxy-bypass-list=<-loopback>',
      `--disk-cache-dir=${path.join(options.scratchDir, 'cache')}`,
      '--disable-quic',
      '--force-webrtc-ip-handling-policy=disable_non_proxied_udp',
      '--disable-background-networking',
      '--disable-sync',
      '--disable-dev-shm-usage',
      '--no-first-run',
      '--no-default-browser-check',
      '--hide-crash-restore-bubble',
      '--window-position=0,0',
      '--window-size=1280,900',
      ...(options.extraArgs ?? []),
      options.url,
    ],
    { env, stdio: 'ignore' },
  )
  const exited = new Promise<void>((resolve) => {
    child.once('exit', () => resolve())
    child.once('error', () => resolve())
  })
  await new Promise<void>((resolve, reject) => {
    child.once('spawn', resolve)
    child.once('error', reject)
  })
  return {
    child,
    stop: async () => {
      if (child.exitCode !== null || child.signalCode !== null) return
      child.kill('SIGTERM')
      const force = setTimeout(() => child.kill('SIGKILL'), 10_000)
      await exited
      clearTimeout(force)
    },
  }
}
