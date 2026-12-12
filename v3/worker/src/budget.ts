// How much the download spool may still take. One budget is shared by every task that
// uses the same spool directory.
//
// This is a measured guard, not a file-system quota. The worker never knows a file's
// size in advance, so a download is watched while it grows and cancelled once the
// budget is spent. Between two looks the browser keeps writing, so usage can pass the
// limit by what arrives in one polling interval (250 ms) before the download stops.
// The free-space reserve exists to absorb that. Operators who need a hard ceiling must
// put the spool on its own volume.
import type { Config } from './config.js'
import type { Spool } from './spool.js'

/** The most the browser's HTTP cache may take. Counted in full for every live task. */
export const CACHE_BYTES = 256 * 1024 ** 2

/**
 * The browser cache cap for this configuration, also the allowance the budget counts
 * per live task: 256 MiB, or an eighth of the spool limit when that is smaller, so a
 * small spool is not used up by the allowance alone.
 */
export function cacheBytes(config: Config): number {
  if (config.spoolMaxBytes <= 0) return CACHE_BYTES
  return Math.min(CACHE_BYTES, Math.floor(config.spoolMaxBytes / 8))
}
const DEFAULT_FLOOR_BYTES = 64 * 1024 ** 2
/** How often a waiting task or a download guard looks again. */
export const POLL_MS = 250
/** Finished spools are re-measured at most this often while something is waiting. */
const REMEASURE_MS = 5_000

export interface BudgetOptions {
  /** Logical size limit for the whole spool; 0 means only free space limits it. */
  limitBytes: number
  /** Free space on the spool's file system that is never used. */
  reserveBytes: number
  /** A file is not started with less than this much room. */
  floorBytes: number
  /** Allowance counted for each live task's browser cache. */
  cacheBytes: number
  /** Bytes held by owned task directories that are not in `live`. */
  measure(live: ReadonlySet<string>): Promise<number>
  /** Free bytes on the spool's file system. */
  freeBytes(): Promise<number>
  now?(): number
  sleep?(ms: number): Promise<void>
}

/** The spool has no room and none was released in time. */
export class SpoolFull extends Error {
  constructor() {
    super('The download spool is full.')
  }
}

export interface Lease {
  /**
   * Resolves once there is room to start a file. Calls onWait once if it has to wait.
   * Throws SpoolFull when the deadline passes first. Returns at once when aborted; the
   * caller checks the signal.
   */
  waitForSpace(deadline: number, signal: AbortSignal, onWait: () => void): Promise<void>
  /** Size of the download in progress, as last seen on disk. */
  inflight(bytes: number): void
  /** True when the spool is over its budget, counting the download in progress. */
  over(): Promise<boolean>
  /** The download in progress became a staged file of this size. */
  commit(bytes: number): void
  /** A staged file of this size was removed again. */
  drop(bytes: number): void
  /**
   * The task ended. Everything it held, including its cache allowance and any download
   * still in progress, stays counted until the next successful refresh measures what
   * is left on disk. Call refresh after closing.
   */
  close(): void
}

interface LiveTask {
  staged: number
  inflight: number
}

export class SpoolBudget {
  private readonly options: BudgetOptions
  private readonly live = new Map<string, LiveTask>()
  /** Bytes in finished task spools, as last measured and adjusted since. */
  private finished = 0
  private measuredAt = Number.NEGATIVE_INFINITY
  private measuring: Promise<void> | null = null
  private free = Number.POSITIVE_INFINITY
  private freeAt = Number.NEGATIVE_INFINITY
  private freeReading: Promise<void> | null = null

  constructor(options: BudgetOptions) {
    this.options = options
  }

  private now(): number {
    return this.options.now ? this.options.now() : Date.now()
  }

  private sleep(ms: number): Promise<void> {
    if (this.options.sleep) return this.options.sleep(ms)
    return new Promise((resolve) => setTimeout(resolve, ms))
  }

  /** Staged bytes of tasks that closed while a measurement was running. */
  private readonly closedBytes = new Map<string, number>()
  /** Set when a task opened, closed or released bytes while a measurement was running. */
  private changed = false

  /**
   * Measures the finished spools again. Call after a sweep and after deleting a task.
   *
   * Only one measurement runs at a time, and a caller that arrives meanwhile waits for
   * the same one. A scan of the disk takes time, and tasks may open, close or release
   * bytes while it runs. The scan leaves out the tasks that were live when it began,
   * so: a task that closed meanwhile has everything it held added; a task that
   * opened meanwhile may also have been scanned, and bytes released from a finished
   * spool may still have been seen (both count too much, never too little). Whenever
   * anything changed, the scan is repeated so the figure becomes exact; after three
   * disturbed passes the last, cautious figure is kept until the next refresh.
   */
  refresh(): Promise<void> {
    this.measuring ??= (async () => {
      try {
        for (let pass = 0; pass < 3; pass += 1) {
          this.changed = false
          this.closedBytes.clear()
          const measured = await this.options.measure(new Set(this.live.keys()))
          let closedMeanwhile = 0
          for (const bytes of this.closedBytes.values()) closedMeanwhile += bytes
          this.finished = measured + closedMeanwhile
          this.measuredAt = this.now()
          if (!this.changed) break
        }
      } finally {
        this.closedBytes.clear()
        this.changed = false
        this.measuring = null
      }
    })()
    return this.measuring
  }

