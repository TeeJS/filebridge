// The download spool. Every path is derived from a validated task id; callers never
// supply a path. The engine mounts this directory read-only and re-checks each file.
import { createHash } from 'node:crypto'
import { createReadStream } from 'node:fs'
import { lstat, mkdir, open, readFile, readdir, rm, rmdir, writeFile } from 'node:fs/promises'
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

/** Bytes of regular files under a directory. Symbolic links are neither followed nor counted. */
async function treeBytes(dir: string): Promise<number> {
  let total = 0
  let names: string[]
  try {
    names = await readdir(dir)
  } catch {
    return 0
  }
  for (const name of names) {
    const entry = path.join(dir, name)
    const info = await lstat(entry).catch(() => null)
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
    const dir = this.taskDir(taskId)
    const info = await lstat(dir).catch(() => null)
    if (!info || !info.isDirectory() || info.isSymbolicLink()) return false
    const file = path.join(dir, MANIFEST_NAME)
    const entry = await lstat(file).catch(() => null)
    if (!entry || !entry.isFile() || entry.size > 1024) return false
    try {
      const manifest = JSON.parse(await readFile(file, 'utf8')) as Partial<Manifest>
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

  /** Where the browser writes in-progress downloads. */
  downloadsDir(taskId: string): string {
    return path.join(this.scratchDir(taskId), 'downloads')
  }

  /** Largest in-progress download, for the size guard. */
  async largestDownload(taskId: string): Promise<number> {
    let largest = 0
    let names: string[]
    const dir = this.downloadsDir(taskId)
    try {
      names = await readdir(dir)
    } catch {
      return 0
    }
    for (const name of names) {
      try {
        const info = await lstat(path.join(dir, name))
        if (info.isFile() && info.size > largest) largest = info.size
      } catch {
        // The browser may remove a file between the listing and the stat.
      }
    }
    return largest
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
