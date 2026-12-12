// Shared server state for the shell: jobs, inbox, configuration and active runs.
// The server is the source of truth; every change event leads to a refetch.
import { computed, reactive } from 'vue'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import { startEvents } from '../api/events'
import type { Config, Inbox, Job, Run } from '../api/types'
import { signOut } from './session'

interface DataState {
  jobs: Job[]
  jobsTotal: number
  loaded: boolean
  inbox: Inbox | null
  config: Config | null
  activeRuns: Run[]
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
let refreshTimer: ReturnType<typeof setTimeout> | null = null
let refreshing = false
let refreshAgain = false

async function loadActiveRuns(): Promise<void> {
  const page = await api.runs({ states: ['running', 'queued'], limit: 20 })
  // The list is newest first; keep the running one in front for the run bar.
  data.activeRuns = [...page.items].sort((a, b) => Number(b.state === 'running') - Number(a.state === 'running'))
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
}

export function stopData(): void {
  if (stopEvents) stopEvents()
  stopEvents = null
  if (pollTimer) clearInterval(pollTimer)
  pollTimer = null
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshTimer = null
  data.jobs = []
  data.jobsTotal = 0
  data.loaded = false
  data.inbox = null
  data.config = null
  data.activeRuns = []
  data.connected = false
  data.error = ''
}
