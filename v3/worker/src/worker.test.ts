// End-to-end tests against the local fake site. They need Chromium and prove the
// worker's own behaviour only; they are not evidence about any real provider.
import assert from 'node:assert/strict'
import { createHash, randomBytes } from 'node:crypto'
import { existsSync, lstatSync, readFileSync, readdirSync } from 'node:fs'
import { mkdir, mkdtemp, rm } from 'node:fs/promises'
import type { AddressInfo } from 'node:net'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { after, before, test } from 'node:test'
import { installGuard, openContext } from './browser.js'
import type { Config } from './config.js'
import { startFixtureSite } from './fixture-site.js'
import type { FixtureSite } from './fixture-site.js'
import type { Rule, Task, WorkerEvent } from './protocol.js'
import { createWorker } from './server.js'
import type { Worker } from './server.js'

const TOKEN = randomBytes(24).toString('hex')
let site: FixtureSite
let worker: Worker
let base = ''
let root = ''
let config: Config

function taskId(): string {
  return randomBytes(16).toString('hex')
}

function rule(): Rule {
  const host = new URL(site.origin).hostname
  return {
    protocol: 1,
    id: 'fixture-site',
    name: 'Fixture Site',
    hosts: [host],
    auth: { loginUrl: `${site.origin}/login`, signedInSelector: '#account', loggedOutUrlIncludes: ['/login'], hosts: [] },
    listing: { itemSelector: 'a.item', maxScrolls: 2 },
    item: { nameSelector: 'h1.title', prepare: [{ by: 'role', role: 'button', name: 'Show files' }], download: { by: 'role', role: 'link', name: 'Download' }, downloadRows: '.file-row' },
    pathPattern: '{site}/{yyyy}-{mm}/{item}',
    downloadHosts: [host],
  }
}

function task(overrides: Partial<Task> = {}): Task {
  const host = new URL(site.origin).hostname
  return {
    protocol: 1,
    taskId: taskId(),
    kind: 'crawl',
    profile: 'member',
    startUrl: `${site.origin}/projects`,
    rule: rule(),
    allowedHosts: { navigate: [host], download: [host] },
    seenItemIds: [],
    maxItems: 10,
    runDate: '2026-12-11',
    limits: { downloadStartMs: 4000, itemMaxMs: 20_000, maxFileBytes: 100_000, itemDelayMs: 0 },
    ...overrides,
  }
}

