// Completed artifacts stay worker-owned until the engine explicitly releases an
// item. File indexes come only from emitted staging events, never HTTP input.
import type { WorkerEvent } from './protocol.js'

interface Item {
  index: number | null
  files: number
  complete: boolean
  released: boolean
  pending?: Promise<void>
}
interface TaskItems { ended: number | null; items: Map<string, Item> }

export class ReleaseError extends Error {
  constructor(readonly status: number) { super('This completed item is not available for release.') }
}

export class ItemReleases {
  private readonly tasks = new Map<string, TaskItems>()

  constructor(private readonly now: () => number = Date.now) {}

  start(taskId: string): void {
    // Metadata only: never evict any artifact here. Finished files retain the
    // independent spool ownership/retention rules even if this registry expires.
    for (const [id, task] of this.tasks) {
      if (task.ended !== null && this.now() - task.ended > 60 * 60_000) this.tasks.delete(id)
    }
    if (this.tasks.has(taskId)) throw new ReleaseError(409)
    if (this.tasks.size >= 64) throw new ReleaseError(503)
    this.tasks.set(taskId, { ended: null, items: new Map() })
  }

  observe(event: WorkerEvent): void {
    const task = this.tasks.get(event.taskId)
    if (!task) return
    if (event.type === 'end') { task.ended = this.now(); return }
    if (!event.itemId) return
    if (event.type === 'item-start') {
      if (!task.items.has(event.itemId) && task.items.size < 1000) {
        task.items.set(event.itemId, { index: null, files: 0, complete: false, released: false })
      }
      return
    }
    const item = task.items.get(event.itemId)
    if (!item) return
    if (event.type === 'file-staged' && !item.complete) {
      const prefix = `${event.taskId}/`
      const relative = event.relativeStagedPath ?? ''
      const match = relative.startsWith(prefix) ? /^i(\d{4})-f\d{3}$/.exec(relative.slice(prefix.length)) : null
      const index = match ? Number(match[1]) : null
      if (index !== null && (item.index === null || item.index === index)) {
        item.index = index; item.files += 1
      } else {
        // A bad internal event can never authorize a deletion.
        task.items.delete(event.itemId)
      }
    }
    if (event.type === 'item-done') item.complete = event.ok === true && item.index !== null && item.files > 0 && item.files === event.files?.length
  }

  async release(taskId: string, itemId: string, remove: (index: number) => Promise<number>, credit: (bytes: number) => void): Promise<void> {
    const item = this.tasks.get(taskId)?.items.get(itemId)
    if (!item) throw new ReleaseError(404)
    if (!item.complete || item.index === null) throw new ReleaseError(409)
    if (item.released) return
    if (!item.pending) {
      item.pending = (async () => {
        const bytes = await remove(item.index!)
        credit(bytes)
        item.released = true
      })()
    }
    const pending = item.pending
    try { await pending } finally { if (item.pending === pending) delete item.pending }
  }

  forget(taskId: string): void { this.tasks.delete(taskId) }
}
