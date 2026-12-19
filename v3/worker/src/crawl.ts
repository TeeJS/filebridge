// Runs one preview or crawl task. The engine owns the ledger and the destination;
// this module only lists items, stages verified downloads and reports what happened.
import type { BrowserContext, Download, Locator as PwLocator, Page } from 'playwright'
import { DownloadHub, WorkerError, downloadFromLocalNetwork, downloadHost, installGuard, openContext, scrub, toWorkerError } from './browser.js'
import { POLL_MS, SpoolFull, budgetFor } from './budget.js'
import type { Lease, SpoolBudget } from './budget.js'
import type { Config } from './config.js'
import { collectionNumber, filenameKey, parseIssueDate, resolveFolder, sanitizeFilename } from './names.js'
import { localTarget, urlProblem } from './net.js'
import type { Locator, Rule, Task, WorkerEvent } from './protocol.js'
import { ProfileLocks, Spool, inspectFile } from './spool.js'

export interface TaskDeps {
  config: Config
  spool: Spool
  locks: ProfileLocks
  emit: (event: WorkerEvent) => void
  signal: AbortSignal
  /** The spool budget shared by all tasks. Left out, the one shared budget for `spool` is used. */
  budget?: SpoolBudget
}

interface Found {
  itemId: string
  url: string
  linkText: string
  collection: string
  /** Identity of the collection page the item was found on, if there is one. */
  collectionId?: string
}

interface Link {
  href: string
  text: string
}

const SIGNED_IN_WAIT_MS = 15_000
const NAVIGATION_MS = 60_000
const MAX_CONSECUTIVE_FAILURES = 3
const MAX_FILES_PER_ITEM = 999
/** How often a running download says how far it is. */
const PROGRESS_MS = 2000
/** Finished collections a limited task may still open, to find out that they are finished. */
const EXTRA_COLLECTIONS = 5

class Cancelled extends Error {}
class NeedsLogin extends Error {}

function check(signal: AbortSignal): void {
  if (signal.aborted) throw new Cancelled()
}

function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (ms <= 0 || signal.aborted) {
      resolve()
      return
    }
    const onAbort = (): void => {
      clearTimeout(timer)
      resolve()
    }
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    signal.addEventListener('abort', onAbort, { once: true })
  })
}

/** How long one pause takes: `max`, or a random time from one second up to it. */
export function pauseLength(max: number, random: boolean): number {
  const least = Math.min(1000, max)
  return random ? Math.round(least + Math.random() * (max - least)) : max
}

/** A pause that the site is given. One that a person would notice is announced. */
async function pause(max: number, task: Task, deps: Pick<TaskDeps, 'emit' | 'signal'>): Promise<void> {
  const ms = pauseLength(max, task.limits.randomDelay === true)
  if (ms >= 2000) deps.emit({ type: 'phase', taskId: task.taskId, phase: 'pausing', seconds: Math.round(ms / 1000) })
  await sleep(ms, deps.signal)
}

function locate(scope: Page | PwLocator, locator: Locator): PwLocator {
  if (locator.by === 'css') return scope.locator(locator.selector)
  return scope.getByRole(locator.role, locator.exact === undefined ? { name: locator.name } : { name: locator.name, exact: locator.exact })
}

function loggedOutByUrl(page: Page, rule: Rule): boolean {
  const current = page.url()
  return rule.auth.loggedOutUrlIncludes.some((fragment) => current.includes(fragment))
}

/** Throws NeedsLogin unless the page shows the signed-in marker. */
async function requireSignedIn(page: Page, rule: Rule): Promise<void> {
  if (loggedOutByUrl(page, rule)) throw new NeedsLogin()
  try {
    await page.locator(rule.auth.signedInSelector).first().waitFor({ state: 'attached', timeout: SIGNED_IN_WAIT_MS })
  } catch {
    throw new NeedsLogin()
  }
  if (loggedOutByUrl(page, rule)) throw new NeedsLogin()
}

async function goto(page: Page, url: string): Promise<void> {
  await page.goto(url, { waitUntil: 'domcontentloaded', timeout: NAVIGATION_MS })
}