async function call(method: string, route: string, body?: unknown, token = TOKEN): Promise<Response> {
  return fetch(base + route, {
    method,
    headers: { Authorization: `Bearer ${token}`, ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  })
}

async function run(t: Task): Promise<WorkerEvent[]> {
  const response = await call('POST', '/v1/tasks', t)
  assert.equal(response.status, 200)
  const text = await response.text()
  return text
    .split('\n')
    .filter((line) => line.trim() !== '')
    .map((line) => JSON.parse(line) as WorkerEvent)
}

function ofType(events: WorkerEvent[], type: WorkerEvent['type']): WorkerEvent[] {
  return events.filter((event) => event.type === type)
}

function end(events: WorkerEvent[]): WorkerEvent {
  const ends = ofType(events, 'end')
  assert.equal(ends.length, 1, 'exactly one end event')
  assert.equal(events[events.length - 1]?.type, 'end', 'end is last')
  return ends[0] as WorkerEvent
}

/** Signs the shared profile in by visiting the fake site's stand-in for a completed login. */
async function signIn(): Promise<void> {
  const events = await run(task({ kind: 'preview', startUrl: `${site.origin}/login?auto=1` }))
  assert.equal(end(events).ok, true, JSON.stringify(events))
}

before(async () => {
  site = await startFixtureSite()
  root = await mkdtemp(path.join(tmpdir(), 'fb3-worker-test-'))
  config = {
    host: '127.0.0.1',
    port: 0,
    token: TOKEN,
    profileDir: path.join(root, 'profiles'),
    stagingDir: path.join(root, 'staging'),
    fixtureOrigin: new URL(site.origin),
    headless: true,
    display: ':99',
    vncPort: 5901,
    spoolTtlMs: 0,
    spoolMaxBytes: 0,
    // The suite must not depend on how full the test machine's disk is.
    spoolReserveBytes: 0,
    spoolFloorBytes: 1,
    listPatienceMs: 0,
  }
  worker = createWorker(config)
  await new Promise<void>((resolve) => worker.server.listen(0, '127.0.0.1', resolve))
  base = `http://127.0.0.1:${(worker.server.address() as AddressInfo).port}`
})

after(async () => {
  await worker.close()
  await site.close()
  await rm(root, { recursive: true, force: true })
})

test('every route refuses a missing or wrong token', async () => {
  for (const [method, route] of [['GET', '/v1/health'], ['POST', '/v1/tasks'], ['DELETE', `/v1/tasks/${taskId()}`], ['POST', '/v1/login-sessions'], ['GET', `/v1/interactive/${taskId()}/`]] as const) {
    assert.equal((await call(method, route, undefined, 'wrong-token')).status, 401, route)
    assert.equal((await fetch(base + route, { method })).status, 401, route)
  }
})

test('health reports real capability', async () => {
  const body = (await (await call('GET', '/v1/health')).json()) as { status: string; protocol: number; browserAvailable: boolean }
  assert.equal(body.status, 'ok')
  assert.equal(body.protocol, 1)
  assert.equal(body.browserAvailable, true)
})

test('an invalid task is refused as JSON before any stream opens', async () => {
  const response = await call('POST', '/v1/tasks', { ...task(), startUrl: 'http://127.0.0.1:1/other' })
  assert.equal(response.status, 400)
  const body = (await response.json()) as { error: { code: string; issues: { path: string }[] } }
  assert.equal(body.error.code, 'validation')
  assert.ok(body.error.issues.some((issue) => issue.path === 'startUrl'))
  // A task cannot start on a private address other than the fixture, even in fixture mode.
  const other = await call('POST', '/v1/tasks', { ...task(), startUrl: 'http://10.0.0.5/projects' })
  assert.equal(other.status, 400)
})

test('rule validation runs no browser', async () => {
  const good = (await (await call('POST', '/v1/rules/validate', { definition: rule() })).json()) as { valid: boolean }
  assert.equal(good.valid, true)
  const bad = (await (await call('POST', '/v1/rules/validate', { definition: { ...rule(), pathPattern: '../{item}' } })).json()) as { valid: boolean; issues: { path: string }[] }
  assert.equal(bad.valid, false)
  assert.ok(bad.issues.some((issue) => issue.path === 'pathPattern'))
})

test('a signed-out profile ends with needs-login and stages nothing', async () => {
  const t = task({ profile: 'stranger' })
  const events = await run(t)
  assert.equal(ofType(events, 'needs-login').length, 1)
  const last = end(events)
  assert.equal(last.stopped, true)
  assert.equal(last.errorKind, 'needs-login')
  assert.equal(ofType(events, 'file-staged').length, 0)
})

test('preview lists items, clicks nothing and leaves no spool', async () => {
  await signIn()
  const t = task({ kind: 'preview' })
  const before = site.hits.length
  const events = await run(t)
  const items = ofType(events, 'item')
  assert.deepEqual(items.slice(0, 2).map((item) => item.itemId), ['/projects/alpha', '/projects/beta'])
  assert.equal(items.length, 10)
  assert.equal(items[0]?.name, 'Alpha: Ring/Set')
  assert.equal(items[0]?.relativeFolder, 'Fixture Site/2026-12/Alpha Ring Set')
  assert.equal(end(events).ok, true)
  assert.equal(site.hits.slice(before).some((hit) => hit.startsWith('/files/')), false, 'preview requested no file')
  assert.equal(existsSync(path.join(config.stagingDir, t.taskId)), false)
  // The other-origin link on the listing points into the local network (localhost), so it is not an item.
  assert.equal(items.some((item) => String(item.itemId).includes('elsewhere')), false)
})

test('crawl stages every file with a matching size and hash, then reports the item', async () => {
  const t = task({ maxItems: 1 })
  const events = await run(t)
  const staged = ofType(events, 'file-staged')
  assert.deepEqual(staged.map((event) => event.filename), ['alpha-1.zip', 'alpha-2.zip'])
  for (const event of staged) {
    const file = path.join(config.stagingDir, String(event.relativeStagedPath))
    const bytes = readFileSync(file)
    assert.equal(bytes.length, event.bytes)
    assert.equal(createHash('sha256').update(bytes).digest('hex'), event.sha256)
    assert.ok(String(event.relativeStagedPath).startsWith(`${t.taskId}/`))
    // The browser's download was given this name, not copied, and its own name is gone.
    assert.equal(lstatSync(file).nlink, 1)
  }
  assert.equal(existsSync(path.join(config.stagingDir, t.taskId, 'scratch')), false, 'scratch space is removed at the end')
  const done = ofType(events, 'item-done')
  assert.equal(done.length, 1)
  assert.equal(done[0]?.ok, true)
  assert.deepEqual(done[0]?.files, ['alpha-1.zip', 'alpha-2.zip'])
  // item-done comes after its files.
  assert.ok(events.indexOf(done[0] as WorkerEvent) > events.indexOf(staged[1] as WorkerEvent))
  assert.equal(end(events).ok, true)
  // No event carries a URL.
  assert.equal(JSON.stringify(events).includes('http://'), false)

  // Deleting the finished task removes only its spool, and is idempotent.
  assert.equal((await call('DELETE', `/v1/tasks/${t.taskId}`)).status, 200)
  assert.equal(existsSync(path.join(config.stagingDir, t.taskId)), false)
  assert.equal((await call('DELETE', `/v1/tasks/${t.taskId}`)).status, 200)
})

test('seen items are skipped, itemIds restrict the run, and maxItems 0 fetches none', async () => {
  const seen = await run(task({ seenItemIds: ['/projects/alpha'], maxItems: 1 }))
  assert.deepEqual(ofType(seen, 'item-start').map((event) => event.itemId), ['/projects/beta'])

  const only = await run(task({ itemIds: ['/projects/beta', '/projects/gone'] }))
  assert.deepEqual(ofType(only, 'item-start').map((event) => event.itemId), ['/projects/beta'])
  const gone = ofType(only, 'item-done').find((event) => event.itemId === '/projects/gone')
  assert.equal(gone?.ok, false)
  assert.equal(gone?.errorKind, 'item-unavailable')

  const none = await run(task({ maxItems: 0 }))
  assert.equal(ofType(none, 'item-start').length, 0)
  assert.equal(end(none).ok, true)
})

test('a limit on drops opens only the newest unfinished ones', async () => {
  await signIn()
  // Only the grid counts: the notices at the top link to items too.
  const listing = { itemSelector: 'main a.item', collectionSelector: 'a.drop', collectionNameSelector: 'h1', maxScrolls: 0 }
  const look = async (overrides: Partial<Task>): Promise<{ events: WorkerEvent[]; opened: string[] }> => {
    site.hits.length = 0
    const events = await run(task({ kind: 'preview', startUrl: `${site.origin}/drops`, rule: { ...rule(), listing, pathPattern: '{collection}/{item}' }, ...overrides }))
    assert.equal(end(events).ok, true, JSON.stringify(events))
    return { events, opened: site.hits.filter((hit) => hit.startsWith('/drops/')) }
  }
  const items = (events: WorkerEvent[], type: WorkerEvent['type'] = 'item'): (string | undefined)[] => ofType(events, type).map((event) => event.itemId)
  const [alpha, beta, big] = ['/projects/alpha', '/projects/beta', '/projects/big']

  const first = await look({ maxCollections: 1 })
  assert.deepEqual(first.opened, ['/drops/drop-3'])
  assert.deepEqual(items(first.events), [beta])
  assert.equal(ofType(first.events, 'item')[0]?.collectionId, '/drops/drop-3')
  assert.equal(ofType(first.events, 'item')[0]?.relativeFolder, 'Theme of drop-3/Beta')
  assert.deepEqual(ofType(first.events, 'collection').map((event) => event.done), [false])

  // The newest is finished now. That is found out once, and the next one is opened too.
  const second = await look({ maxCollections: 1, seenItemIds: [beta] })
  assert.deepEqual(second.opened, ['/drops/drop-3', '/drops/drop-2'])
  assert.deepEqual(items(second.events), [alpha, big])
  assert.deepEqual(ofType(second.events, 'collection').map((event) => event.done), [true, false])

  // A finished older drop is left alone; the newest is looked at again.
  const third = await look({ maxCollections: 1, seenItemIds: [alpha, beta, big], doneCollectionIds: ['/drops/drop-3', '/drops/drop-2'] })
  assert.deepEqual(third.opened, ['/drops/drop-3', '/drops/drop-1'])

  const all = await look({ seenItemIds: [beta] })
  assert.equal(all.opened.length, 3, 'without a limit every drop is opened')
  assert.equal(ofType(all.events, 'collection').length, 0)

  const crawl = await look({ kind: 'crawl', itemIds: [alpha], collectionIds: ['/drops/drop-2'] })
  assert.deepEqual(crawl.opened, ['/drops/drop-2'])
  assert.deepEqual(items(crawl.events, 'item-start'), [alpha])
})

test('a slow list is read to its end, and a run opens its drops without it', async () => {
  await signIn()
  const listing = { itemSelector: 'main a.item', collectionSelector: 'a.drop', collectionNameSelector: 'h1', maxScrolls: 5 }
  const look = async (overrides: Partial<Task>): Promise<{ events: WorkerEvent[]; opened: string[] }> => {
    site.hits.length = 0
    const events = await run(task({ startUrl: `${site.origin}/slow-drops`, rule: { ...rule(), listing, pathPattern: '{collection}/{item}' }, ...overrides }))
    assert.equal(end(events).ok, true, JSON.stringify(events))
    return { events, opened: site.hits.filter((hit) => hit.startsWith('/drops/')) }
  }
  config.listPatienceMs = 5000
  try {
    const all = await look({ kind: 'preview', seenItemIds: ['/projects/slow'] })
    assert.deepEqual(all.opened, ['/drops/drop-3', '/drops/drop-2', '/drops/drop-1'])
  } finally {
    config.listPatienceMs = 0
  }
  // Without any patience the list shows only the newest drop, and the run doesn't need it.
  const crawl = await look({ itemIds: ['/projects/alpha'], collectionIds: ['/drops/drop-2'] })
  assert.deepEqual(crawl.opened, ['/drops/drop-2'])
  const done = ofType(crawl.events, 'item-done')
  assert.deepEqual(done.map((event) => [event.itemId, event.ok]), [['/projects/alpha', true]])
  assert.equal(done[0]?.relativeFolder, 'Theme of drop-2/Alpha Ring Set')
})

test('drops the owner has are never opened, and the number names the folder', async () => {
  await signIn()
  const listing = { itemSelector: 'main a.item', collectionSelector: 'a.drop', collectionNameSelector: 'h1', collectionNumbers: [{ prefix: '/drops/drop-', label: '#' }], maxScrolls: 0 }
  const numbered = { ...rule(), listing, pathPattern: '{number} - {collection}/{item}' }
  const look = async (ownedCollections: string[]): Promise<{ events: WorkerEvent[]; opened: string[] }> => {
    site.hits.length = 0
    const events = await run(task({ kind: 'preview', startUrl: `${site.origin}/drops`, rule: numbered, maxCollections: 1, ownedCollections }))
    assert.equal(end(events).ok, true, JSON.stringify(events))
    return { events, opened: site.hits.filter((hit) => hit.startsWith('/drops/')) }
  }
  const second = await look(['#3'])
  assert.deepEqual(second.opened, ['/drops/drop-2'], 'the newest is skipped too when the owner has it')
  assert.equal(ofType(second.events, 'item')[0]?.relativeFolder, '#2 - Theme of drop-2/Alpha Ring Set')
  const none = await look(['#1', '#2', '#3'])
  assert.deepEqual(none.opened, [])
  assert.equal(ofType(none.events, 'item').length, 0)

  const missing = await call('POST', '/v1/rules/validate', { definition: { ...numbered, listing: { ...listing, collectionNumbers: undefined } } })
  assert.match(await missing.text(), /collectionNumbers/)
})

test('the pauses between pages and between files are kept', async () => {
  await signIn()
  const started = Date.now()
  // Alpha has two files, so one pause falls between them.
  const events = await run(task({ itemIds: ['/projects/alpha'], limits: { downloadStartMs: 4000, itemMaxMs: 20_000, maxFileBytes: 100_000, itemDelayMs: 0, fileDelayMs: 2000 } }))
  assert.equal(end(events).ok, true, JSON.stringify(events))
  assert.equal(ofType(events, 'file-staged').length, 2)
  assert.ok(Date.now() - started >= 2000, 'the second file did not wait')
  // Someone watching can tell a pause from a download, and which file it is.
  assert.deepEqual(ofType(events, 'phase').filter((event) => event.phase === 'pausing').map((event) => event.seconds), [2])
  const progress = ofType(events, 'progress')
  assert.deepEqual([...new Set(progress.map((event) => `${event.file}/${event.fileCount}`))], ['1/2', '2/2'])
  assert.equal(progress[0]?.filename, undefined)
  assert.ok(progress.some((event) => event.filename === 'alpha-1.zip'))
})

test('an empty listing is an error, not a successful empty run', async () => {
  const events = await run(task({ startUrl: `${site.origin}/empty` }))
  assert.equal(ofType(events, 'fatal')[0]?.errorKind, 'no-items')
  assert.equal(end(events).ok, false)
})

/** Crawls one named fixture item and returns its single item-done event. */
async function failing(itemId: string, limits: Partial<Task['limits']> = {}): Promise<{ events: WorkerEvent[]; t: Task; done: WorkerEvent | undefined }> {
  const t = task({ itemIds: [`/projects/${itemId}`], limits: { ...task().limits, ...limits } })
  const events = await run(t)
  return { events, t, done: ofType(events, 'item-done')[0] }
}

function stagedFiles(t: Task): string[] {
  const dir = path.join(config.stagingDir, t.taskId)
  return existsSync(dir) ? readdirSync(dir).filter((name) => name.startsWith('i')) : []
}

test('a file that the page builds itself is downloaded like any other', async () => {
  await signIn()
  const events = await run(task({ itemIds: ['/projects/inpage'] }))
  assert.equal(end(events).ok, true, JSON.stringify(events))
  assert.equal(ofType(events, 'item-done')[0]?.ok, true, JSON.stringify(events))
  const files = ofType(events, 'file-staged')
  assert.deepEqual(files.map((event) => event.filename), ['model.zip', 'photos.zip'])
  assert.equal(files[1]?.sha256, createHash('sha256').update('PHOTOS').digest('hex'))
  assert.equal(files[1]?.finalUrlHost, '127.0.0.1')
})

test('a missing button is named in plain words', async () => {
  await signIn()
  const item = rule().item
  for (const [changed, part] of [
    [{ ...item, prepare: [{ by: 'role', role: 'button', name: 'No such button' }] }, '"prepare"'],
    [{ ...item, downloadRows: '.no-such-row' }, '"downloadRows"'],
    [{ prepare: item.prepare, download: { by: 'css', selector: '.no-such-link' } }, '"download"'],
  ] as [Rule['item'], string][]) {
    const events = await run(task({ rule: { ...rule(), item: changed }, itemIds: ['/projects/beta'] }))
    const [done] = ofType(events, 'item-done')
    assert.equal(done?.errorKind, 'download-control-missing')
    assert.ok(done?.error?.includes(part), done?.error)
  }
})

test('duplicate file names fail the item and remove its staged files', async () => {
  const { events, t, done } = await failing('dup')
  assert.equal(done?.ok, false)
  assert.equal(done?.errorKind, 'duplicate-filename')
  assert.deepEqual(stagedFiles(t), [])
  // The run itself is not stopped by one failed item.
  assert.equal(end(events).stopped, false)
})

test('a web page delivered as a file is refused', async () => {
  const { t, done } = await failing('html')
  assert.equal(done?.errorKind, 'html-response')
  assert.deepEqual(stagedFiles(t), [])
})

test('a download that never starts fails the item', async () => {
  const { done } = await failing('broken')
  assert.equal(done?.ok, false)
  assert.equal(done?.errorKind, 'download-not-started')
  assert.match(done?.error ?? '', /After the click the page was/)
})

test('a site that answers a click with a pop-up and no file is quoted in the note', async () => {
  const { done } = await failing('nofile', { downloadStartMs: 1500 })
  assert.equal(done?.errorKind, 'site-no-file')
  assert.match(done?.error ?? '', /The site says this item has no file: "File not found\."/)
})

test('a site that pauses downloads stops the run at once and is quoted', async () => {
  await signIn()
  const events = await run(task({ itemIds: ['/projects/paused', '/projects/beta'], limits: { ...task().limits, downloadStartMs: 3000 } }))
  const done = ofType(events, 'item-done')
  assert.equal(done.length, 1, JSON.stringify(events))
  assert.equal(done[0]?.errorKind, 'downloads-paused')
  assert.equal(end(events).errorKind, 'downloads-paused')
  assert.match(end(events).error ?? '', /The site has paused downloads: "We temporarily paused downloads\. You can download again from 1:33 PM\."/)
})

test('a file from a local network address is blocked and reported by host only', async () => {
  const { events, done } = await failing('offhost')
  assert.equal(done?.ok, false)
  assert.ok(ofType(events, 'blocked-request').some((event) => event.finalUrlHost === 'localhost'))
})

test('an oversize file is cancelled and nothing is staged', async () => {
  const { t, done } = await failing('big')
  assert.equal(done?.errorKind, 'too-large')
  assert.deepEqual(stagedFiles(t), [])
})

test('a stalled download fails at the item time limit', async () => {
  const { t, done } = await failing('slow', { itemMaxMs: 3000 })
  assert.equal(done?.errorKind, 'timeout')
  assert.deepEqual(stagedFiles(t), [])
})

test('cancelling a running task ends it as cancelled and releases the profile', async () => {
  const t = task({ itemIds: ['/projects/slow'], limits: { ...task().limits, itemMaxMs: 60_000 } })
  const response = await fetch(`${base}/v1/tasks`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${TOKEN}`, 'Content-Type': 'application/json' },
    body: JSON.stringify(t),
  })
  const reader = response.body?.getReader()
  await reader?.read()
  assert.equal((await call('DELETE', `/v1/tasks/${t.taskId}`)).status, 200)
  let text = ''
  for (;;) {
    const chunk = await reader?.read()
    if (!chunk || chunk.done) break
    text += Buffer.from(chunk.value).toString('utf8')
  }
  assert.ok(text.includes('"type":"end"'))
  assert.ok(text.includes('"errorKind":"cancelled"'))
  assert.deepEqual(stagedFiles(t), [])
  // The profile is free again.
  const next = await run(task({ kind: 'preview' }))
  assert.equal(end(next).ok, true)
})

test('a second task on a busy profile is refused without touching it', async () => {
  const first = run(task({ itemIds: ['/projects/slow'], limits: { ...task().limits, itemMaxMs: 5000 } }))
  await new Promise((resolve) => setTimeout(resolve, 500))
  const second = await run(task({ kind: 'preview' }))
  const firstEvents = await first
  const busy = [firstEvents, second].filter((events) => end(events).errorKind === 'profile-busy')
  assert.equal(busy.length, 1)
})

test('the request guard blocks the local network and nothing else', async () => {
  // The fake site is the one local origin allowed in fixture mode. The same server under
  // another name (localhost) or another local port is refused, as the LAN is in production.
  const scratchDir = path.join(root, 'guard-scratch')
  await mkdir(path.join(scratchDir, 'downloads'), { recursive: true })
  const context = await openContext(config, { profile: 'guard-proof', scratchDir, headless: true })
  const blocked: string[] = []
  try {
    await installGuard(context, config.fixtureOrigin, (host) => blocked.push(host))
    const page = context.pages()[0] ?? (await context.newPage())
    const port = new URL(site.origin).port
    const response = await page.goto(`${site.origin}/login`)
    assert.equal(response?.status(), 200)
    assert.equal(await page.locator('h1').textContent(), 'Sign in')
    for (const address of [`http://localhost:${port}/login`, 'http://127.0.0.1:1/', 'http://10.0.0.5/', 'http://192.168.1.25:17331/']) {
      await assert.rejects(page.goto(address), /ERR_BLOCKED_BY_CLIENT/, address)
    }
    assert.ok(blocked.includes('localhost'))
  } finally {
    await context.close()
  }
})

