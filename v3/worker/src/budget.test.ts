// Spool budget tests. No browser and no disk: sizes, free space and time are supplied.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { POLL_MS, SpoolBudget, SpoolFull, cacheBytes, floorBytes } from './budget.js'
import type { Config } from './config.js'

const MB = 1024 ** 2

interface World {
  budget: SpoolBudget
  /** Bytes in finished spools, as the next measurement will report them. */
  finished: number
  free: number
  now: number
  measured: number
  /** Runs after every simulated sleep, to change the world while something waits. */
  tick: () => void
  /** Make reading free space, or measuring finished spools, fail. */
  failFree: boolean
  failMeasure: boolean
}

function world(overrides: { limit?: number; reserve?: number; floor?: number; cache?: number } = {}): World {
  const state: World = {
    budget: undefined as unknown as SpoolBudget,
    finished: 0,
    free: 1000 * MB,
    now: 0,
    measured: 0,
    tick: () => undefined,
    failFree: false,
    failMeasure: false,
  }
  state.budget = new SpoolBudget({
    limitBytes: overrides.limit ?? 100 * MB,
    reserveBytes: overrides.reserve ?? 0,
    floorBytes: overrides.floor ?? 10 * MB,
    cacheBytes: overrides.cache ?? 0,
    measure: () => {
      state.measured += 1
      return state.failMeasure ? Promise.reject(new Error('cannot read the spool')) : Promise.resolve(state.finished)
    },
    freeBytes: () => (state.failFree ? Promise.reject(new Error('cannot read free space')) : Promise.resolve(state.free)),
    now: () => state.now,
    sleep: (ms) => {
      state.now += ms
      state.tick()
      return Promise.resolve()
    },
  })
  return state
}

const never = new AbortController().signal

test('remaining is the limit less finished, staged, in-progress and cache bytes', async () => {
  const w = world({ cache: 5 * MB })
  w.finished = 20 * MB
  await w.budget.refresh()
  assert.equal(await w.budget.remaining(), 80 * MB)
  const lease = w.budget.open('a')
  assert.equal(await w.budget.remaining(), 75 * MB)
  lease.inflight(30 * MB)
  assert.equal(await w.budget.remaining(), 45 * MB)
  lease.commit(30 * MB)
  assert.equal(await w.budget.remaining(), 45 * MB, 'committing moves bytes, it does not add them')
  lease.inflight(50 * MB)
  assert.equal(await w.budget.remaining(), -5 * MB)
  assert.equal(await lease.over(), true)
})

test('free space beyond the reserve limits the budget even when the logical limit has room', async () => {
  const w = world({ reserve: 50 * MB })
  w.free = 60 * MB
  assert.equal(await w.budget.remaining(), 10 * MB)
  const lease = w.budget.open('a')
  w.now += POLL_MS
  w.free = 40 * MB
  assert.equal(await lease.over(), true)
})

test('free space is read at most once per polling interval', async () => {
  const w = world()
  assert.equal(await w.budget.remaining(), 100 * MB)
  w.free = MB
  assert.equal(await w.budget.remaining(), 100 * MB, 'the earlier reading is still used')
  w.now += POLL_MS
  assert.equal(await w.budget.remaining(), MB)
})

test('no logical limit leaves only the free-space rule', async () => {
  const w = world({ limit: 0, reserve: 100 * MB })
  w.free = 300 * MB
  const lease = w.budget.open('a')
  lease.inflight(10_000 * MB)
  assert.equal(await w.budget.remaining(), 200 * MB)
  assert.equal(await w.budget.canStart(), true)
})

test('two live tasks share one budget', async () => {
  const w = world()
  const a = w.budget.open('a')
  const b = w.budget.open('b')
  a.commit(60 * MB)
  b.inflight(35 * MB)
  assert.equal(await w.budget.remaining(), 5 * MB)
  assert.equal(await w.budget.canStart(), false, 'below the start floor')
  assert.equal(await a.over(), false)
  b.inflight(45 * MB)
  assert.equal(await a.over(), true, 'the other task sees the same shortage')
})

test('a task id holds one lease at a time and can open again after closing', () => {
  const w = world()
  const lease = w.budget.open('a')
  assert.throws(() => w.budget.open('a'))
  lease.close()
  w.budget.open('a').close()
})

test('closing keeps everything the task held counted until a measurement replaces it', async () => {
  const w = world({ cache: 5 * MB })
  const lease = w.budget.open('a')
  lease.commit(20 * MB)
  lease.inflight(30 * MB)
  lease.close()
  assert.equal(await w.budget.remaining(), 45 * MB, 'staged, in-progress and cache bytes all stay counted')
  // A closed lease no longer changes anything.
  lease.commit(50 * MB)
  lease.inflight(50 * MB)
  lease.drop(20 * MB)
  lease.close()
  assert.equal(await w.budget.remaining(), 45 * MB)
  // The scan finds only the staged file: the scratch space really was removed.
  w.finished = 20 * MB
  await w.budget.refresh()
  assert.equal(await w.budget.remaining(), 80 * MB)
})