/**
 * Collects links matching a selector while scrolling. Links are accumulated across
 * scrolls, so a virtual list that drops older nodes does not lose them. Scrolling
 * stops early once `enough` says so, which spares the site the rest of a long list.
 * After each scroll the list gets `patienceMs` to change; a site that is slow to add
 * the next part would otherwise look like one whose list has ended.
 */
async function collectLinks(
  page: Page,
  selector: string,
  maxScrolls: number,
  patienceMs: number,
  signal: AbortSignal,
  enough: (links: Link[]) => boolean = () => false,
): Promise<Link[]> {
  const listState = (): Promise<string> =>
    page.locator(selector).evaluateAll((nodes) => `${nodes.length} ${nodes[nodes.length - 1]?.getAttribute('href') ?? ''}`)
  const found = new Map<string, Link>()
  let quiet = 0
  try {
    await page.locator(selector).first().waitFor({ state: 'attached', timeout: SIGNED_IN_WAIT_MS })
  } catch {
    return []
  }
  for (let round = 0; round <= maxScrolls; round += 1) {
    check(signal)
    const batch = await page.locator(selector).evaluateAll((nodes) =>
      nodes.map((node) => ({
        href: node instanceof HTMLAnchorElement ? node.href : (node.getAttribute('href') ?? ''),
        text: (node.textContent ?? '').trim(),
      })),
    )
    let added = 0
    for (const link of batch) {
      if (link.href !== '' && !found.has(link.href)) {
        found.set(link.href, link)
        added += 1
      }
    }
    quiet = added === 0 ? quiet + 1 : 0
    if (quiet >= 2 || round === maxScrolls || enough([...found.values()])) break
    const before = await listState()
    await page.mouse.wheel(0, 2400)
    const until = Date.now() + patienceMs
    await page.waitForLoadState('networkidle', { timeout: 5000 }).catch(() => undefined)
    do {
      await sleep(400, signal)
      check(signal)
    } while (Date.now() < until && (await listState()) === before)
  }
  return [...found.values()]
}

/**
 * The identity of an item link. On the job's own site it is the path, as in 2.0.1's
 * ledger; an item on another site (a model by someone else, for example) is
 * "//host/path", so it can never collide with a path on the job's site.
 */
function identity(href: string, base: URL): { itemId: string; url: string } | null {
  let url: URL
  try {
    url = new URL(href, base)
  } catch {
    return null
  }
  if (url.protocol !== 'https:' && url.protocol !== 'http:') return null
  const path = url.pathname.length > 1 ? url.pathname.replace(/\/+$/, '') : url.pathname
  if (url.origin === base.origin) return { itemId: path, url: url.origin + url.pathname }
  return { itemId: `//${url.host}${path}`, url: url.origin + url.pathname }
}

async function collectionName(page: Page, rule: Rule, linkText: string): Promise<string> {
  if (rule.listing.collectionNameSelector) {
    const node = page.locator(rule.listing.collectionNameSelector).first()
    const text = (await node.count()) === 0 ? '' : ((await node.textContent()) ?? '').trim()
    if (text !== '') return text
  }
  return linkText
}

/**
 * Lists the items of the site. With `maxCollections`, only that many collections which
 * still hold something new are opened, in the order the site lists them, which is
 * newest first. Collections known to be finished are left alone, except the newest one:
 * the site may still be adding to it. A crawl names the collections its items are in and
 * opens no others, each at its own address: looking for them in the list again would mean
 * scrolling all the way to an old one. Only when a collection's name can be read nowhere
 * but in the list is that read again. Returns null when the owner already has every
 * collection listed.
 */