test('the issue date on an item page sets the folder and is reported', async () => {
  const dated = rule()
  dated.item.dateSelector = 'time.issued'
  const events = await run(task({ kind: 'preview', rule: dated, itemIds: ['/projects/alpha', '/projects/beta'] }))
  const items = ofType(events, 'item')
  assert.equal(items[0]?.issueDate, '2026-03-01')
  assert.equal(items[0]?.relativeFolder, 'Fixture Site/2026-03/Alpha Ring Set')
  // No date element on this page: the run date is used and no issue date is claimed.
  assert.equal(items[1]?.issueDate, undefined)
  assert.equal(items[1]?.relativeFolder, 'Fixture Site/2026-12/Beta')
})

test('a file that does not fit the spool budget stops the task as spool_full and keeps earlier items', async () => {
  await signIn()
  // 210 kB, of which an eighth is the cache allowance. The 200 kB file is under the limit on
  // its own, so it is not refused as too large, but with the allowance it does not fit.
  const staging = path.join(root, 'staging-small')
  const small = createWorker({ ...config, stagingDir: staging, spoolMaxBytes: 210_000, spoolFloorBytes: 1 })
  await new Promise<void>((resolve) => small.server.listen(0, '127.0.0.1', resolve))
  const smallBase = `http://127.0.0.1:${(small.server.address() as AddressInfo).port}`
  try {
    // In listing order: beta, then big, then offhost, which must never be started.
    const t = task({ itemIds: ['/projects/beta', '/projects/big', '/projects/offhost'], limits: { ...task().limits, maxFileBytes: 1_000_000 } })
    const response = await fetch(`${smallBase}/v1/tasks`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${TOKEN}`, 'Content-Type': 'application/json' },
      body: JSON.stringify(t),
    })
    assert.equal(response.status, 200)
    const events = (await response.text())
      .split('\n')
      .filter((line) => line.trim() !== '')
      .map((line) => JSON.parse(line) as WorkerEvent)
    const done = ofType(events, 'item-done')
    const byId = (itemId: string): WorkerEvent | undefined => done.find((event) => event.itemId === itemId)
    assert.equal(byId('/projects/beta')?.ok, true, JSON.stringify(events))
    assert.equal(byId('/projects/big')?.ok, false)
    assert.equal(byId('/projects/big')?.errorKind, 'spool-full')
    const last = end(events)
    assert.equal(last.ok, false)
    assert.equal(last.stopped, true)
    assert.equal(last.errorKind, 'spool_full')
    // Nothing was started after the spool filled.
    const started = ofType(events, 'item-start').map((event) => event.itemId)
    assert.equal(started[started.length - 1], '/projects/big')
    // The earlier item's file is still staged; the one that did not fit left nothing behind.
    const dir = path.join(staging, t.taskId)
    const staged = readdirSync(dir).filter((name) => name.startsWith('i'))
    assert.equal(staged.length, 1)
    assert.equal(readFileSync(path.join(dir, staged[0] as string), 'utf8'), 'BETA')
    assert.equal(existsSync(path.join(dir, 'scratch')), false)
  } finally {
    await small.close()
  }
})

test('the staging directory holds only task-id directories', () => {
  if (!existsSync(config.stagingDir)) return
  for (const name of readdirSync(config.stagingDir)) assert.match(name, /^[0-9a-f]{32}$/)
})
