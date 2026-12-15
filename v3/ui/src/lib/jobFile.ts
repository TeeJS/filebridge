// Jobs as a file: the job settings plus the pattern groups and site rules they refer to,
// so that a file works on another installation. No sign-ins, tokens or history.
import { ApiFailure } from '../api/client'
import { api } from '../api/endpoints'
import type { FilterGroup, Job, JobDraft } from '../api/types'
import { toDraft } from './format'

const FORMAT = 'filebridge-jobs'
const VERSION = 1

export interface JobFile {
  format: typeof FORMAT
  version: number
  exportedAt: string
  jobs: JobDraft[]
  filterGroups: FilterGroup[]
  siteRules: { id: string; definition: object }[]
}

export async function allJobs(): Promise<Job[]> {
  const jobs: Job[] = []
  for (;;) {
    const page = await api.jobs({ offset: jobs.length, limit: 200 })
    jobs.push(...page.items)
    if (page.items.length === 0 || jobs.length >= page.total) return jobs
  }
}

export async function buildJobFile(jobs: Job[]): Promise<JobFile> {
  const groupIds = new Set(jobs.flatMap((job) => [...(job.includeGroups ?? []), ...(job.excludeGroups ?? [])]))
  const ruleIds = [...new Set(jobs.flatMap((job) => (job.web ? [job.web.ruleId] : [])))]
  const filterGroups = groupIds.size > 0 ? (await api.filters()).filter((group) => groupIds.has(group.id)) : []
  const siteRules: JobFile['siteRules'] = []
  for (const id of ruleIds) {
    const { definition } = await api.ruleDefinition(id)
    if (typeof definition === 'object' && definition !== null) siteRules.push({ id, definition })
  }
  return { format: FORMAT, version: VERSION, exportedAt: new Date().toISOString(), jobs: jobs.map(toDraft), filterGroups, siteRules }
}

export function saveJobFile(file: JobFile): void {
  const only = file.jobs.length === 1 ? file.jobs[0] : undefined
  const name = only ? only.name.replace(/[^A-Za-z0-9 _-]+/g, ' ').trim() || 'job' : 'jobs'
  const url = URL.createObjectURL(new Blob([JSON.stringify(file, null, 2)], { type: 'application/json' }))
  const link = document.createElement('a')
  link.href = url
  link.download = `FileBridge ${name} ${file.exportedAt.slice(0, 10)}.json`
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), 10_000)
}

const isObject = (value: unknown): value is Record<string, unknown> => typeof value === 'object' && value !== null && !Array.isArray(value)

/** Checks the file's shape only; the engine checks every setting when a job is saved. */
export function parseJobFile(text: string): JobFile {
  let value: unknown
  try {
    value = JSON.parse(text)
  } catch {
    throw new Error('This file is not valid JSON. Choose a file that FileBridge exported.')
  }
  if (!isObject(value) || value.format !== FORMAT) throw new Error('This is not a FileBridge 3.0 job file.')
  if (value.version !== VERSION) throw new Error('This file was made by a newer FileBridge. Update this one first.')
  const content = value
  const list = (key: string, valid: (item: Record<string, unknown>) => boolean): unknown[] => {
    const items = content[key]
    if (!Array.isArray(items) || !items.every((item) => isObject(item) && valid(item))) throw new Error(`This file is damaged: its "${key}" list cannot be read.`)
    return items
  }
  const isText = (item: unknown): boolean => typeof item === 'string'
  const isTextList = (item: unknown): boolean => Array.isArray(item) && item.every(isText)
  const jobs = list(
    'jobs',
    (job) =>
      [job.name, job.provider, job.destinationRootId].every(isText) &&
      [job.includeGroups, job.excludeGroups].every((ids) => ids === undefined || isTextList(ids)) &&
      (job.web === undefined || (isObject(job.web) && isText(job.web.ruleId))),
  )
  const filterGroups = list('filterGroups', (group) => isText(group.id) && isText(group.name) && isTextList(group.patterns))
  const siteRules = list('siteRules', (rule) => isText(rule.id) && isObject(rule.definition))
  if (jobs.length === 0) throw new Error('This file contains no jobs.')
  return { ...(content as unknown as JobFile), jobs: jobs as JobDraft[], filterGroups: filterGroups as FilterGroup[], siteRules: siteRules as JobFile['siteRules'] }
}

const samePatterns = (a: string[], b: string[]): boolean => a.length === b.length && a.every((pattern) => b.includes(pattern))

/**
 * Finds or makes one group of the file here and returns its ID on this installation.
 * A group that exists is never changed: other jobs may use it.
 */
async function placeGroup(group: FilterGroup, here: FilterGroup[]): Promise<string> {
  const same = here.find((other) => samePatterns(other.patterns, group.patterns) && (other.id === group.id || other.name.toLowerCase() === group.name.toLowerCase()))
  if (same) return same.id
  const taken = new Set(here.map((other) => other.name.toLowerCase()))
  let name = group.name
  for (let copy = 1; taken.has(name.toLowerCase()); copy++) name = `${group.name.slice(0, 60)} (imported${copy > 1 ? ` ${copy}` : ''})`
  const made = await api.saveFilter({ id: '', name, patterns: group.patterns })
  here.push(made)
  return made.id
}

export class JobImporter {
  private readonly groupIds = new Map<string, string>()
  private readonly rulesDone = new Set<string>()
  private here: { groups: FilterGroup[]; rules: Set<string> } | null = null

  constructor(
    private readonly file: JobFile,
    private readonly roots: string[],
    private readonly otherRoot: string,
  ) {}

  /** Adds one job, switched off, with the group and rule it needs. Nothing existing is changed. */
  async add(job: JobDraft): Promise<void> {
    this.here ??= { groups: await api.filters(), rules: new Set((await api.rules()).map((rule) => rule.id)) }
    const draft: JobDraft = { ...job, enabled: false }
    if (!this.roots.includes(draft.destinationRootId)) draft.destinationRootId = this.otherRoot
    for (const key of ['includeGroups', 'excludeGroups'] as const) {
      const ids: string[] = []
      for (const id of job[key] ?? []) ids.push(await this.group(id))
      draft[key] = ids
    }
    if (job.web) await this.rule(job.web.ruleId, this.here.rules)
    await api.createJob(draft)
  }

  private async group(id: string): Promise<string> {
    const known = this.groupIds.get(id)
    if (known) return known
    const group = this.file.filterGroups.find((item) => item.id === id)
    if (!group || !this.here) throw new Error('The file does not contain a pattern group this job uses.')
    const placed = await placeGroup(group, this.here.groups)
    this.groupIds.set(id, placed)
    return placed
  }

  private async rule(id: string, here: Set<string>): Promise<void> {
    if (here.has(id) || this.rulesDone.has(id)) return
    const rule = this.file.siteRules.find((item) => item.id === id)
    if (!rule) throw new Error('The file does not contain the site rule this job uses.')
    try {
      await api.saveRule(id, rule.definition)
    } catch (err) {
      if (err instanceof ApiFailure) throw new Error(`Its site rule could not be added: ${err.message}`, { cause: err })
      throw err
    }
    this.rulesDone.add(id)
  }
}