async function discover(page: Page, task: Task, config: Config, signal: AbortSignal, emit: TaskDeps['emit']): Promise<Found[] | null> {
  const fixture = config.fixtureOrigin
  const patience = config.listPatienceMs
  const base = new URL(task.startUrl)
  const listing = task.rule.listing
  const maxScrolls = listing.maxScrolls ?? 20
  const items = new Map<string, Found>()
  const answers = new Map<string, Promise<boolean>>()

  // Items may be on any public site; a link into the local network is never an item.
  const addItems = async (links: Link[], collection: string, collectionId?: string): Promise<Set<string>> => {
    const ids = new Set<string>()
    for (const link of links) {
      const id = identity(link.href, base)
      if (!id || id.itemId === base.pathname || ids.has(id.itemId)) continue
      if (!items.has(id.itemId)) {
        if (await localTarget(id.url, fixture, answers)) continue
        items.set(id.itemId, { itemId: id.itemId, url: id.url, linkText: link.text, collection, ...(collectionId ? { collectionId } : {}) })
      }
      ids.add(id.itemId)
    }
    return ids
  }

  if (listing.collectionSelector) {
    const wanted = task.collectionIds ? new Set(task.collectionIds) : null
    const finished = new Set(task.doneCollectionIds ?? [])
    const seen = new Set(task.seenItemIds)
    const cap = wanted ? undefined : task.maxCollections
    const idOf = (link: Link): string => identity(link.href, base)?.itemId ?? ''
    const owned = new Set(task.ownedCollections ?? [])
    const numbers = listing.collectionNumbers
    const ignored = (id: string): boolean => {
      if (!numbers) return false
      const number = collectionNumber(numbers, id)
      return number === '' || owned.has(number)
    }
    const direct = wanted !== null && listing.collectionNameSelector !== undefined
    const all = direct
      ? [...wanted].map((id) => ({ href: id, text: '' })) // an ID is an address on the site
      : await collectLinks(page, listing.collectionSelector, maxScrolls, patience, signal, (soFar) => {
          if (wanted) return [...wanted].every((id) => soFar.some((link) => idOf(link) === id))
          return cap !== undefined && soFar.filter((link) => !finished.has(idOf(link)) && !ignored(idOf(link))).length >= cap + EXTRA_COLLECTIONS
        })
    const links = direct ? all : all.filter((link) => !ignored(idOf(link)))
    // Every drop on the page is one the owner has: nothing to do, and no fault.
    if (all.length > 0 && links.length === 0 && owned.size > 0) return null
    let opened = 0
    let unfinished = 0
    for (const [position, collection] of links.entries()) {
      check(signal)
      const id = identity(collection.href, base)
      if (!id) continue
      if (wanted && !wanted.has(id.itemId)) continue
      if (cap !== undefined) {
        if (unfinished >= cap || opened >= cap + EXTRA_COLLECTIONS) break
        if (position > 0 && finished.has(id.itemId)) continue
      }
      await pause(task.limits.itemDelayMs, task, { emit, signal })
      check(signal)
      emit({ type: 'phase', taskId: task.taskId, phase: 'listing' })
      opened += 1
      await goto(page, id.url)
      await requireSignedIn(page, task.rule)
      const grid = await collectLinks(page, listing.collectionItemSelector ?? listing.itemSelector, maxScrolls, patience, signal)
      // Read after the items are there: before that the page may not be drawn yet.
      const name = await collectionName(page, task.rule, collection.text)
      const listed = await addItems(grid, name, id.itemId)
      const left = [...listed].filter((itemId) => !seen.has(itemId)).length
      // A page without items may be one that has not loaded, so it is never finished.
      const done = listed.size > 0 && left === 0
      if (!done) unfinished += 1
      if (cap !== undefined) emit({ type: 'collection', taskId: task.taskId, collectionId: id.itemId, collection: name, done })
    }
  } else {
    const previewed = task.itemIds
    const links = await collectLinks(page, listing.itemSelector, maxScrolls, patience, signal, (soFar) => {
      if (!previewed) return false
      const ids = new Set(soFar.map((link) => identity(link.href, base)?.itemId))
      return previewed.every((id) => ids.has(id))
    })
    await addItems(links, '')
  }
  return [...items.values()]
}

function select(found: Found[], task: Task, emit: TaskDeps['emit']): Found[] {
  let chosen: Found[]
  if (task.itemIds) {
    const byId = new Map(found.map((item) => [item.itemId, item]))
    chosen = []
    for (const wanted of task.itemIds) {
      const item = byId.get(wanted)
      if (item) chosen.push(item)
      else {
        emit({
          type: 'item-done',
          taskId: task.taskId,
          itemId: wanted,
          ok: false,
          errorKind: 'item-unavailable',
          error: 'This previewed item is no longer listed by the site.',
        })
      }
    }
  } else {
    const seen = new Set(task.seenItemIds)
    chosen = found.filter((item) => !seen.has(item.itemId))
  }
  return chosen.slice(0, task.maxItems)
}

