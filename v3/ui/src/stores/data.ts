// Shared server state for the shell: jobs, inbox, configuration and active runs.
// The server is the source of truth; every change event leads to a refetch.
import { computed, reactive } from 'vue'
import { ApiFailure, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import { startEvents } from '../api/events'
import type { Config, Inbox, Job, PreviewActivity, Run } from '../api/types'
import { signOut } from './session'

interface DataState {
  jobs: Job[]
  jobsTotal: number
  loaded: boolean
  inbox: Inbox | null
  config: Config | null
  activeRuns: Run[]
  previews: PreviewActivity[]
  connected: boolean
  error: string
  /** Increases after every refresh so views can reload their own data. */
  tick: number
}

export const data = reactive<DataState>({
  jobs: [],
  jobsTotal: 0,
  loaded: false,
  inbox: null,
  config: null,
  activeRuns: [],
  previews: [],
  connected: false,
  error: '',
  tick: 0,
})

export const inboxCount = computed<number>(() => {
  const inbox = data.inbox
  if (!inbox) return 0
  return (
    inbox.proposals.filter((p) => p.status === 'pending').length +
    inbox.signIns.length +
    inbox.failures.length +
    (inbox.recoveries?.length ?? 0)
  )
})

export const pendingApprovals = computed<number>(
  () => data.inbox?.proposals.filter((p) => p.status === 'pending').length ?? 0,
)

let stopEvents: (() => void) | null = null
let pollTimer: ReturnType<typeof setInterval> | null = null
let previewTimer: ReturnType<typeof setInterval> | null = null
let refreshTimer: ReturnType<typeof setTimeout> | null = null
let refreshing = false
let refreshAgain = false

async function loadActiveRuns(): Promise<void> {
  const page = await api.runs({ states: ['running', 'queued'], limit: 20 })
  // The list is newest first; keep the running one in front for the run bar.
  data.activeRuns = [...page.items].sort((a, b) => Number(b.state === 'running') - Number(a.state === 'running'))
}

async function loadPreviews(): Promise<void> {
  data.previews = await api.activePreviews()
}

/** Jobs whose preview was cancelled here, so a dropped request is not sent again. */
const cancelledJobs = new Set<string>()

export async function cancelPreview(jobId: string): Promise<void> {
  cancelledJobs.add(jobId)
  try {
    await api.cancelPreview(jobId)
  } catch (err) {
    // Finished in the meantime: there is nothing left to cancel.
    if (!(err instanceof ApiFailure && err.status === 404)) throw err
  } finally {
    scheduleRefresh()
  }
}

const pause = (ms: number): Promise<void> => new Promise((resolve) => setTimeout(resolve, ms))

/**
 * Sends a preview or run request and waits for its result, however long planning takes.
 * A front proxy drops a quiet request after about a minute while the engine keeps working;
 * then this waits for the job's preview to end and repeats the request. `send` must reuse
 * one request ID, so the repeat returns the finished result instead of starting over.
 */
export async function waitForPreview<T>(jobId: string, send: () => Promise<T>, signal?: AbortSignal): Promise<T> {
  cancelledJobs.delete(jobId)
  scheduleRefresh()
  for (let attempt = 1; ; attempt++) {
    try {
      return await send()
    } catch (err) {
      const dropped = err instanceof ApiFailure && (err.status === 0 || (err.code === 'http' && [502, 503, 504, 524].includes(err.status)))
      if (!dropped || attempt >= 4) throw err
      let unreachable = 0
      for (let working = true; working;) {
        await pause(1000)
        signal?.throwIfAborted()
        try {
          working = (await api.activePreviews()).some((preview) => preview.jobId === jobId)
          unreachable = 0
        } catch {
          unreachable += 1
          if (unreachable >= 30) throw err
        }
      }
      if (cancelledJobs.has(jobId)) throw new ApiFailure(409, 'cancelled', 'The preview was cancelled. Nothing was downloaded or changed.')
    }
  }
}

export async function refresh(): Promise<void> {
  if (refreshing) {
    refreshAgain = true
    return
  }
  refreshing = true
  try {
    const results = await Promise.allSettled([
      api.jobs({ limit: 200 }).then((page) => {
        data.jobs = page.items
        data.jobsTotal = page.total
      }),
      api.inbox().then((inbox) => {
        data.inbox = inbox
      }),
      api.config().then((config) => {
        data.config = config
      }),
      loadActiveRuns(),
      loadPreviews(),
    ])
    const failed = results.find((r): r is PromiseRejectedResult => r.status === 'rejected')
    data.error = failed ? errorMessage(failed.reason) : ''
    data.loaded = true
    data.tick += 1
  } finally {
    refreshing = false
    if (refreshAgain) {
      refreshAgain = false
      void refresh()
    }
  }
}

/** Collapses bursts of change events into one refetch. */
export function scheduleRefresh(): void {
  if (refreshTimer) return
  refreshTimer = setTimeout(() => {
    refreshTimer = null
    void refresh()
  }, 250)
}

export function startData(): void {
  stopData()
  void refresh()
  stopEvents = startEvents({
    onOpen: () => {
      data.connected = true
      scheduleRefresh()
    },
    onClose: () => {
      data.connected = false
    },
    onChange: () => scheduleRefresh(),
    onUnauthorized: () => signOut('The sign-in ended. Enter the access token again.'),
  })
  // Progress numbers move faster than change events need to; poll only while a run is active.
  pollTimer = setInterval(() => {
    if (data.activeRuns.length === 0) return
    loadActiveRuns()
      .then(() => {
        if (data.activeRuns.length === 0) scheduleRefresh()
      })
      .catch(() => {
        // The next change event or reconnect refreshes everything.
      })
  }, 2000)
  previewTimer = setInterval(() => {
    if (data.previews.length === 0) return
    loadPreviews()
      .then(() => {
        if (data.previews.length === 0) scheduleRefresh()
      })
      .catch(() => {
        // The next change event or reconnect refreshes everything.
      })
  }, 1000)
}

export function stopData(): void {
  if (stopEvents) stopEvents()
  stopEvents = null
  if (pollTimer) clearInterval(pollTimer)
  pollTimer = null
  if (previewTimer) clearInterval(previewTimer)
  previewTimer = null
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshTimer = null
  data.jobs = []
  data.jobsTotal = 0
  data.loaded = false
  data.inbox = null
  data.config = null
  data.activeRuns = []
  data.previews = []
  data.connected = false
  data.error = ''
}
