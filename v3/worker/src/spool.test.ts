// Spool ownership and cleanup tests. They use a temporary directory and no browser.
import assert from 'node:assert/strict'
import { existsSync } from 'node:fs'
import { link, lstat, mkdir, mkdtemp, readFile, rm, symlink, utimes, writeFile } from 'node:fs/promises'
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

/** A finished browser download in a prepared task's downloads directory. */
async function download(spool: Spool, taskId: string, name: string, body: string): Promise<string> {
  await mkdir(spool.downloadsDir(taskId), { recursive: true })
  const file = path.join(spool.downloadsDir(taskId), name)
  await writeFile(file, body)
  return file
}

test('adopt gives a download its staged name without a second copy', async () => {
  await withRoot(async (_root, spool) => {
    await spool.prepare(id('a'))
    const source = await download(spool, id('a'), 'guid-1', 'PAYLOAD')
    assert.equal(await spool.adopt(id('a'), source, 'i0001-f001'), 7, 'the verified size is returned')
    const target = spool.filePath(id('a'), 'i0001-f001')
    const [from, to] = await Promise.all([lstat(source, { bigint: true }), lstat(target, { bigint: true })])
    assert.equal(to.ino, from.ino, 'one file, two names')
    assert.equal(to.nlink, 2n)
    assert.equal(await spool.soleName(id('a'), 'i0001-f001'), false, 'the scratch name is still an alias')
    // The browser then deletes its own name; the staged file stays, alone.
    await rm(source)
    assert.equal(await spool.soleName(id('a'), 'i0001-f001'), true)
    assert.equal(await spool.soleName(id('a'), 'i0009-f001'), false, 'a missing file has no name')
    assert.equal(await readFile(target, 'utf8'), 'PAYLOAD')
    assert.equal((await lstat(target)).nlink, 1)
    assert.equal(await spool.fileBytes(id('a'), 'i0001-f001'), 7)
  })
})

test('adopt never replaces an existing staged file', async () => {
  await withRoot(async (_root, spool) => {
    await spool.prepare(id('a'))
    const target = spool.filePath(id('a'), 'i0001-f001')
    await writeFile(target, 'EARLIER')
    const source = await download(spool, id('a'), 'guid-1', 'NEW')
    await assert.rejects(spool.adopt(id('a'), source, 'i0001-f001'))
    assert.equal(await readFile(target, 'utf8'), 'EARLIER')
    assert.equal(await readFile(source, 'utf8'), 'NEW')
  })
})

test('adopt refuses a file outside the task downloads directory', async () => {
  await withRoot(async (root, spool) => {
    await spool.prepare(id('a'))
    await spool.prepare(id('b'))
    const other = await download(spool, id('b'), 'guid-1', 'OTHER TASK')
    const scratch = path.join(spool.scratchDir(id('a')), 'loose.bin')
    await writeFile(scratch, 'SCRATCH')
    await mkdir(path.join(spool.downloadsDir(id('a')), 'deeper'), { recursive: true })
    const nested = await download(spool, id('a'), path.join('deeper', 'guid-2'), 'NESTED')
    const outside = path.join(root, 'outside.bin')
    await writeFile(outside, 'OUTSIDE')
    const climbing = path.join(spool.downloadsDir(id('a')), '..', 'loose.bin')
    for (const source of [other, scratch, nested, outside, climbing]) {
      await assert.rejects(spool.adopt(id('a'), source, 'i0001-f001'), source)
    }
    assert.equal(existsSync(spool.filePath(id('a'), 'i0001-f001')), false)
  })
})

test('adopt refuses a file with another name, a directory, a missing file and a link', async (t) => {
  await withRoot(async (root, spool) => {
    await spool.prepare(id('a'))
    const downloads = spool.downloadsDir(id('a'))
    const twice = await download(spool, id('a'), 'guid-1', 'TWICE')
    await link(twice, path.join(root, 'other-name'))
    await assert.rejects(spool.adopt(id('a'), twice, 'i0001-f001'))
    await mkdir(path.join(downloads, 'guid-dir'))
    await assert.rejects(spool.adopt(id('a'), path.join(downloads, 'guid-dir'), 'i0001-f001'))
    await assert.rejects(spool.adopt(id('a'), path.join(downloads, 'missing'), 'i0001-f001'))
    await assert.rejects(spool.adopt(id('a'), await download(spool, id('a'), 'guid-3', 'X'), 'not-a-file-id'))
    const outside = path.join(root, 'outside.bin')
    await writeFile(outside, 'OUTSIDE')
    try {
      await symlink(outside, path.join(downloads, 'guid-link'), 'file')
    } catch {
      t.skip('symbolic links are not permitted here')
      return
    }
    await assert.rejects(spool.adopt(id('a'), path.join(downloads, 'guid-link'), 'i0001-f001'))
    assert.equal(existsSync(spool.filePath(id('a'), 'i0001-f001')), false)
    assert.equal(await readFile(outside, 'utf8'), 'OUTSIDE')
  })
})

