import assert from 'node:assert/strict'
import { mkdir, mkdtemp, rm } from 'node:fs/promises'
import { request } from 'node:http'
import { connect } from 'node:net'
import { tmpdir } from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { chromium } from 'playwright'
import { startFixtureSite } from './fixture-site.js'
import { startGuardProxy, startPlainBrowser } from './plain-browser.js'

/** The status a plain-http request gets through the proxy. */
function get(port: number, address: string): Promise<number> {
  return new Promise((resolve, reject) => {
    const req = request({ host: '127.0.0.1', port, path: address }, (res) => {
      res.resume()
      resolve(res.statusCode ?? 0)
    })
    req.on('error', reject)
    req.end()
  })
}

/** The first line the proxy answers to a tunnel request. */
function tunnel(port: number, target: string): Promise<string> {
  return new Promise((resolve, reject) => {
    const socket = connect({ host: '127.0.0.1', port }, () => socket.write(`CONNECT ${target} HTTP/1.1\r\nHost: ${target}\r\n\r\n`))
    socket.once('data', (data) => {
      socket.destroy()
      resolve(data.toString().split('\r\n')[0] ?? '')
    })
    socket.once('close', () => resolve(''))
    socket.once('error', reject)
  })
}

test('the sign-in proxy refuses the local network', async () => {
  const site = await startFixtureSite()
  const proxy = await startGuardProxy(null)
  try {
    const port = new URL(site.origin).port
    for (const address of [`http://127.0.0.1:${port}/login`, 'http://10.0.0.5/', 'http://192.168.1.25:17331/', 'file:///etc/passwd']) {
      assert.equal(await get(proxy.port, address), 403, address)
    }
    for (const target of [`127.0.0.1:${port}`, '192.168.1.25:443', '[::1]:443']) {
      assert.match(await tunnel(proxy.port, target), / 403 /, target)
    }
    // A name that points at this machine is refused when it is connected to.
    assert.equal(await get(proxy.port, `http://localhost:${port}/login`), 502)
    assert.doesNotMatch(await tunnel(proxy.port, `localhost:${port}`), / 200 /)
    assert.deepEqual(site.hits, [])
  } finally {
    await proxy.close()
    await site.close()
  }
})

test('the sign-in proxy passes the test site through', async () => {
  const site = await startFixtureSite()
  const proxy = await startGuardProxy(new URL(site.origin))
  try {
    assert.equal(await get(proxy.port, `${site.origin}/login`), 200)
    assert.match(await tunnel(proxy.port, new URL(site.origin).host), / 200 /)
  } finally {
    await proxy.close()
    await site.close()
  }
})

// Windows cannot ask a process to quit with a signal, and the worker only runs on Linux.
test('a sign-in made in the plain browser is there for a run', { skip: process.platform === 'win32' }, async () => {
  const site = await startFixtureSite()
  const proxy = await startGuardProxy(new URL(site.origin))
  const root = await mkdtemp(path.join(tmpdir(), 'fb3-plain-'))
  const profileDir = path.join(root, 'profile')
  await mkdir(profileDir)
  try {
    const browser = await startPlainBrowser({
      profileDir,
      url: `${site.origin}/login?auto=1`,
      proxyPort: proxy.port,
      scratchDir: root,
      extraArgs: ['--headless=new'],
    })
    const started = Date.now()
    while (!site.hits.includes('/projects') && Date.now() - started < 20_000) await new Promise((resolve) => setTimeout(resolve, 100))
    assert.ok(site.hits.includes('/projects'), 'the browser went through the proxy to the site')
    await browser.stop()
    const context = await chromium.launchPersistentContext(profileDir, { headless: true, chromiumSandbox: false })
    try {
      const cookies = await context.cookies(site.origin)
      assert.equal(cookies.find((cookie) => cookie.name === 'session')?.value, 'ok')
    } finally {
      await context.close()
    }
  } finally {
    await proxy.close()
    await site.close()
    await rm(root, { recursive: true, force: true })
  }
})
