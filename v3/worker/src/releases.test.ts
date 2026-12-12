import assert from 'node:assert/strict'
import { test } from 'node:test'
import { ItemReleases, ReleaseError } from './releases.js'

const id = 'a'.repeat(32)
function complete(releases: ItemReleases, itemId = '/item'): void {
  releases.observe({ type: 'item-start', taskId: id, itemId })
  releases.observe({ type: 'file-staged', taskId: id, itemId, relativeStagedPath: `${id}/i0007-f001` })
  releases.observe({ type: 'item-done', taskId: id, itemId, ok: true, files: ['model.stl'] })
}

test('release derives its index from complete events and credits exactly once under concurrent retries', async () => {
  const releases = new ItemReleases(); releases.start(id); complete(releases)
  let removed = 0; let credited = 0
  const remove = async (index: number): Promise<number> => { assert.equal(index, 7); removed += 1; await Promise.resolve(); return 123 }
  const credit = (bytes: number): void => { credited += bytes }
  await Promise.all([releases.release(id, '/item', remove, credit), releases.release(id, '/item', remove, credit)])
  await releases.release(id, '/item', remove, credit)
  assert.equal(removed, 1); assert.equal(credited, 123)
})

test('unknown, unfinished, failed and inconsistent item events never authorize removal', async () => {
  for (const mode of ['unknown', 'active', 'failed', 'foreign', 'mismatch']) {
    const releases = new ItemReleases(); releases.start(id)
    if (mode !== 'unknown') releases.observe({ type: 'item-start', taskId: id, itemId: '/item' })
    if (mode === 'foreign' || mode === 'mismatch') {
      releases.observe({ type: 'file-staged', taskId: id, itemId: '/item', relativeStagedPath: `${mode === 'foreign' ? 'b'.repeat(32) : id}/i0007-f001` })
    }
    if (mode !== 'active') releases.observe({ type: 'item-done', taskId: id, itemId: '/item', ok: mode !== 'failed', files: [] })
    await assert.rejects(releases.release(id, '/item', async () => { assert.fail('removed unfinished artifact') }, () => {}), ReleaseError)
  }
})

test('failed deletion can be retried without credit; forgetting never removes files', async () => {
  const releases = new ItemReleases(); releases.start(id); complete(releases)
  let credited = 0
  await assert.rejects(releases.release(id, '/item', async () => { throw new Error('refused') }, () => { credited += 1 }))
  assert.equal(credited, 0)
  await releases.release(id, '/item', async () => 1, () => { credited += 1 })
  assert.equal(credited, 1)
  releases.forget(id)
  await assert.rejects(releases.release(id, '/item', async () => { assert.fail('removed unknown artifact') }, () => {}), ReleaseError)
})

test('registry is bounded and expires only finished metadata after the reading grace', () => {
  let now = 0
  const releases = new ItemReleases(() => now)
  for (let i = 0; i < 64; i += 1) { const task = i.toString(16).padStart(32, '0'); releases.start(task); releases.observe({ type: 'end', taskId: task }) }
  assert.throws(() => releases.start(id), ReleaseError)
  now = 3_600_001
  releases.start(id)
})
