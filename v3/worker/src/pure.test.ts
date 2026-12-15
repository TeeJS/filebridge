// Tests that need no browser: names, hosts, addresses and structural validation.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { filenameKey, parseIssueDate, patternIssues, resolveFolder, sanitizeFilename, sanitizeSegment } from './names.js'
import { isHostname, isPublicAddress, pinHosts, resolverRules, urlProblem } from './net.js'
import type { Rule, Task } from './protocol.js'
import { loginIssues, ruleIssues, taskIssues } from './validate.js'
import { novncDir } from './login.js'

test('the packaged noVNC client is found', () => {
  // noVNC exports only ./core/rfb.js; a lookup of its package.json once made every
  // installation report interactive sign-in as unavailable.
  assert.notEqual(novncDir(), null)
})

const fixture = new URL('http://127.0.0.1:4599')

function rule(overrides: Partial<Rule> = {}): Rule {
  return {
    protocol: 1,
    id: 'example-site',
    name: 'Example Site',
    hosts: ['example.com'],
    auth: { loginUrl: 'https://example.com/login', signedInSelector: '#account', loggedOutUrlIncludes: ['/login'], hosts: ['auth.example.net'] },
    listing: { itemSelector: 'a.item' },
    item: { prepare: [], download: { by: 'role', role: 'link', name: 'Download' } },
    pathPattern: '{site}/{yyyy}-{mm}/{item}',
    downloadHosts: ['cdn.example.com'],
    ...overrides,
  }
}

function task(overrides: Partial<Task> = {}): Task {
  return {
    protocol: 1,
    taskId: '0123456789abcdef0123456789abcdef',
    kind: 'crawl',
    profile: 'example',
    startUrl: 'https://example.com/projects',
    rule: rule(),
    allowedHosts: { navigate: ['example.com'], download: ['cdn.example.com'] },
    seenItemIds: [],
    maxItems: 4,
    runDate: '2026-12-11',
    limits: { downloadStartMs: 30_000, itemMaxMs: 600_000, maxFileBytes: 1_000_000, itemDelayMs: 0 },
    ...overrides,
  }
}

test('sanitizeSegment makes provider text a single safe segment', () => {
  assert.equal(sanitizeSegment('Guns/Ammo: "Mk II"?'), 'Guns Ammo Mk II')
  assert.equal(sanitizeSegment('  trailing dots... '), 'trailing dots')
  assert.equal(sanitizeSegment('..'), '_')
  assert.equal(sanitizeSegment(''), '_')
  assert.equal(sanitizeSegment('NUL'), '_NUL')
  assert.equal(sanitizeSegment('com1.txt'), '_com1.txt')
  assert.equal(sanitizeSegment('.filebridge3-abc.part'), '_.filebridge3-abc.part')
  assert.equal(sanitizeSegment('a\u0000b\tc'), 'a b c')
  assert.equal(Array.from(sanitizeSegment('x'.repeat(400))).length, 150)
})

test('sanitizeFilename keeps the extension when shortening', () => {
  const name = sanitizeFilename(`${'y'.repeat(300)}.zip`)
  assert.ok(name.endsWith('.zip'))
  assert.equal(Array.from(name).length, 150)
  assert.equal(sanitizeFilename('../../etc/passwd'), '.. .. etc passwd')
})

test('filenameKey folds case and Unicode form', () => {
  assert.equal(filenameKey('Café.ZIP'), filenameKey('Café.zip'))
})

test('path patterns accept only known placeholders and safe fixed text', () => {
  assert.deepEqual(patternIssues('{site}/{collection}/{item}'), [])
  assert.ok(patternIssues('{site}/{nope}').length > 0)
  assert.ok(patternIssues('../{item}').length > 0)
  assert.ok(patternIssues('/abs/{item}').length > 0)
  assert.ok(patternIssues('a\\b').length > 0)
  assert.ok(patternIssues('{site').length > 0)
})