test('a failed measurement after closing leaves the cautious figure in place', async () => {
  const w = world({ cache: 5 * MB })
  const lease = w.budget.open('a')
  lease.commit(20 * MB)
  lease.inflight(30 * MB)
  lease.close()
  w.failMeasure = true
  await assert.rejects(w.budget.refresh())
  assert.equal(await w.budget.remaining(), 45 * MB)
  // A later measurement that works settles it, and may find the scratch space still there.
  w.failMeasure = false
  w.finished = 50 * MB
  await w.budget.refresh()
  assert.equal(await w.budget.remaining(), 50 * MB)
})

test('a budget that cannot be measured counts as over and refuses to start a file', async () => {
  const w = world()
  const lease = w.budget.open('a')
  assert.equal(await lease.over(), false)
  w.now += POLL_MS
  w.failFree = true
  assert.equal(await lease.over(), true)
  await assert.rejects(w.budget.remaining())
  let told = 0
  await assert.rejects(lease.waitForSpace(60_000, never, () => (told += 1)), SpoolFull)
  assert.equal(told, 0, 'it does not wait for something it cannot see')
})

test('the deadline is enforced before room is looked at', async () => {
  const w = world()
  const lease = w.budget.open('a')
  assert.equal(await w.budget.canStart(), true)
  w.now = 5000
  await assert.rejects(lease.waitForSpace(5000, never, () => undefined), SpoolFull)
  await assert.rejects(lease.waitForSpace(4000, never, () => undefined), SpoolFull)
  await lease.waitForSpace(5001, never, () => undefined)
})

test('a failed item gives its staged bytes back', async () => {
  const w = world()
  const lease = w.budget.open('a')
  lease.commit(20 * MB)
  lease.commit(20 * MB)
  lease.drop(20 * MB)
  lease.drop(20 * MB)
  lease.drop(20 * MB)
  lease.inflight(0)
  assert.equal(await w.budget.remaining(), 100 * MB, 'never below zero held, never drifting')
})

test('released bytes are credited to a live task or to the finished total', async () => {
  const w = world()
  const lease = w.budget.open('a')
  lease.commit(40 * MB)
  w.budget.released('a', 30 * MB)
  assert.equal(await w.budget.remaining(), 90 * MB)
  lease.close()
  w.budget.released('a', 10 * MB)
  assert.equal(await w.budget.remaining(), 100 * MB)
  w.budget.released('a', 10 * MB)
  w.budget.released('a', -5)
  w.budget.released('a', Number.NaN)
  assert.equal(await w.budget.remaining(), 100 * MB, 'credit never exceeds what was held')
})

test('refresh replaces the finished total with a new measurement', async () => {
  const w = world()
  w.finished = 70 * MB
  await w.budget.refresh()
  assert.equal(await w.budget.remaining(), 30 * MB)
  w.finished = 0
  await w.budget.refresh()
  assert.equal(await w.budget.remaining(), 100 * MB)
})

test('waiting returns at once when there is room', async () => {
  const w = world()
  const lease = w.budget.open('a')
  let told = 0
  await lease.waitForSpace(1000, never, () => (told += 1))
  assert.equal(told, 0)
  assert.equal(w.now, 0)
})

test('waiting resumes when another task releases space', async () => {
  const w = world()
  const holder = w.budget.open('holder')
  holder.commit(95 * MB)
  const lease = w.budget.open('a')
  let told = 0
  let sleeps = 0
  w.tick = () => {
    sleeps += 1
    if (sleeps === 3) w.budget.released('holder', 95 * MB)
  }
  await lease.waitForSpace(60_000, never, () => (told += 1))
  assert.equal(told, 1, 'the wait is announced once')
  assert.equal(sleeps, 3)
  assert.equal(await w.budget.canStart(), true)
})

test('waiting notices a finished spool that was deleted by re-measuring', async () => {
  const w = world()
  w.finished = 95 * MB
  await w.budget.refresh()
  const lease = w.budget.open('a')
  w.tick = () => {
    if (w.now >= 2000) w.finished = 0
  }
  await lease.waitForSpace(60_000, never, () => undefined)
  assert.ok(w.now >= 5000 && w.now < 6000, 'found at the next re-measurement, not later')
  assert.ok(w.measured >= 2)
})

test('waiting gives up with SpoolFull at the deadline and leaves the budget as it was', async () => {
  const w = world()
  const holder = w.budget.open('holder')
  holder.commit(95 * MB)
  const lease = w.budget.open('a')
  await assert.rejects(lease.waitForSpace(2000, never, () => undefined), SpoolFull)
  assert.ok(w.now >= 2000 && w.now <= 2000 + POLL_MS)
  lease.close()
  assert.equal(await w.budget.remaining(), 5 * MB)
})

