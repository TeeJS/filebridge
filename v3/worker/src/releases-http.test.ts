// Real sandboxed Chromium against disposable loopback fixtures only.
import assert from 'node:assert/strict'
import { randomBytes } from 'node:crypto'
import { mkdtemp, readFile, rm, stat } from 'node:fs/promises'
import type { AddressInfo } from 'node:net'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { test } from 'node:test'
import type { Config } from './config.js'
import { startFixtureSite } from './fixture-site.js'
import type { Rule, Task, WorkerEvent } from './protocol.js'
import { createWorker } from './server.js'

test('private release route removes completed owned items only and live DELETE cleans up after cancellation', async () => {
  const site = await startFixtureSite(['beta', 'slow'])
  const root = await mkdtemp(path.join(tmpdir(), 'fb3-release-fixture-'))
  const token = randomBytes(24).toString('hex')
  const config: Config = { host: '127.0.0.1', port: 0, token, profileDir: path.join(root, 'profiles'), stagingDir: path.join(root, 'spool'), fixtureOrigin: new URL(site.origin), headless: true, display: ':99', vncPort: 5901, spoolTtlMs: 0, spoolMaxBytes: 0, spoolReserveBytes: 0, spoolFloorBytes: 1, listPatienceMs: 0 }
  const worker = createWorker(config)
  await new Promise<void>((resolve) => worker.server.listen(0, '127.0.0.1', resolve))
  const base = `http://127.0.0.1:${(worker.server.address() as AddressInfo).port}`
  const host = new URL(site.origin).hostname
  const rule: Rule = { protocol: 1, id: 'release-fixture', name: 'Release fixture', hosts: [host], auth: { loginUrl: `${site.origin}/login`, signedInSelector: '#account', loggedOutUrlIncludes: ['/login'], hosts: [] }, listing: { itemSelector: 'a.item', maxScrolls: 1 }, item: { nameSelector: 'h1.title', prepare: [{ by: 'role', role: 'button', name: 'Show files' }], download: { by: 'role', role: 'link', name: 'Download' }, downloadRows: '.file-row' }, pathPattern: '{site}/{item}', downloadHosts: [host] }
  const task = (overrides: Partial<Task> = {}): Task => ({ protocol: 1, taskId: randomBytes(16).toString('hex'), kind: 'crawl', profile: 'release-member', startUrl: `${site.origin}/projects`, rule, allowedHosts: { navigate: [host], download: [host] }, seenItemIds: [], maxItems: 2, runDate: '2026-12-12', limits: { downloadStartMs: 4000, itemMaxMs: 10_000, maxFileBytes: 1000_000, itemDelayMs: 0 }, ...overrides })
  const call = (method: string, route: string, body?: unknown, bearer = token): Promise<Response> => fetch(base + route, { method, headers: { Authorization: `Bearer ${bearer}`, ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) }, ...(body === undefined ? {} : { body: JSON.stringify(body) }) })
  const events = async (input: Task): Promise<WorkerEvent[]> => {
    const response = await call('POST', '/v1/tasks', input)
    assert.equal(response.status, 200)
    return (await response.text()).split('\n').filter((line) => line.trim()).map((line) => JSON.parse(line) as WorkerEvent)
  }
  try {
    const login = await events(task({ kind: 'preview', startUrl: `${site.origin}/login?auto=1` }))
    assert.equal(login.at(-1)?.ok, true, JSON.stringify(login))
    const input = task({ itemIds: ['/projects/beta'], maxItems: 1 })
    const result = await events(input)
    assert.equal(result.at(-1)?.ok, true, JSON.stringify(result))
    const file = result.find((event) => event.type === 'file-staged')!
    const artifact = path.join(config.stagingDir, file.relativeStagedPath!)
    assert.equal(await readFile(artifact, 'utf8'), 'BETA')
    const route = `/v1/tasks/${input.taskId}/release`
    assert.equal((await call('POST', route, { itemId: '/projects/beta' }, 'wrong-token')).status, 401)
    assert.equal((await call('POST', route, { itemId: '/projects/beta', itemIndex: 1 })).status, 400)
    assert.equal((await call('POST', route, { itemId: '/projects/other' })).status, 404)
    assert.equal(await readFile(artifact, 'utf8'), 'BETA')
    for (let retry = 0; retry < 2; retry += 1) assert.equal((await call('POST', route, { itemId: '/projects/beta' })).status, 200)
    await assert.rejects(stat(artifact), { code: 'ENOENT' })
    assert.equal((await call('DELETE', `/v1/tasks/${input.taskId}`)).status, 200)

    const slow = task({ itemIds: ['/projects/beta', '/projects/slow'], maxItems: 2 })
    const response = await call('POST', '/v1/tasks', slow)
    assert.equal(response.status, 200)
    const reader = response.body!.getReader()
    let text = ''
    while (!text.includes('"itemId":"/projects/slow"')) {
      const next = await reader.read()
      assert.equal(next.done, false, text)
      text += new TextDecoder().decode(next.value)
    }
    const liveEvents = text.split('\n').slice(0, -1).filter((line) => line.trim()).map((line) => JSON.parse(line) as WorkerEvent)
    const liveFile = liveEvents.find((event) => event.type === 'file-staged' && event.itemId === '/projects/beta')!
    assert.ok(liveFile)
    assert.equal((await call('POST', `/v1/tasks/${slow.taskId}/release`, { itemId: '/projects/beta' })).status, 200)
    await assert.rejects(stat(path.join(config.stagingDir, liveFile.relativeStagedPath!)), { code: 'ENOENT' })
    assert.equal((await call('DELETE', `/v1/tasks/${slow.taskId}`)).status, 200)
    for (;;) { const next = await reader.read(); if (next.done) break; text += new TextDecoder().decode(next.value) }
    assert.ok(text.includes('"errorKind":"cancelled"'), text)
    await assert.rejects(stat(path.join(config.stagingDir, slow.taskId)), { code: 'ENOENT' })
  } finally {
    await worker.close()
    await site.close()
    assert.ok(path.resolve(root).startsWith(path.resolve(tmpdir()) + path.sep) && path.basename(root).startsWith('fb3-release-fixture-'))
    await rm(root, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
  }
})