test('resolveFolder cannot be steered outside its folder by provider text', () => {
  const values = { site: 'Mystery Makers', collection: '', item: '../../Windows/System32', date: '2026-12-11' }
  assert.equal(resolveFolder('{site}/{collection}/{yyyy}-{mm}/{item}', values), 'Mystery Makers/2026-12/.. .. Windows System32')
  assert.equal(resolveFolder('{site}/{collection}/{item}', { ...values, collection: 'Rings', item: 'Green: Lantern' }), 'Mystery Makers/Rings/Green Lantern')
  assert.throws(() => resolveFolder('{site}/{item}', { ...values, date: '12/11/2026' }))
})

test('address checks refuse every internal range', () => {
  for (const address of ['10.1.2.3', '127.0.0.1', '169.254.169.254', '172.20.0.1', '192.168.1.1', '100.64.0.1', '0.0.0.0', '224.0.0.1', '::1', '::', 'fe80::1', 'fd00::1', '::ffff:10.0.0.1', '::ffff:93.184.216.34', '::10.0.0.1', '192.88.99.1', '240.0.0.1', '255.255.255.255', '64:ff9b::a00:1', '64:ff9b:1::1', '100::1', '2001::1', '2001:db8::1', '2002:a00:1::1', '3fff::1', 'fec0::1', 'ff02::1', 'fe80::1%eth0']) {
    assert.equal(isPublicAddress(address), false, address)
  }
  assert.equal(isPublicAddress('93.184.216.34'), true)
  for (const address of ['2606:2800:220:1:248:1893:25c8:1946', '2a00:1450:4001:81b::200e', '2001:4860:4860::8888', '8.8.8.8', '172.32.0.1', '100.128.0.1']) {
    assert.equal(isPublicAddress(address), true, address)
  }
  assert.equal(isPublicAddress('not-an-address'), false)
})

test('host names are exact DNS names only', () => {
  assert.equal(isHostname('www.example.com'), true)
  for (const bad of ['Example.com', 'example', '*.example.com', 'example.com:443', 'https://example.com', '10.0.0.1', 'example.com/x', '']) {
    assert.equal(isHostname(bad), false, bad)
  }
})

test('urlProblem enforces HTTPS, default port, no credentials and the allow-list', () => {
  const allowed = ['example.com']
  assert.equal(urlProblem('https://example.com/a?b=1', allowed, null), null)
  assert.notEqual(urlProblem('http://example.com/', allowed, null), null)
  assert.notEqual(urlProblem('https://example.com:8443/', allowed, null), null)
  assert.notEqual(urlProblem('https://user:pw@example.com/', allowed, null), null)
  assert.notEqual(urlProblem('https://evil.example.org/', allowed, null), null)
  assert.notEqual(urlProblem('https://127.0.0.1/', allowed, null), null)
  assert.notEqual(urlProblem('http://127.0.0.1:4599/', allowed, null), null)
  assert.notEqual(urlProblem('file:///etc/passwd', allowed, null), null)
  // Fixture mode adds exactly one local origin and nothing else local.
  assert.equal(urlProblem('http://127.0.0.1:4599/projects', allowed, fixture), null)
  assert.notEqual(urlProblem('http://127.0.0.1:4600/', allowed, fixture), null)
  assert.notEqual(urlProblem('http://localhost:4599/', allowed, fixture), null)
})

test('fixture mode pins nothing and refuses any other host', async () => {
  const pins = await pinHosts(['127.0.0.1'], fixture)
  assert.equal(pins.size, 0)
  await assert.rejects(pinHosts(['example.com'], fixture))
  await assert.rejects(pinHosts(['not a host'], null))
})

test('pinning refuses a host with any non-public answer and prefers IPv4', async () => {
  const answers: Record<string, { address: string; family: number }[]> = {
    'good.example.com': [
      { address: '2606:2800:220:1::1', family: 6 },
      { address: '93.184.216.34', family: 4 },
    ],
    'v6only.example.com': [{ address: '2606:2800:220:1::2', family: 6 }],
    'rebind.example.com': [
      { address: '93.184.216.34', family: 4 },
      { address: '192.168.1.10', family: 4 },
    ],
    'inside.example.com': [{ address: '10.0.0.5', family: 4 }],
    'empty.example.com': [],
  }
  const asked: string[] = []
  const resolve = async (host: string): Promise<{ address: string; family: number }[]> => {
    asked.push(host)
    return answers[host] ?? []
  }
  const pins = await pinHosts(['good.example.com', 'GOOD.example.com', 'v6only.example.com'], null, resolve)
  assert.deepEqual([...pins], [['good.example.com', '93.184.216.34'], ['v6only.example.com', '2606:2800:220:1::2']])
  assert.deepEqual(asked, ['good.example.com', 'v6only.example.com'])
  for (const host of ['rebind.example.com', 'inside.example.com', 'empty.example.com']) {
    await assert.rejects(pinHosts(['good.example.com', host], null, resolve), host)
  }
})

