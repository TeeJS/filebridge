// Spool cleanup tests. They use a temporary directory and no browser.
import assert from 'node:assert/strict'
import { existsSync } from 'node:fs'
import { mkdir, mkdtemp, rm, symlink, utimes, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { test } from 'node:test'
import { Spool } from './spool.js'

const HOUR = 3_600_000
const NOW = Date.UTC(2026, 11, 12, 12)

function id(letter: string): string {
  return letter.repeat(32)
}

/** Makes a task spool holding one file of the given size, last touched ageHours ago. */
async function makeTask(root: string, name: string, bytes: number, ageHours: number): Promise<void> {
  const dir = path.join(root, name)
  await mkdir(dir, { recursive: true })
  await writeFile(path.join(dir, 'i0001-f001'), Buffer.alloc(bytes))
  const when = new Date(NOW - ageHours * HOUR)
  await utimes(dir, when, when)
}

async function withRoot(run: (root: string) => Promise<void>): Promise<void> {
  const root = await mkdtemp(path.join(tmpdir(), 'fb3-spool-test-'))
  try {
    await run(root)
  } finally {
    await rm(root, { recursive: true, force: true })
  }
}

test('sweep removes only expired task spools and never unknown entries', async () => {
  await withRoot(async (root) => {
    await makeTask(root, id('a'), 10, 100)
    await makeTask(root, id('b'), 10, 1)
    await makeTask(root, id('c'), 10, 100)
    await makeTask(root, 'not-a-task', 10, 100)
    await writeFile(path.join(root, id('d')), 'a file with a task-id name')
    const when = new Date(NOW - 100 * HOUR)
    await utimes(path.join(root, id('d')), when, when)

    const result = await new Spool(root).sweep({ ttlMs: 72 * HOUR, maxBytes: 0, graceMs: HOUR, live: new Set([id('c')]), now: NOW })
    assert.deepEqual(result.removed, [id('a')])
    assert.equal(result.bytes, 20)
    assert.equal(existsSync(path.join(root, id('a'))), false)
    for (const kept of [id('b'), id('c'), id('d'), 'not-a-task']) assert.equal(existsSync(path.join(root, kept)), true, kept)
  })
})

test('quota removes the oldest finished spools first and spares live and recent ones', async () => {
  await withRoot(async (root) => {
    await makeTask(root, id('a'), 400, 30)
    await makeTask(root, id('b'), 400, 20)
    await makeTask(root, id('c'), 400, 10)
    await makeTask(root, id('d'), 400, 40)
    await makeTask(root, id('e'), 400, 0.1)

    const spool = new Spool(root)
    const result = await spool.sweep({ ttlMs: 0, maxBytes: 1000, graceMs: HOUR, live: new Set([id('d')]), now: NOW })
    assert.deepEqual(result.removed, [id('a'), id('b'), id('c')])
    // The live and the recent spool stay even though the total is still over the limit.
    assert.equal(result.bytes, 800)
    assert.equal(existsSync(path.join(root, id('d'))), true)
    assert.equal(existsSync(path.join(root, id('e'))), true)

    const under = await spool.sweep({ ttlMs: 0, maxBytes: 1000, graceMs: HOUR, live: new Set(), now: NOW })
    assert.deepEqual(under.removed, [])
  })
})

test('sweep does not follow a symbolic link named like a task', async (t) => {
  await withRoot(async (root) => {
    const outside = await mkdtemp(path.join(tmpdir(), 'fb3-spool-outside-'))
    try {
      await writeFile(path.join(outside, 'keep.txt'), 'keep')
      try {
        await symlink(outside, path.join(root, id('f')), 'dir')
      } catch {
        t.skip('symbolic links are not permitted here')
        return
      }
      const old = new Date(NOW - 100 * HOUR)
      await utimes(outside, old, old)
      const result = await new Spool(root).sweep({ ttlMs: HOUR, maxBytes: 1, graceMs: 0, live: new Set(), now: NOW })
      assert.deepEqual(result.removed, [])
      assert.equal(existsSync(path.join(outside, 'keep.txt')), true)
    } finally {
      await rm(outside, { recursive: true, force: true })
    }
  })
})

test('a missing spool directory sweeps to nothing', async () => {
  const result = await new Spool(path.join(tmpdir(), 'fb3-spool-missing', id('0'))).sweep({ ttlMs: HOUR, maxBytes: 1, graceMs: 0, live: new Set() })
  assert.deepEqual(result, { removed: [], bytes: 0 })
})