test('removeItem removes only the regular staged files of that item and reports the bytes', async (t) => {
  await withRoot(async (root, spool) => {
    await spool.prepare(id('a'))
    const dir = path.join(root, id('a'))
    await writeFile(path.join(dir, 'i0001-f001'), Buffer.alloc(100))
    await writeFile(path.join(dir, 'i0001-f002'), Buffer.alloc(50))
    await writeFile(path.join(dir, 'i0002-f001'), Buffer.alloc(30))
    await writeFile(path.join(dir, 'i0001-f001.note'), 'not a staged file')
    await mkdir(path.join(dir, 'i0001-f003'))
    assert.equal(await spool.removeItem(id('a'), 1), 150)
    assert.equal(existsSync(path.join(dir, 'i0001-f001')), false)
    assert.equal(existsSync(path.join(dir, 'i0001-f002')), false)
    assert.equal(existsSync(path.join(dir, 'i0002-f001')), true)
    assert.equal(existsSync(path.join(dir, 'i0001-f001.note')), true)
    assert.equal(existsSync(path.join(dir, 'i0001-f003')), true)
    assert.equal(existsSync(path.join(dir, MANIFEST)), true)
    assert.equal(await spool.removeItem(id('a'), 1), 0, 'a second call frees nothing')
    assert.equal(await spool.removeItem(id('a'), 7), 0)
    assert.equal(await spool.removeItem(id('b'), 1), 0, 'an unknown task frees nothing')
    for (const bad of [0, -1, 1.5, 10_000, Number.NaN]) await assert.rejects(spool.removeItem(id('a'), bad))
    await assert.rejects(spool.removeItem(`../${id('a')}`, 1))

    const outside = path.join(root, 'outside.bin')
    await writeFile(outside, 'OUTSIDE')
    try {
      await symlink(outside, path.join(dir, 'i0002-f002'), 'file')
    } catch {
      t.skip('symbolic links are not permitted here')
      return
    }
    assert.equal(await spool.removeItem(id('a'), 2), 30, 'a link is not counted')
    assert.equal(await readFile(outside, 'utf8'), 'OUTSIDE', 'a link is not followed')
  })
})

test('removeItem leaves a directory without the worker manifest alone', async () => {
  await withRoot(async (root, spool) => {
    const dir = await lookalike(root, id('c'), 1)
    assert.equal(await spool.removeItem(id('c'), 1), 0)
    assert.equal(existsSync(path.join(dir, 'i0001-f001')), true)
  })
})

test('ownedBytes counts owned spools that are not live', async () => {
  await withRoot(async (root, spool) => {
    await ownedTask(spool, root, id('a'), 1000, 1)
    await ownedTask(spool, root, id('b'), 2000, 1)
    await lookalike(root, id('c'), 1)
    await writeFile(path.join(root, 'stray.bin'), Buffer.alloc(500))
    // Each owned task holds its staged file, a one-byte scratch file and its manifest.
    const manifest = async (name: string): Promise<number> => (await lstat(path.join(root, name, MANIFEST))).size
    assert.equal(await spool.ownedBytes(new Set()), 3002 + (await manifest(id('a'))) + (await manifest(id('b'))))
    assert.equal(await spool.ownedBytes(new Set([id('b')])), 1001 + (await manifest(id('a'))))
    assert.equal(await new Spool(path.join(root, 'missing')).ownedBytes(new Set()), 0)
  })
})

test('a size that cannot be read is an error, never zero', async () => {
  await withRoot(async (root, spool) => {
    // Missing is the one case that counts as empty.
    await spool.prepare(id('a'))
    assert.equal(await spool.downloadBytes(id('a')), 0)
    assert.equal(await spool.largestDownload(id('a')), 0)
    await download(spool, id('a'), 'guid-1', 'ABC')
    await download(spool, id('a'), 'guid-2', 'DEFGH')
    assert.equal(await spool.downloadBytes(id('a')), 8)
    assert.equal(await spool.largestDownload(id('a')), 5)

    // A plain file where a directory is expected cannot be listed.
    await spool.prepare(id('b'))
    await writeFile(spool.downloadsDir(id('b')), 'not a directory')
    await assert.rejects(spool.downloadBytes(id('b')))
    await assert.rejects(spool.largestDownload(id('b')))
    const notADirectory = path.join(root, 'plain-file')
    await writeFile(notADirectory, 'x')
    await assert.rejects(new Spool(notADirectory).ownedBytes(new Set()))
  })
})

test('file ids stay inside their fixed format', () => {
  const spool = new Spool(path.join(tmpdir(), 'fb3-spool-ids'))
  assert.equal(spool.fileId(1, 1), 'i0001-f001')
  assert.equal(spool.fileId(9999, 999), 'i9999-f999')
  for (const [item, file] of [[0, 1], [1, 0], [10_000, 1], [1, 1000], [1.5, 1], [1, Number.NaN]] as const) {
    assert.throws(() => spool.fileId(item, file), `${item}/${file}`)
  }
})

test('ownedBytes does not count foreign or malformed manifests and does not touch them', async () => {
  await withRoot(async (root, spool) => {
    await ownedTask(spool, root, id('a'), 1000, 1)
    const foreign = await ownedTask(spool, root, id('b'), 2000, 1)
    await writeFile(path.join(foreign, MANIFEST), JSON.stringify({ format: 1, kind: 'filebridge-worker-task', taskId: id('z') }))
    const broken = await ownedTask(spool, root, id('c'), 4000, 1)
    await writeFile(path.join(broken, MANIFEST), '{ not json')
    const noManifest = await ownedTask(spool, root, id('d'), 8000, 1)
    await rm(path.join(noManifest, MANIFEST))
    const own = (await lstat(path.join(root, id('a'), MANIFEST))).size
    assert.equal(await spool.ownedBytes(new Set()), 1001 + own)
    for (const dir of [foreign, broken, noManifest]) assert.equal(existsSync(path.join(dir, 'i0001-f001')), true)
  })
})

test('freeBytes reports the space on the spool file system', async () => {
  await withRoot(async (_root, spool) => {
    const free = await spool.freeBytes()
    assert.ok(Number.isSafeInteger(free) && free > 0)
  })
})