async function itemName(page: Page, item: Found, rule: Rule): Promise<string> {
  if (rule.item.nameSelector) {
    const node = page.locator(rule.item.nameSelector).first()
    await node.waitFor({ state: 'attached', timeout: SIGNED_IN_WAIT_MS })
    const text = ((await node.textContent()) ?? '').trim()
    if (text !== '') return text
  }
  if (item.linkText !== '') return item.linkText
  return decodeURIComponent(item.itemId.split('/').pop() ?? 'item')
}

/** The item's own issue date when the rule names where to find it and it can be read. */
async function itemDate(page: Page, rule: Rule): Promise<string | null> {
  if (!rule.item.dateSelector) return null
  const node = page.locator(rule.item.dateSelector).first()
  if ((await node.count()) === 0) return null
  const attribute = await node.getAttribute('datetime')
  return parseIssueDate(attribute ?? '') ?? parseIssueDate((await node.textContent()) ?? '')
}

function folderFor(task: Task, item: Found, name: string, issueDate: string | null): string {
  return resolveFolder(task.rule.pathPattern, {
    site: task.rule.name,
    collection: item.collection,
    number: collectionNumber(task.rule.listing.collectionNumbers, item.collectionId ?? ''),
    item: name,
    date: issueDate ?? task.issueDate ?? task.runDate,
  })
}

/** Waits for an element and says in plain words which one was missing. */
async function appears(control: PwLocator, missing: string): Promise<void> {
  await control.waitFor({ state: 'visible', timeout: SIGNED_IN_WAIT_MS }).catch((err: unknown) => {
    // A browser that was closed says so itself.
    if (err instanceof Error && err.name === 'TimeoutError') throw new WorkerError('download-control-missing', missing)
    throw err
  })
}

async function downloadControls(page: Page, rule: Rule): Promise<PwLocator[]> {
  if (rule.item.downloadRows) {
    const rows = page.locator(rule.item.downloadRows)
    await appears(rows.first(), 'The list of files did not appear on the page. Check "downloadRows" in the site rule.')
    const controls: PwLocator[] = []
    for (const row of await rows.all()) {
      const control = locate(row, rule.item.download)
      if ((await control.count()) !== 1) {
        throw new WorkerError('download-control-missing', 'A file row does not have exactly one download control.')
      }
      controls.push(control)
    }
    return controls
  }
  const all = locate(page, rule.item.download)
  await appears(all.first(), 'No download button appeared on the page. Check "download" in the site rule.')
  return all.all()
}

/** Words by which a site's pop-up says an item has no file to give. */
const NO_FILE = /not found|no files?\b|unavailable|not available|does not exist|no longer|missing/i

function siteSaid(hub: DownloadHub): string {
  return hub.lastDialog.replace(/\s+/g, ' ').trim().slice(0, 120)
}

/** Words by which a site says it has stopped serving downloads to this account. */
const PAUSED =
  /paused (your )?downloads|downloads? (are|is|have been|has been) (temporarily )?(paused|blocked|suspended)|unusual (volume|number|amount) of downloads|too many downloads|(reached|exceeded) (your |the )?(daily |weekly |monthly |hourly )?download (limit|quota)|download (limit|quota) (has been )?(reached|exceeded)/i

/**
 * Watches the page while a download is awaited. A site's notice that downloads are
 * paused may be gone again long before the wait ends, so it is read while it shows.
 */
function watchForPause(page: Page): { said: () => string; stop: () => void } {
  let said = ''
  const timer = setInterval(() => {
    const notice = page.getByText(PAUSED).filter({ visible: true }).first()
    void notice
      .innerText({ timeout: 400 })
      .then((text) => {
        said = text.replace(/\s+/g, ' ').trim().slice(0, 300)
      })
      .catch(() => undefined)
  }, 500)
  return { said: () => said, stop: () => clearInterval(timer) }
}