test('waiting stops promptly when the task is cancelled', async () => {
  const w = world()
  const holder = w.budget.open('holder')
  holder.commit(95 * MB)
  const lease = w.budget.open('a')
  const controller = new AbortController()
  let sleeps = 0
  w.tick = () => {
    sleeps += 1
    if (sleeps === 2) controller.abort()
  }
  await lease.waitForSpace(60_000, controller.signal, () => undefined)
  assert.equal(sleeps, 2)
  lease.close()
  assert.equal(await w.budget.remaining(), 5 * MB, 'nothing leaked')
})

/** A budget whose measurements finish only when the test says so. */
function slowBudget(): { budget: SpoolBudget; scans: { live: string[]; finish: (bytes: number) => void }[]; settle: () => Promise<void> } {
  const scans: { live: string[]; finish: (bytes: number) => void }[] = []
  const budget = new SpoolBudget({
    limitBytes: 100 * MB,
    reserveBytes: 0,
    floorBytes: MB,
    cacheBytes: 0,
    measure: (live) => new Promise<number>((finish) => scans.push({ live: [...live].sort(), finish })),
    freeBytes: () => Promise.resolve(1000 * MB),
  })
  // Lets the budget react to a finished scan before the test goes on.
  const settle = (): Promise<void> => new Promise((resolve) => setImmediate(resolve))
  return { budget, scans, settle }
}

test('a task that ends during a measurement is counted once and the scan is repeated', async () => {
  const { budget, scans, settle } = slowBudget()
  const lease = budget.open('a')
  lease.commit(30 * MB)
  const measuring = budget.refresh()
  assert.deepEqual(scans[0]?.live, ['a'], 'the scan leaves the live task out')
  lease.close()
  scans[0]?.finish(10 * MB)
  await settle()
  // Between the passes the closed task's bytes are held on top of what the scan saw.
  assert.equal(await budget.remaining(), 60 * MB)
  assert.equal(scans.length, 2, 'something changed, so the scan runs again')
  assert.deepEqual(scans[1]?.live, [])
  scans[1]?.finish(40 * MB)
  await measuring
  assert.equal(await budget.remaining(), 60 * MB)
})

test('a task that opens during a measurement is not left counted twice', async () => {
  const { budget, scans, settle } = slowBudget()
  const measuring = budget.refresh()
  const lease = budget.open('b')
  lease.commit(20 * MB)
  // The first scan did not know the task and counted its directory too.
  scans[0]?.finish(25 * MB)
  await settle()
  assert.equal(await budget.remaining(), 55 * MB, 'meanwhile the figure errs on the full side')
  assert.deepEqual(scans[1]?.live, ['b'])
  scans[1]?.finish(5 * MB)
  await measuring
  assert.equal(await budget.remaining(), 75 * MB)
})

test('bytes released during a measurement are settled by the repeated scan', async () => {
  const { budget, scans, settle } = slowBudget()
  const first = budget.refresh()
  scans[0]?.finish(50 * MB)
  await first
  const measuring = budget.refresh()
  budget.released('gone', 30 * MB)
  // This scan had already read the files that were then removed.
  scans[1]?.finish(50 * MB)
  await settle()
  assert.equal(await budget.remaining(), 50 * MB, 'the credit is not trusted until it is measured')
  scans[2]?.finish(20 * MB)
  await measuring
  assert.equal(await budget.remaining(), 80 * MB)
})

test('callers during a measurement share it, and a disturbed scan stops after three passes', async () => {
  const { budget, scans, settle } = slowBudget()
  const one = budget.refresh()
  const two = budget.refresh()
  assert.equal(one, two)
  for (let pass = 0; pass < 3; pass += 1) {
    budget.released('x', MB)
    scans[pass]?.finish(10 * MB)
    await settle()
  }
  await one
  assert.equal(scans.length, 3)
  assert.equal(await budget.remaining(), 90 * MB)
  // A later refresh starts a new measurement.
  const later = budget.refresh()
  scans[3]?.finish(0)
  await later
  assert.equal(await budget.remaining(), 100 * MB)
})

test('the cache allowance shrinks with a small spool limit', () => {
  const config = (max: number): Config => ({ spoolMaxBytes: max, spoolFloorBytes: 0 }) as Config
  assert.equal(cacheBytes(config(50 * 1024 ** 3)), 256 * MB)
  assert.equal(cacheBytes(config(0)), 256 * MB)
  assert.equal(cacheBytes(config(160_000)), 20_000)
})

test('the default start floor is the smaller of 64 MiB and an eighth of the limit', () => {
  const config = (max: number, floor: number): Config => ({ spoolMaxBytes: max, spoolFloorBytes: floor }) as Config
  assert.equal(floorBytes(config(50 * 1024 ** 3, 0)), 64 * MB)
  assert.equal(floorBytes(config(80 * MB, 0)), 10 * MB)
  assert.equal(floorBytes(config(0, 0)), 64 * MB)
  assert.equal(floorBytes(config(80 * MB, 3)), 3, 'an explicit value wins')
})