test('issue dates are read only from unambiguous forms', () => {
  const cases: [string, string | null][] = [
    ['2026-12-05', '2026-12-05'],
    ['2026-12-05T08:00:00Z', '2026-12-05'],
    ['2026-12', '2026-12-01'],
    ['December 2026', '2026-12-01'],
    ['Posted Dec 5, 2026', '2026-12-05'],
    ['Released on 5 December 2026', '2026-12-05'],
    ['Sept. 3rd, 2026', '2026-09-03'],
    ['  May\n 2026 ', '2026-05-01'],
    ['5/12/2026', null],
    ['Issue 12, 2026', null],
    ['February 30, 2026', null],
    ['2026-13-01', null],
    ['December 1999', null],
    ['', null],
  ]
  for (const [text, expected] of cases) assert.equal(parseIssueDate(text), expected, text)
})

test('resolver rules end by making every other name unresolvable', () => {
  const pins = new Map([
    ['example.com', '93.184.216.34'],
    ['v6.example.com', '2606:2800:220:1::1'],
  ])
  assert.equal(resolverRules(pins, null), 'MAP example.com 93.184.216.34, MAP v6.example.com [2606:2800:220:1::1], MAP * ~NOTFOUND')
  assert.equal(resolverRules(new Map(), fixture), 'EXCLUDE 127.0.0.1, MAP * ~NOTFOUND')
})

test('a well-formed rule and task pass; malformed ones name the field', () => {
  assert.deepEqual(ruleIssues(rule(), null), [])
  assert.deepEqual(taskIssues(task(), null), [])
  const paths = (issues: { path: string }[]): string[] => issues.map((issue) => issue.path)

  assert.ok(paths(ruleIssues(rule({ hosts: ['*.example.com'] }), null)).includes('hosts[0]'))
  assert.ok(paths(ruleIssues(rule({ pathPattern: '../{item}' }), null)).includes('pathPattern'))
  assert.ok(paths(ruleIssues({ ...rule(), item: { prepare: [{ by: 'xpath', selector: '//a' }], download: { by: 'css', selector: '' } } }, null)).includes('item.prepare[0].by'))
  assert.ok(paths(ruleIssues(rule({ auth: { ...rule().auth, loginUrl: 'https://elsewhere.example.org/login' } }), null)).includes('auth.loginUrl'))
  assert.ok(paths(ruleIssues('nope', null)).includes(''))

  assert.ok(paths(taskIssues(task({ taskId: 'ABC' }), null)).includes('taskId'))
  assert.ok(paths(taskIssues(task({ profile: '../x' }), null)).includes('profile'))
  assert.ok(paths(taskIssues(task({ startUrl: 'https://other.example.org/' }), null)).includes('startUrl'))
  assert.ok(paths(taskIssues(task({ startUrl: 'http://127.0.0.1:4599/projects' }), null)).includes('startUrl'))
  assert.ok(paths(taskIssues(task({ maxItems: -1 }), null)).includes('maxItems'))
  assert.ok(paths(taskIssues(task({ runDate: '2026-13-01' }), null)).includes('runDate'))
  assert.ok(paths(taskIssues({ ...task(), stagingDir: '/tmp', limits: { downloadStartMs: 1, itemMaxMs: 1, maxFileBytes: 0, itemDelayMs: -1 } }, null)).includes('limits.maxFileBytes'))
})

test('a login request must start on one of the rule hosts', () => {
  assert.deepEqual(loginIssues({ profile: 'example', startUrl: 'https://example.com/projects', rule: rule() }, null), [])
  assert.ok(loginIssues({ profile: 'example', startUrl: 'https://auth.example.net/', rule: rule() }, null).length > 0)
  assert.ok(loginIssues({ profile: 'x', startUrl: 'https://example.com/', rule: rule() }, null).length > 0)
})