/** What the page shows after a click that started no download, so the owner can see why. */
async function afterClick(page: Page, hub: DownloadHub): Promise<string> {
  try {
    const said = siteSaid(hub)
    if (said !== '') return ` The site said: "${said}". If the same item fails every run, the item is probably broken on the site; try its download by hand.`
    const title = (await page.title()).trim().slice(0, 80)
    const shown = await page.evaluate(() => {
      const node = [...document.querySelectorAll('[role=alert],[role=status],[class*=toast i],[class*=error i]')].find(
        (element) => element instanceof HTMLElement && element.offsetParent !== null && element.innerText.trim() !== '',
      )
      return node instanceof HTMLElement ? node.innerText.trim() : ''
    })
    const message = shown === '' ? 'showed no message' : `showed: "${shown.replace(/\s+/g, ' ').slice(0, 120)}"`
    return ` After the click the page was "${title}" and ${message}. If the same item fails every run, try its download by hand on the site.`
  } catch {
    return ''
  }
}

type Outcome = 'done' | 'timeout' | 'too-large' | 'spool-full' | 'cancelled'

/** Looks at the download on disk once and says whether it may go on. */
async function inspectProgress(task: Task, deps: TaskDeps, lease: Lease, deadline: number, seen?: (bytes: number) => void): Promise<Outcome> {
  if (deps.signal.aborted) return 'cancelled'
  if (Date.now() > deadline) return 'timeout'
  const [largest, total] = await Promise.all([
    deps.spool.largestDownload(task.taskId),
    deps.spool.downloadBytes(task.taskId),
  ])
  lease.inflight(total)
  seen?.(largest)
  if (largest > task.limits.maxFileBytes) return 'too-large'
  if (await lease.over()) return 'spool-full'
  return 'done'
}

/**
 * Waits for a started download to finish, bounded by the item deadline, the size limit,
 * the spool budget and cancellation. The guard looks every 250 ms and never overlaps
 * itself; the browser keeps writing between two looks, so a limit can be passed by
 * that much before the download is cancelled. A last look after the download has
 * finished catches a file that completed between two looks.
 */
async function finish(download: Download, deadline: number, task: Task, deps: TaskDeps, lease: Lease, report: (bytes: number) => void): Promise<void> {
  // The guard looks far more often than anyone can read.
  let reported = 0
  const tell = (bytes: number): void => {
    if (Date.now() - reported < PROGRESS_MS) return
    reported = Date.now()
    report(bytes)
  }
  const state: { outcome: Outcome; watching: boolean; wake: () => void } = { outcome: 'done', watching: true, wake: () => undefined }
  const guard = (async (): Promise<void> => {
    while (state.watching) {
      // A look that fails says nothing about the size, so the download may not go on.
      const seen = await inspectProgress(task, deps, lease, deadline, tell).catch((): Outcome => 'spool-full')
      if (!state.watching) return
      if (seen !== 'done') {
        state.outcome = seen
        await download.cancel().catch(() => undefined)
        return
      }
      await new Promise<void>((resolve) => {
        const timer = setTimeout(resolve, POLL_MS)
        state.wake = (): void => {
          clearTimeout(timer)
          resolve()
        }
      })
    }
  })()
  let failure: string | null
  try {
    failure = await download.failure()
  } finally {
    state.watching = false
    state.wake()
    await guard.catch(() => undefined)
  }
  if (deps.signal.aborted) throw new Cancelled()
  if (state.outcome === 'timeout') throw new WorkerError('timeout', 'The item took longer than its time limit.')
  if (state.outcome === 'too-large') throw new WorkerError('too-large', 'A file is larger than the size limit.')
  if (state.outcome === 'spool-full') throw new SpoolFull()
  if (failure !== null) throw new WorkerError('download-failed', 'The site did not deliver the complete file.')
  // The finished file is held to the same deadline, size limit and budget as a growing one.
  const last = await inspectProgress(task, deps, lease, deadline).catch((): Outcome => 'spool-full')
  if (last === 'cancelled') throw new Cancelled()
  if (last === 'timeout') throw new WorkerError('timeout', 'The item took longer than its time limit.')
  if (last === 'too-large') throw new WorkerError('too-large', 'A file is larger than the size limit.')
  if (last === 'spool-full') throw new SpoolFull()
}

/**
 * Sets the in-progress figure to what is really left in the downloads directory. When
 * that cannot be read, the last figure stays: bytes are never written off unseen.
 */
async function recount(task: Task, deps: TaskDeps, lease: Lease): Promise<void> {
  await deps.spool.downloadBytes(task.taskId).then(
    (bytes) => lease.inflight(bytes),
    () => undefined,
  )
}