  private async readFree(): Promise<void> {
    if (this.now() - this.freeAt < POLL_MS) return
    this.freeReading ??= (async () => {
      try {
        this.free = await this.options.freeBytes()
        this.freeAt = this.now()
      } finally {
        this.freeReading = null
      }
    })()
    await this.freeReading
  }

  private used(): number {
    let total = this.finished
    for (const task of this.live.values()) total += task.staged + task.inflight + this.options.cacheBytes
    return total
  }

  /**
   * Bytes that may still be written: the smaller of what the logical limit leaves and
   * what the file system has free beyond the reserve. Negative when over budget.
   */
  async remaining(): Promise<number> {
    await this.readFree()
    const physical = this.free - this.options.reserveBytes
    if (this.options.limitBytes <= 0) return physical
    return Math.min(this.options.limitBytes - this.used(), physical)
  }

  /** True when a new file may be started. */
  async canStart(): Promise<boolean> {
    return (await this.remaining()) >= this.options.floorBytes
  }

  /**
   * Credits bytes that were removed from a task's staged files, for example after the
   * engine has published an item.
   */
  released(taskId: string, bytes: number): void {
    if (!Number.isFinite(bytes) || bytes <= 0) return
    if (this.measuring) this.changed = true
    const task = this.live.get(taskId)
    if (task) task.staged = Math.max(0, task.staged - bytes)
    else this.finished = Math.max(0, this.finished - bytes)
  }

  /** Registers a live task. A task id can hold only one lease at a time. */
  open(taskId: string): Lease {
    if (this.live.has(taskId)) throw new Error('this task already holds a spool lease')
    const task: LiveTask = { staged: 0, inflight: 0 }
    this.live.set(taskId, task)
    if (this.measuring) this.changed = true
    let closed = false
    return {
      waitForSpace: async (deadline, signal, onWait) => {
        let told = false
        for (;;) {
          if (signal.aborted) return
          // The deadline comes first: a file is never started after it, room or not.
          if (this.now() >= deadline) throw new SpoolFull()
          // A budget that cannot be measured is treated as full, not as free.
          const room = await this.canStart().catch(() => {
            throw new SpoolFull()
          })
          if (room) return
          if (!told) {
            told = true
            onWait()
          }
          // Something else may have deleted a finished spool; look again now and then.
          if (this.now() - this.measuredAt >= REMEASURE_MS) await this.refresh().catch(() => undefined)
          await this.sleep(POLL_MS)
        }
      },
      inflight: (bytes) => {
        if (!closed) task.inflight = Math.max(0, bytes)
      },
      // A budget that cannot be measured counts as over.
      over: async () => {
        try {
          return (await this.remaining()) < 0
        } catch {
          return true
        }
      },
      commit: (bytes) => {
        if (closed) return
        task.inflight = 0
        task.staged += Math.max(0, bytes)
      },
      drop: (bytes) => {
        if (!closed) task.staged = Math.max(0, task.staged - Math.max(0, bytes))
      },
      close: () => {
        if (closed) return
        closed = true
        this.live.delete(taskId)
        // The staged files are still on disk and now belong to the finished total. The
        // scratch space should be gone, but its removal may have failed, so the cache
        // allowance and anything still in progress stay counted as well until a
        // measurement shows what is really there.
        const held = task.staged + task.inflight + this.options.cacheBytes
        this.finished += held
        if (this.measuring) {
          this.closedBytes.set(taskId, held)
          this.changed = true
        }
      },
    }
  }
}

/** The start floor: the configured value, or the smaller of 64 MiB and an eighth of the limit. */
export function floorBytes(config: Config): number {
  if (config.spoolFloorBytes > 0) return config.spoolFloorBytes
  if (config.spoolMaxBytes <= 0) return DEFAULT_FLOOR_BYTES
  return Math.min(DEFAULT_FLOOR_BYTES, Math.floor(config.spoolMaxBytes / 8))
}

const shared = new WeakMap<Spool, SpoolBudget>()

/** The one budget for a spool. Every task that uses the same Spool object shares it. */
export function budgetFor(config: Config, spool: Spool): SpoolBudget {
  let budget = shared.get(spool)
  if (!budget) {
    budget = new SpoolBudget({
      limitBytes: config.spoolMaxBytes,
      reserveBytes: config.spoolReserveBytes,
      floorBytes: floorBytes(config),
      cacheBytes: cacheBytes(config),
      measure: (live) => spool.ownedBytes(live),
      freeBytes: () => spool.freeBytes(),
    })
    shared.set(spool, budget)
  }
  return budget
}
