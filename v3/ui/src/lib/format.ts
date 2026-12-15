// Display helpers. Unknown values are shown as a dash, never as zero.
import type { Config, Job, JobDraft, Run, RunState, Schedule } from '../api/types'

export const DASH = '—'

export function formatBytes(value: number | null | undefined): string {
  if (value === null || value === undefined) return DASH
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let amount = value
  let unit = 0
  while (amount >= 1024 && unit < units.length - 1) {
    amount /= 1024
    unit += 1
  }
  const digits = unit === 0 || amount >= 100 ? 0 : 1
  return `${amount.toFixed(digits)} ${units[unit]}`
}

export function formatCount(value: number | null | undefined): string {
  return value === null || value === undefined ? DASH : value.toLocaleString()
}

export function formatDateTime(iso: string | undefined): string {
  if (!iso) return DASH
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return DASH
  return date.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
}

export function formatDate(iso: string | undefined): string {
  if (!iso) return DASH
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return DASH
  return date.toLocaleDateString(undefined, { dateStyle: 'medium' })
}

function two(value: string): string {
  return value.padStart(2, '0')
}

export function scheduleText(schedule: Schedule): string {
  if (schedule.kind === 'manual') return 'Manual'
  if (schedule.kind === 'interval') {
    const minutes = schedule.everyMinutes ?? 0
    if (minutes <= 0) return 'Interval'
    if (minutes % 1440 === 0) return minutes === 1440 ? 'Every day' : `Every ${minutes / 1440} days`
    if (minutes % 60 === 0) return minutes === 60 ? 'Every hour' : `Every ${minutes / 60} hours`
    return `Every ${minutes} minutes`
  }
  const cron = (schedule.cron ?? '').trim()
  const parts = cron.split(/\s+/)
  const [minute, hour, day, month, weekday] = parts
  if (
    parts.length === 5 &&
    minute !== undefined &&
    hour !== undefined &&
    /^\d+$/.test(minute) &&
    /^\d+$/.test(hour) &&
    month === '*' &&
    weekday === '*'
  ) {
    const time = `${two(hour)}:${two(minute)}`
    if (day === '*') return `Daily at ${time} · ${schedule.timeZone}`
    if (day !== undefined && /^\d+$/.test(day)) return `Monthly on day ${day} at ${time} · ${schedule.timeZone}`
  }
  return cron ? `${cron} · ${schedule.timeZone}` : 'Schedule not set'
}

export type Tone = 'ok' | 'warn' | 'bad' | 'info' | 'muted'

export function runStateText(state: RunState): string {
  switch (state) {
    case 'queued':
      return 'Queued'
    case 'running':
      return 'Running'
    case 'interrupted':
      return 'Interrupted'
    case 'succeeded':
      return 'Completed'
    case 'failed':
      return 'Failed'
    case 'cancelled':
      return 'Cancelled'
    case 'needs_login':
      return 'Sign-in required'
  }
}

export function runStateTone(state: RunState): Tone {
  switch (state) {
    case 'succeeded':
      return 'ok'
    case 'failed':
      return 'bad'
    case 'interrupted':
    case 'needs_login':
    case 'cancelled':
      return 'warn'
    case 'queued':
    case 'running':
      return 'info'
  }
}

export function isActive(run: Run): boolean {
  return run.state === 'queued' || run.state === 'running'
}

export function providerText(job: Pick<Job, 'provider'>): string {
  return { drive: 'Google Drive', onedrive: 'OneDrive', web: 'Web' }[job.provider]
}

export function destinationText(job: Pick<JobDraft, 'destinationRootId' | 'relativeDestination'>, config: Config | null): string {
  const root = config?.roots.find((r) => r.id === job.destinationRootId)
  const label = root ? root.label : job.destinationRootId
  return job.relativeDestination ? `${label}/${job.relativeDestination}` : label
}

/** The editable part of a job, for PUT /jobs/{id}. */
export function toDraft(job: Job): JobDraft {
  const draft: JobDraft = {
    name: job.name,
    provider: job.provider,
    sourceUrl: job.sourceUrl,
    destinationRootId: job.destinationRootId,
    relativeDestination: job.relativeDestination,
    enabled: job.enabled,
    authority: job.authority,
    allowedHosts: [...job.allowedHosts],
    schedule: { ...job.schedule },
    compare: { ...job.compare },
    subfolderFromSource: job.subfolderFromSource,
    include: [...job.include],
    exclude: [...job.exclude],
  }
  if (job.issueMonth !== undefined) draft.issueMonth = job.issueMonth
  if (job.exportGoogle) draft.exportGoogle = true
  if (job.includeGroups) draft.includeGroups = [...job.includeGroups]
  if (job.excludeGroups) draft.excludeGroups = [...job.excludeGroups]
  if (job.web) draft.web = { ...job.web }
  return draft
}

/**
 * A pasted folder as it is used inside a storage location: forward slashes, no drive
 * letter, no slash at either end. A network path keeps its leading slashes so that the
 * engine can explain the problem. The engine applies the same rule (model.CleanFolder).
 */
export function cleanFolder(text: string): string {
  const folder = text
    .trim()
    .replace(/\\/g, '/')
    .replace(/^[A-Za-z]:/, '')
    .replace(/\/+$/, '')
  return folder.startsWith('//') ? folder : folder.replace(/^\//, '')
}

export function splitLines(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line !== '')
}