/** Downloads every file of one item. On any failure the item's staged files are removed. */
async function fetchItem(page: Page, hub: DownloadHub, task: Task, item: Found, index: number, deps: TaskDeps, lease: Lease): Promise<string[]> {
  const { spool, config, emit } = deps
  const deadline = Date.now() + task.limits.itemMaxMs
  /** Staged file ids of this item and the bytes the budget holds for each. */
  const staged = new Map<string, number>()
  const names = new Map<string, string>()
  try {
    for (const step of task.rule.item.prepare) {
      const control = locate(page, step).first()
      await appears(control, 'The button that leads to the downloads did not appear on the page. Check "prepare" in the site rule.')
      await control.click()
    }
    const controls = await downloadControls(page, task.rule)
    if (controls.length === 0) throw new WorkerError('download-control-missing', 'No download control was found for this item.')
    // Staged file ids carry a three-digit file number; refuse before anything is fetched.
    if (controls.length > MAX_FILES_PER_ITEM) {
      throw new WorkerError('too-many-files', `This item lists more than ${MAX_FILES_PER_ITEM} files.`)
    }

    for (const [position, control] of controls.entries()) {
      if (position > 0) await pause(task.limits.fileDelayMs ?? 0, task, deps)
      check(deps.signal)
      if (Date.now() > deadline) throw new WorkerError('timeout', 'The item took longer than its time limit.')
      // Never start a file the spool has no room for; wait for the engine to free some.
      await lease.waitForSpace(deadline, deps.signal, () =>
        emit({ type: 'phase', taskId: task.taskId, phase: 'waiting-for-space', itemId: item.itemId }),
      )
      check(deps.signal)
      const progress = { type: 'progress' as const, taskId: task.taskId, itemId: item.itemId, file: position + 1, fileCount: controls.length }
      emit({ ...progress, bytes: 0 })
      hub.lastDialog = ''
      const pending = hub.next(task.limits.downloadStartMs)
      // Avoid an unhandled rejection if the click itself throws first.
      pending.catch(() => undefined)
      const notice = watchForPause(page)
      const download = await (async () => {
        try {
          await control.click()
          return await pending
        } catch (err) {
          if (!(err instanceof WorkerError && err.kind === 'download-not-started')) throw err
          // The site has stopped serving this account: asking for more would be refused too.
          const popUp = hub.lastDialog.replace(/\s+/g, ' ').trim().slice(0, 300)
          const paused = notice.said() || (PAUSED.test(popUp) ? popUp : '')
          if (paused !== '') throw new WorkerError('downloads-paused', scrub(`The site has paused downloads: "${paused}"`))
          // The site itself says there is nothing to download: not a fault of this run.
          const said = siteSaid(hub)
          if (NO_FILE.test(said)) throw new WorkerError('site-no-file', scrub(`The site says this item has no file: "${said}".`))
          throw new WorkerError(err.kind, scrub(err.message + (await afterClick(page, hub))))
        } finally {
          notice.stop()
        }
      })()
      try {
        if (loggedOutByUrl(page, task.rule)) throw new NeedsLogin()
        if (await downloadFromLocalNetwork(download, config.fixtureOrigin)) {
          emit({ type: 'blocked-request', taskId: task.taskId, itemId: item.itemId, finalUrlHost: downloadHost(download) })
          await download.cancel().catch(() => undefined)
          throw new WorkerError('download-host', 'The file is served from a local network address, which is never allowed.')
        }
        const incoming = sanitizeFilename(download.suggestedFilename())
        await finish(download, deadline, task, deps, lease, (bytes) => emit({ ...progress, filename: incoming, bytes }))

        const filename = sanitizeFilename(download.suggestedFilename())
        const key = filenameKey(filename)
        if (names.has(key)) throw new WorkerError('duplicate-filename', `Two files of this item are both named "${filename}".`)

        const fileId = spool.fileId(index, position + 1)
        const target = spool.filePath(task.taskId, fileId)
        // Give the browser's own file its staged name instead of copying it, so the
        // file never takes its size twice. Where that is not possible the item fails.
        const artifact = await download.path()
        const size = await spool.adopt(task.taskId, artifact, fileId).catch(() => {
          throw new WorkerError('transfer-unsupported', 'The finished download could not be moved into the spool without copying it.')
        })
        // Counted as staged from the moment it has its staged name, with the size
        // that was verified during the transfer; it is never counted a second time.
        lease.commit(size)
        staged.set(fileId, size)
        // Drop the browser's name now; the staged file is then the only one.
        await download.delete()
        // Nothing is reported until the staged name is the file's only name.
        if (!(await spool.soleName(task.taskId, fileId))) {
          throw new WorkerError('transfer-unsupported', 'The finished download still has a second name in scratch space.')
        }
        const inspected = await inspectFile(target)
        if (inspected.bytes !== size) throw new WorkerError('download-failed', 'The staged file changed size after it was transferred.')
        if (inspected.bytes > task.limits.maxFileBytes) throw new WorkerError('too-large', 'A file is larger than the size limit.')
        if (inspected.looksLikeHtml) throw new WorkerError('html-response', 'The site sent a web page instead of the file.')
        names.set(key, filename)
        emit({
          type: 'file-staged',
          taskId: task.taskId,
          itemId: item.itemId,
          filename,
          relativeStagedPath: spool.relativePath(task.taskId, fileId),
          bytes: inspected.bytes,
          sha256: inspected.sha256,
          finalUrlHost: downloadHost(download),
        })
      } finally {
        hub.done(download)
        await download.delete().catch(() => undefined)
        await recount(task, deps, lease)
      }
    }
    return [...names.values()]
  } catch (err) {
    await hub.cancelAll()
    for (const [fileId, bytes] of staged) {
      // The bytes are given back only when the file is really gone.
      const removed = await spool.removeFile(task.taskId, fileId).then(
        () => true,
        () => false,
      )
      if (removed) lease.drop(bytes)
    }
    await recount(task, deps, lease)
    throw err
  }
}

