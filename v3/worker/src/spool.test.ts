// Spool ownership and cleanup tests. They use a temporary directory and no browser.
import assert from 'node:assert/strict'
import { existsSync } from 'node:fs'
import { mkdir, mkdtemp, readFile, rm, symlink, utimes, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { test } from 'node:test'
import { Spool } from './spool.js'

const HOUR = 3_600_000
const NOW = Date.UTC(2026, 11, 12, 12)
const MANIFEST = '.filebridge-task.json'

function id(letter: string): string {
  return letter.repeat(32)
}

async function age(dir: string, hours: number): Promise<void> {
  const when = new Date(NOW - hours * HOUR)
  await utimes(dir, when, when)
}

/** A spool the worker created itself, holding one staged file, last touched ageHours ago. */
async function ownedTask(spool: Spool, root: string, name: string, bytes: number, ageHours: number): Promise<string> {
  await spool.prepare(name)
  const dir = path.join(root, name)
  await writeFile(path.join(dir, 'i0001-f001'), Buffer.alloc(bytes))
  await writeFile(path.join(dir, 'scratch', 'partial.bin'), Buffer.alloc(1))
  await age(dir, ageHours)
  return dir
}

/** A directory that only looks like a task: right name, no manifest. */
async function lookalike(root: string, name: string, ageHours: number): Promise<string> {
  const dir = path.join(root, name)
  await mkdir(dir, { recursive: true })
  await writeFile(path.join(dir, 'i0001-f001'), Buffer.alloc(10))
  await age(dir, ageHours)
  return dir
}

async function withRoot(run: (root: string, spool: Spool) => Promise<void>): Promise<void> {
  const root = await mkdtemp(path.join(tmpdir(), 'fb3-spool-test-'))
  try {
    await run(root, new Spool(root))
  } finally {
    await rm(root, { recursive: true, force: true })
  }
}

test('prepare writes a manifest naming its own task and refuses to reuse an id', async () => {
  await withRoot(async (root, spool) => {
    await spool.prepare(id('a'))
    const manifest = JSON.parse(await readFile(path.join(root, id('a'), MANIFEST), 'utf8')) as Record<string, unknown>
    assert.equal(manifest.format, 1)
    assert.equal(manifest.kind, 'filebridge-worker-task')
    assert.equal(manifest.taskId, id('a'))
    await assert.rejects(spool.prepare(id('a')))
    // The failed second attempt did not disturb the first.
    assert.equal(existsSync(path.join(root, id('a'), MANIFEST)), true)
  })
})

test('sweep removes only expired spools that carry a valid manifest', async () => {
  await withRoot(async (root, spool) => {
    await ownedTask(spool, root, id('a'), 10, 100)
    await ownedTask(spool, root, id('b'), 10, 1)
    await ownedTask(spool, root, id('c'), 10, 100)
    await lookalike(root, id('d'), 100)
    await lookalike(root, 'not-a-task', 100)
    // A manifest copied from another task does not confer ownership.
    const borrowed = await lookalike(root, id('e'), 100)
    await writeFile(path.join(borrowed, MANIFEST), await readFile(path.join(root, id('b'), MANIFEST)))
    await age(borrowed, 100)
    // Nor does a manifest that is not valid JSON.
    const broken = await lookalike(root, id('f'), 100)
    await writeFile(path.join(broken, MANIFEST), '{')
    await age(broken, 100)

    const result = await spool.sweep({ ttlMs: 72 * HOUR, maxBytes: 0, graceMs: HOUR, live: new Set([id('c')]), now: NOW })
    assert.deepEqual(result.removed, [id('a')])
    assert.equal(existsSync(path.join(root, id('a'))), false)
    for (const kept of [id('b'), id('c'), id('d'), id('e'), id('f'), 'not-a-task']) {
      assert.equal(existsSync(path.join(root, kept, 'i0001-f001')), true, kept)
    }
    // Only the two owned spools that remain are counted.
    assert.ok(result.bytes >= 20 && result.bytes < 1000, String(result.bytes))
  })
})

test('quota removes the oldest finished spools first and spares live and recent ones', async () => {
  await withRoot(async (root, spool) => {
    await ownedTask(spool, root, id('a'), 4000, 30)
    await ownedTask(spool, root, id('b'), 4000, 20)
    await ownedTask(spool, root, id('c'), 4000, 10)
    await ownedTask(spool, root, id('d'), 4000, 40)
    await ownedTask(spool, root, id('e'), 4000, 0.1)
    await lookalike(root, id('f'), 50)

    const result = await spool.sweep({ ttlMs: 0, maxBytes: 10_000, graceMs: HOUR, live: new Set([id('d')]), now: NOW })
    assert.deepEqual(result.removed, [id('a'), id('b'), id('c')])
    assert.ok(result.bytes >= 8000 && result.bytes < 10_000, String(result.bytes))
    for (const kept of [id('d'), id('e'), id('f')]) assert.equal(existsSync(path.join(root, kept)), true, kept)

    const again = await spool.sweep({ ttlMs: 0, maxBytes: 10_000, graceMs: HOUR, live: new Set(), now: NOW })
    assert.deepEqual(again.removed, [])
  })
})

test('entries the worker did not create are preserved, and so is their directory', async (t) => {
  await withRoot(async (root, spool) => {
    const dir = await ownedTask(spool, root, id('a'), 10, 100)
    await writeFile(path.join(dir, 'notes.txt'), 'someone else put this here')
    const outside = await mkdtemp(path.join(tmpdir(), 'fb3-spool-outside-'))
    try {
      await writeFile(path.join(outside, 'keep.txt'), 'keep')
      let linked = true
      try {
        await symlink(outside, path.join(dir, 'link'), 'dir')
      } catch {
        linked = false
        t.diagnostic('symbolic links are not permitted here; link case not exercised')
      }
      await age(dir, 100)

      const result = await spool.sweep({ ttlMs: HOUR, maxBytes: 1, graceMs: 0, live: new Set(), now: NOW })
      assert.deepEqual(result.removed, [])
      // The worker's own files are gone; the foreign ones and the manifest remain.
      assert.equal(existsSync(path.join(dir, 'i0001-f001')), false)
      assert.equal(existsSync(path.join(dir, 'scratch')), false)
      assert.equal(existsSync(path.join(dir, 'notes.txt')), true)
      assert.equal(existsSync(path.join(dir, MANIFEST)), true)
      assert.equal(existsSync(path.join(outside, 'keep.txt')), true)
      if (linked) assert.equal(existsSync(path.join(dir, 'link')), true)

      await assert.rejects(spool.removeTask(id('a')))
      assert.equal(existsSync(path.join(dir, 'notes.txt')), true)
    } finally {
      await rm(outside, { recursive: true, force: true })
    }
  })
})

test('removeTask needs the manifest, and a missing directory is not an error', async () => {
  await withRoot(async (root, spool) => {
    await spool.removeTask(id('0'))
    const fake = await lookalike(root, id('a'), 1)
    await assert.rejects(spool.removeTask(id('a')))
    assert.equal(existsSync(path.join(fake, 'i0001-f001')), true)

    await ownedTask(spool, root, id('b'), 10, 1)
    await spool.removeTask(id('b'))
    assert.equal(existsSync(path.join(root, id('b'))), false)
  })
})

test('a symbolic link named like a task is never followed', async (t) => {
  await withRoot(async (root, spool) => {
    const outside = await mkdtemp(path.join(tmpdir(), 'fb3-spool-outside-'))
    try {
      await writeFile(path.join(outside, 'keep.txt'), 'keep')
      await writeFile(path.join(outside, MANIFEST), JSON.stringify({ format: 1, kind: 'filebridge-worker-task', taskId: id('f') }))
      try {
        await symlink(outside, path.join(root, id('f')), 'dir')
      } catch {
        t.skip('symbolic links are not permitted here')
        return
      }
      await age(outside, 100)
      const result = await spool.sweep({ ttlMs: HOUR, maxBytes: 1, graceMs: 0, live: new Set(), now: NOW })
      assert.deepEqual(result, { removed: [], bytes: 0 })
      assert.equal(existsSync(path.join(outside, 'keep.txt')), true)
      await assert.rejects(spool.removeTask(id('f')))
    } finally {
      await rm(outside, { recursive: true, force: true })
    }
  })
})

test('a missing spool directory sweeps to nothing', async () => {
  const result = await new Spool(path.join(tmpdir(), 'fb3-spool-missing', id('0'))).sweep({ ttlMs: HOUR, maxBytes: 1, graceMs: 0, live: new Set() })
  assert.deepEqual(result, { removed: [], bytes: 0 })
})
