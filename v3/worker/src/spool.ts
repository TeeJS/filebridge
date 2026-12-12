// The download spool. Every path is derived from a validated task id; callers never
// supply a path. The engine mounts this directory read-only and re-checks each file.
import { createHash } from 'node:crypto'
import { createReadStream } from 'node:fs'
import type { Stats } from 'node:fs'
import { chmod, link, lstat, mkdir, open, readFile, readdir, rm, rmdir, statfs, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { TASK_ID } from './validate.js'

const MANIFEST_NAME = '.filebridge-task.json'
const MANIFEST_KIND = 'filebridge-worker-task'
const MANIFEST_FORMAT = 1
const FILE_ID = /^i\d{4}-f\d{3}$/

interface Manifest {
  format: number
  kind: string
  taskId: string
  createdAt: string
}

export interface SweepOptions {
  ttlMs: number
  maxBytes: number
  graceMs: number
  live: ReadonlySet<string>
  now?: number
}

export interface SweepResult {
  removed: string[]
  bytes: number
}

/** True for "it is not there", the only failure a size measurement may treat as zero. */
function missing(err: unknown): boolean {
  return (err as NodeJS.ErrnoException | null)?.code === 'ENOENT'
}

/** Lists a directory; a missing one is empty. Any other failure is an error, never "nothing there". */
async function namesIn(dir: string): Promise<string[]> {
  try {
    return await readdir(dir)
  } catch (err) {
    if (missing(err)) return []
    throw err
  }
}

/** lstat, or null when the entry has gone. Any other failure is an error. */
async function statOrGone(entry: string): Promise<Stats | null> {
  try {
    return await lstat(entry)
  } catch (err) {
    if (missing(err)) return null
    throw err
  }
}

/**
 * Bytes of regular files under a directory. Symbolic links are neither followed nor
 * counted. Only a missing entry counts as zero; a directory or file that cannot be
 * read is an error, so that the caller never mistakes "unknown" for "empty".
 */
async function treeBytes(dir: string): Promise<number> {
  let total = 0
  for (const name of await namesIn(dir)) {
    const entry = path.join(dir, name)
    const info = await statOrGone(entry)
    if (!info) continue
    if (info.isFile()) total += info.size
    else if (info.isDirectory()) total += await treeBytes(entry)
  }
  return total
}

export class Spool {
  private readonly root: string

  constructor(root: string) {
    this.root = root
  }

  taskDir(taskId: string): string {
    if (!TASK_ID.test(taskId)) throw new Error('invalid task id')
    return path.join(this.root, taskId)
  }

  /** Browser-owned scratch space for in-progress downloads and the HTTP cache. */
  scratchDir(taskId: string): string {
    return path.join(this.taskDir(taskId), 'scratch')
  }

  fileId(itemIndex: number, fileIndex: number): string {
    const whole = (value: number, max: number): boolean => Number.isInteger(value) && value >= 1 && value <= max
    if (!whole(itemIndex, 9999) || !whole(fileIndex, 999)) throw new Error('item or file number is outside the staged file id format')
    return `i${String(itemIndex).padStart(4, '0')}-f${String(fileIndex).padStart(3, '0')}`
  }

  filePath(taskId: string, fileId: string): string {
    if (!/^i\d{4}-f\d{3}$/.test(fileId)) throw new Error('invalid file id')
    return path.join(this.taskDir(taskId), fileId)
  }

  relativePath(taskId: string, fileId: string): string {
    return `${taskId}/${fileId}`
  }

  async prepare(taskId: string): Promise<void> {
    await mkdir(this.root, { recursive: true, mode: 0o750 })
    // Fails if the task directory already exists: a task id is used once.
    const dir = this.taskDir(taskId)
    await mkdir(dir, { mode: 0o750 })
    try {
      // The manifest is the proof of ownership that cleanup requires.
      const manifest: Manifest = { format: MANIFEST_FORMAT, kind: MANIFEST_KIND, taskId, createdAt: new Date().toISOString() }
      await writeFile(path.join(dir, MANIFEST_NAME), JSON.stringify(manifest), { flag: 'wx', mode: 0o640 })
      await mkdir(this.scratchDir(taskId), { mode: 0o700 })
    } catch (err) {
      await rm(path.join(dir, MANIFEST_NAME), { force: true }).catch(() => undefined)
      await rmdir(dir).catch(() => undefined)
      throw err
    }
  }

  /** True when the directory is a plain directory holding a valid manifest for this id. */
  private async owned(taskId: string): Promise<boolean> {
    // Anything that cannot be read is simply not owned: this answer grants deletion.
    return this.ownedStrict(taskId).catch(() => false)
  }

  /**
   * The same check for measuring. A directory or manifest that is missing, foreign or
   * malformed is not owned. One that exists but cannot be read is an error, so the
   * budget never counts a spool it could not look at as empty.
   */
  private async ownedStrict(taskId: string): Promise<boolean> {
    const dir = this.taskDir(taskId)
    const info = await statOrGone(dir)
    if (!info || !info.isDirectory() || info.isSymbolicLink()) return false
    const file = path.join(dir, MANIFEST_NAME)
    const entry = await statOrGone(file)
    if (!entry || !entry.isFile() || entry.size > 1024) return false
    let text: string
    try {
      text = await readFile(file, 'utf8')
    } catch (err) {
      if (missing(err)) return false
      throw err
    }
    try {
      const manifest = JSON.parse(text) as Partial<Manifest>
      return manifest.format === MANIFEST_FORMAT && manifest.kind === MANIFEST_KIND && manifest.taskId === taskId
    } catch {
      return false
    }
  }

  /**
   * Removes what the worker itself puts in an owned task directory: staged files, the
   * scratch directory and the manifest. Anything else, including any symbolic link, is
   * left in place, and then the directory and its manifest stay too. Returns whether
   * the directory is gone.
   */
  private async removeOwned(taskId: string): Promise<boolean> {
    if (!(await this.owned(taskId))) return false
    const dir = this.taskDir(taskId)
    for (const name of await readdir(dir)) {
      const entry = path.join(dir, name)
      const info = await lstat(entry).catch(() => null)
      if (!info || info.isSymbolicLink()) continue
      if (FILE_ID.test(name) && info.isFile()) await rm(entry, { force: true })
      else if (name === 'scratch' && info.isDirectory()) await rm(entry, { recursive: true, force: true })
    }
    const left = await readdir(dir)
    if (left.length !== 1 || left[0] !== MANIFEST_NAME) return false
    await rm(path.join(dir, MANIFEST_NAME), { force: true })
    await rmdir(dir)
    return true
  }

  async removeFile(taskId: string, fileId: string): Promise<void> {
    await rm(this.filePath(taskId, fileId), { force: true })
  }

  async removeScratch(taskId: string): Promise<void> {
    await rm(this.scratchDir(taskId), { recursive: true, force: true })
  }

  /**
   * Removes one task's spool. Nothing is touched unless the directory carries this
   * worker's manifest for the same id. A missing directory is not an error.
   */
  async removeTask(taskId: string): Promise<void> {
    const dir = this.taskDir(taskId)
    try {
      await lstat(dir)
    } catch (err) {
      if ((err as NodeJS.ErrnoException).code === 'ENOENT') return
      throw err
    }
    if (!(await this.owned(taskId))) throw new Error('task spool has no valid ownership manifest; left untouched')
    if (!(await this.removeOwned(taskId))) throw new Error('task spool holds entries the worker did not create; those were left in place')
  }

  /**
   * Removes abandoned task spools. Only plain directories directly under the spool that
   * carry this worker's manifest for their own name are considered; a task-id-shaped name
   * alone proves nothing. Anything else is left alone and not counted.
   * A spool older than ttlMs goes first. If the rest still exceeds maxBytes, the oldest
   * go next, but never a live task and never one younger than graceMs, which the engine
   * may still be reading. Returns what was removed and the bytes that remain.
   */
  async sweep(options: SweepOptions): Promise<SweepResult> {
    const now = options.now ?? Date.now()
    const removed: string[] = []
    let names: string[]
    try {
      names = await readdir(this.root)
    } catch {
      return { removed, bytes: 0 }
    }
    const kept: { id: string; bytes: number; mtime: number; live: boolean }[] = []
    for (const name of names) {
      if (!TASK_ID.test(name)) continue
      const dir = path.join(this.root, name)
      if (!(await this.owned(name))) continue
      const info = await lstat(dir).catch(() => null)
      if (!info) continue
      const live = options.live.has(name)
      if (!live && options.ttlMs > 0 && now - info.mtimeMs > options.ttlMs) {
        if (await this.removeOwned(name).catch(() => false)) {
          removed.push(name)
          continue
        }
      }
      kept.push({ id: name, bytes: await treeBytes(dir), mtime: info.mtimeMs, live })
    }
    let bytes = kept.reduce((sum, entry) => sum + entry.bytes, 0)
    if (options.maxBytes > 0 && bytes > options.maxBytes) {
      const candidates = kept.filter((entry) => !entry.live && now - entry.mtime > options.graceMs).sort((a, b) => a.mtime - b.mtime)
      for (const entry of candidates) {
        if (bytes <= options.maxBytes) break
        if (!(await this.removeOwned(entry.id).catch(() => false))) continue
        removed.push(entry.id)
        bytes -= entry.bytes
      }
    }
    return { removed, bytes }
  }

  /** Bytes held by owned task directories other than the live ones. For the spool budget. */
  async ownedBytes(live: ReadonlySet<string>): Promise<number> {
    let total = 0
    for (const name of await namesIn(this.root)) {
      if (!TASK_ID.test(name) || live.has(name)) continue
      if (!(await this.ownedStrict(name))) continue
      total += await treeBytes(path.join(this.root, name))
    }
    return total
  }

  /** Free bytes on the spool's file system that an unprivileged process may use. */
  async freeBytes(): Promise<number> {
    const info = await statfs(this.root)
    return info.bavail * info.bsize
  }

  /**
   * Makes a finished browser download a staged file without copying it. The download
   * must be a regular file directly inside this task's downloads directory with no
   * other name. It gets a second name at the staged path through a hard link, which
   * fails rather than replace anything already there. The caller then deletes the
   * browser's own name. There is no fallback: where hard links are not available the
   * file is not staged.
   */
  async adopt(taskId: string, artifactPath: string, fileId: string): Promise<number> {
    const target = this.filePath(taskId, fileId)
    const source = path.resolve(artifactPath)
    if (path.dirname(source) !== path.resolve(this.downloadsDir(taskId))) {
      throw new Error('the download is not in this task\'s downloads directory')
    }
    const before = await lstat(source, { bigint: true })
    if (!before.isFile() || before.isSymbolicLink() || before.nlink !== 1n) {
      throw new Error('the download is not a plain file with a single name')
    }
    await link(source, target)
    try {
      const [from, to] = await Promise.all([lstat(source, { bigint: true }), lstat(target, { bigint: true })])
      // The source must still be the very file that was checked before the link, and
      // the target must be that same file: nothing was swapped in between.
      const plain = (info: typeof from): boolean => info.isFile() && !info.isSymbolicLink()
      const unchanged = plain(from) && from.dev === before.dev && from.ino === before.ino && from.size === before.size
      const same = plain(to) && to.dev === before.dev && to.ino === before.ino && to.size === before.size
      if (!unchanged || !same || from.nlink !== 2n || to.nlink !== 2n) {
        throw new Error('the staged file is not the download that was checked')
      }
      await chmod(target, 0o640)
    } catch (err) {
      await rm(target, { force: true }).catch(() => undefined)
      throw err
    }
    return Number(before.size)
  }

  /** True when a staged file is a regular file with exactly one name. */
  async soleName(taskId: string, fileId: string): Promise<boolean> {
    const info = await lstat(this.filePath(taskId, fileId), { bigint: true }).catch(() => null)
    return info !== null && info.isFile() && !info.isSymbolicLink() && info.nlink === 1n
  }

  /** Size of one staged file, or 0 when it is not there. */
  async fileBytes(taskId: string, fileId: string): Promise<number> {
    const info = await lstat(this.filePath(taskId, fileId)).catch(() => null)
    return info && info.isFile() ? info.size : 0
  }

  /**
   * Removes the staged files of one item and returns the bytes freed. Only regular
   * files named for that item, in a task directory this worker owns, are removed;
   * links and anything else are left. A missing task or item frees nothing.
   * This does not know whether the item is complete: call it only for an item whose
   * item-done event has been sent and whose files are no longer being read.
   */
  async removeItem(taskId: string, itemIndex: number): Promise<number> {
    if (!Number.isInteger(itemIndex) || itemIndex < 1 || itemIndex > 9999) throw new Error('invalid item index')
    if (!(await this.owned(taskId))) return 0
    const dir = this.taskDir(taskId)
    const prefix = `i${String(itemIndex).padStart(4, '0')}-f`
    let freed = 0
    for (const name of await readdir(dir)) {
      if (!name.startsWith(prefix) || !FILE_ID.test(name)) continue
      const entry = path.join(dir, name)
      const info = await lstat(entry).catch(() => null)
      if (!info || !info.isFile() || info.isSymbolicLink()) continue
      await rm(entry, { force: true })
      freed += info.size
    }
    return freed
  }

  /** Where the browser writes in-progress downloads. */
  downloadsDir(taskId: string): string {
    return path.join(this.scratchDir(taskId), 'downloads')
  }

  /** Bytes of all in-progress downloads of a task, for the budget guard. */
  async downloadBytes(taskId: string): Promise<number> {
    return (await this.downloadSizes(taskId)).reduce((sum, size) => sum + size, 0)
  }

  /** Largest in-progress download, for the size guard. */
  async largestDownload(taskId: string): Promise<number> {
    return (await this.downloadSizes(taskId)).reduce((largest, size) => Math.max(largest, size), 0)
  }

  /**
   * Sizes of the files in a task's downloads directory. A file the browser removed
   * between the listing and the look is skipped; any other failure is an error, so a
   * guard never reads "could not look" as "nothing there".
   */
  private async downloadSizes(taskId: string): Promise<number[]> {
    const dir = this.downloadsDir(taskId)
    const sizes: number[] = []
    for (const name of await namesIn(dir)) {
      const info = await statOrGone(path.join(dir, name))
      if (info?.isFile()) sizes.push(info.size)
    }
    return sizes
  }
}

export interface Inspected {
  bytes: number
  sha256: string
  looksLikeHtml: boolean
}

function sniffHtml(head: Buffer): boolean {
  const start = head.toString('latin1').replace(/^﻿|^\xEF\xBB\xBF/, '').trimStart().toLowerCase()
  return start.startsWith('<!doctype html') || start.startsWith('<html') || start.startsWith('<head') || start.startsWith('<body')
}

/** Size, SHA-256 and an HTML check for a staged file. Refuses anything that is not a regular file. */
export async function inspectFile(file: string): Promise<Inspected> {
  const info = await lstat(file)
  if (!info.isFile() || info.isSymbolicLink()) throw new Error('staged download is not a regular file')
  const handle = await open(file, 'r')
  let looksLikeHtml = false
  try {
    const head = Buffer.alloc(1024)
    const { bytesRead } = await handle.read(head, 0, head.length, 0)
    looksLikeHtml = sniffHtml(head.subarray(0, bytesRead))
  } finally {
    await handle.close()
  }
  const hash = createHash('sha256')
  let bytes = 0
  for await (const chunk of createReadStream(file)) {
    const buffer = chunk as Buffer
    bytes += buffer.length
    hash.update(buffer)
  }
  return { bytes, sha256: hash.digest('hex'), looksLikeHtml }
}

/** One task or sign-in per browser profile at a time. */
export class ProfileLocks {
  private readonly held = new Map<string, string>()

  acquire(profile: string, owner: string): boolean {
    if (this.held.has(profile)) return false
    this.held.set(profile, owner)
    return true
  }

  release(profile: string, owner: string): void {
    if (this.held.get(profile) === owner) this.held.delete(profile)
  }
}