/** Runs the task and always finishes with exactly one `end` event. */
export async function runTask(task: Task, deps: TaskDeps): Promise<void> {
  const { config, spool, locks, emit, signal } = deps
  const id = task.taskId
  const budget = deps.budget ?? budgetFor(config, spool)
  let lease: Lease | null = null
  let context: BrowserContext | null = null
  let closing: Promise<void> | null = null
  const closeContext = (): Promise<void> => {
    if (context === null) return Promise.resolve()
    // A second Playwright close returns while the first is still in progress.
    // Cancellation and final cleanup must await the same browser teardown.
    closing ??= context.close().catch(() => undefined)
    return closing
  }
  const abortContext = (): void => { void closeContext() }
  let spooled = false
  let stopped = false
  let endKind: string | undefined
  let endMessage: string | undefined

  if (!locks.acquire(task.profile, id)) {
    emit({ type: 'fatal', taskId: id, errorKind: 'profile-busy', error: 'This browser profile is in use by another task or sign-in.' })
    emit({ type: 'end', taskId: id, ok: false, stopped: true, errorKind: 'profile-busy' })
    return
  }

  try {
    check(signal)
    emit({ type: 'phase', taskId: id, phase: 'starting' })
    await spool.prepare(id).catch(() => {
      throw new WorkerError('task-exists', 'A spool for this task id already exists. Task ids are used once.')
    })
    spooled = true
    // Hold this task's share of the budget first, so a measurement that is already
    // running is repeated without this task's directory in it; then count what earlier
    // tasks left behind.
    const held = budget.open(id)
    lease = held
    // Without a measurement nothing is known about the room left, so nothing is started.
    await budget.refresh().catch(() => {
      throw new WorkerError('spool_full', 'The download spool could not be measured, so the task was not started.')
    })
    context = await openContext(config, { profile: task.profile, scratchDir: spool.scratchDir(id), headless: config.headless })
    signal.addEventListener('abort', abortContext, { once: true })
    check(signal)
    await installGuard(context, config.fixtureOrigin, (host) => emit({ type: 'blocked-request', taskId: id, finalUrlHost: host }))
    const hub = new DownloadHub(context)
    const page = context.pages()[0] ?? (await context.newPage())

    emit({ type: 'phase', taskId: id, phase: 'checking sign-in' })
    await goto(page, task.startUrl)
    await requireSignedIn(page, task.rule)

    emit({ type: 'phase', taskId: id, phase: 'listing' })
    const found = await discover(page, task, config, signal, emit)
    if (found?.length === 0) throw new WorkerError('no-items', 'The site listed no items. The page layout may have changed.')
    const chosen = select(found ?? [], task, emit)

    let failures = 0
    for (const [position, item] of chosen.entries()) {
      check(signal)
      const index = position + 1
      if (position > 0) await pause(task.limits.itemDelayMs, task, { emit, signal })
      check(signal)
      try {
        const problem = urlProblem(item.url, config.fixtureOrigin)
        if (problem) throw new WorkerError('navigation-host', `The item address is not allowed: ${problem}.`)
        // A preview only needs the item page when the name or date comes from it.
        const visit = task.kind === 'crawl' || task.rule.item.nameSelector !== undefined || task.rule.item.dateSelector !== undefined
        if (visit) {
          await goto(page, item.url)
          await requireSignedIn(page, task.rule)
        }
        const name = visit ? await itemName(page, item, task.rule) : item.linkText || decodeURIComponent(item.itemId.split('/').pop() ?? 'item')
        const issueDate = visit ? await itemDate(page, task.rule) : null
        const relativeFolder = folderFor(task, item, name, issueDate)
        const common = {
          taskId: id,
          itemId: item.itemId,
          name,
          relativeFolder,
          ...(issueDate ? { issueDate } : {}),
          ...(item.collection ? { collection: item.collection } : {}),
          ...(item.collectionId ? { collectionId: item.collectionId } : {}),
        }

        if (task.kind === 'preview') {
          emit({ type: 'item', ...common })
          continue
        }
        emit({ type: 'item-start', ...common })
        emit({ type: 'phase', taskId: id, phase: 'downloading', itemId: item.itemId })
        const files = await fetchItem(page, hub, task, item, index, deps, held)
        emit({ type: 'item-done', ...common, ok: true, files })
        failures = 0
      } catch (err) {
        if (err instanceof Cancelled || err instanceof NeedsLogin || signal.aborted) throw err
        if (err instanceof SpoolFull) {
          // Later items would fail the same way. Stop; this item and the rest stay unseen.
          emit({ type: 'item-done', taskId: id, itemId: item.itemId, ok: false, errorKind: 'spool-full', error: 'The download spool is full; this item was not downloaded.' })
          throw new WorkerError('spool_full', 'The download spool is full. Items already reported were kept; the rest were not downloaded.')
        }
        const failure = toWorkerError(err, 'item-failed')
        emit({ type: 'item-done', taskId: id, itemId: item.itemId, ok: false, errorKind: failure.kind, error: failure.message })
        // The run ends here, with the site's own words as its reason.
        if (failure.kind === 'downloads-paused') throw failure
        failures += 1
        if (failures >= MAX_CONSECUTIVE_FAILURES) {
          throw new WorkerError('repeated-failures', 'Several items in a row failed, so the run was stopped.')
        }
      }
    }
  } catch (err) {
    stopped = true
    if (err instanceof Cancelled || signal.aborted) {
      endKind = 'cancelled'
    } else if (err instanceof NeedsLogin) {
      endKind = 'needs-login'
      emit({ type: 'needs-login', taskId: id, errorKind: 'needs-login', error: 'The site sign-in has ended. Sign in again from Accounts.' })
    } else {
      const failure = toWorkerError(err, 'fatal')
      endKind = failure.kind
      endMessage = failure.message
      emit({ type: 'fatal', taskId: id, errorKind: failure.kind, error: failure.message })
    }
  } finally {
    signal.removeEventListener('abort', abortContext)
    await closeContext()
    if (spooled) await spool.removeScratch(id).catch(() => undefined)
    // A preview never leaves files behind; a crawl's spool stays until the engine deletes the task.
    if (spooled && task.kind === 'preview') await spool.removeTask(id).catch(() => undefined)
    // Closing keeps everything this task held counted, including its cache allowance,
    // because removing the scratch space may have failed. The measurement that follows
    // replaces that with what is really on disk; if it fails, the cautious figure stays.
    if (lease) {
      lease.close()
      await budget.refresh().catch(() => undefined)
    }
    locks.release(task.profile, id)
    emit({
      type: 'end',
      taskId: id,
      ok: !stopped,
      stopped,
      ...(endKind ? { errorKind: endKind } : {}),
      ...(endMessage ? { error: endMessage } : {}),
    })
  }
}
