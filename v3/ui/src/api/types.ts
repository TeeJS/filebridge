// API v1 contract owned by Codex. Shared with the Go implementation and contract
// tests; frontend components must not invent endpoint fields or state names.
export interface ApiError { error: { code: string; message: string; fields?: Record<string, string> } }
export interface Page<T> { items: T[]; total: number; offset: number; limit: number }
export type Provider = 'drive' | 'onedrive' | 'web'
export type Authority = 'approval' | 'autonomous'
export type RunState = 'queued' | 'running' | 'interrupted' | 'succeeded' | 'failed' | 'cancelled' | 'needs_login'
export type ProposalState = 'pending' | 'approved' | 'applied' | 'rejected' | 'stale'
export interface Schedule {
  kind: 'manual' | 'interval' | 'cron'
  everyMinutes?: number
  cron?: string
  timeZone: string
  missedPolicy: 'once' | 'skip'
}
export interface Compare { mode: 'changed' | 'all'; time: boolean; size: boolean; content: boolean; newerOnly: boolean }
export interface JobDraft {
  name: string
  provider: Provider
  sourceUrl: string
  destinationRootId: string
  relativeDestination: string
  issueMonth?: string
  enabled: boolean
  authority: Authority
  allowedHosts: string[]
  schedule: Schedule
  compare: Compare
  subfolderFromSource: boolean
  /** Save Google documents as PDF or Excel files instead of skipping them. */
  exportGoogle?: boolean
  include: string[]
  exclude: string[]
  /** IDs of saved pattern groups that apply on top of include and exclude. */
  includeGroups?: string[]
  excludeGroups?: string[]
  /** Without maxItems, every new item is downloaded. */
  web?: { ruleId: string; maxItems?: number; maxCollections?: number; delaySeconds?: number; randomDelay?: boolean }
}
export interface Job extends JobDraft {
  id: string
  revision: number
  createdAt: string
  updatedAt: string
  nextRunAt?: string
  lastRun?: Run
  needsLogin: boolean
  sourceUrlRedacted: boolean
}
export interface Root { id: string; label: string; path: string; available?: boolean; reason?: string }
export interface FilterGroup { id: string; name: string; patterns: string[] }
export interface FolderList { rootId: string; path: string; folders: { name: string; usable: boolean }[]; truncated: boolean }
export interface Issue { path?: string; code: string; message: string; blocking: boolean }
export interface PreviewAction { relativePath: string; action: 'download' | 'unchanged' | 'skip'; reason: string; bytes: number | null; overwrites: boolean }
export interface Preview {
  id: string
  jobId: string
  revision: number
  createdAt: string
  counts: { files: number | null; bytes: number | null; overwrites: number | null; deletions: 0; unchanged: number }
  actions: Page<PreviewAction>
  issues: Issue[]
}
export interface Proposal {
  decidedBy?: string
  decidedAt?: string
  id: string
  jobId: string
  expectedRevision: number
  proposer: string
  createdAt: string
  expiresAt: string
  status: ProposalState
  staleReason?: string
  sourceUrl: string
  previousSourceUrl: string
  issueMonth?: string
  resolvedDestination: string
  requestId: string
  preview: Preview
  runId?: string
}
export interface PreviewRequest { expectedRevision: number; requestId: string; sourceUrl?: string; issueMonth?: string; relativeDestination?: string }
export interface Progress { phase: string; relativePath?: string; filesDone: number; filesTotal: number | null; bytesDone: number; bytesTotal: number | null; bytesPerSecond: number }
export interface FileOutcome { relativePath: string; state: 'downloaded' | 'unchanged' | 'skipped' | 'failed'; bytes: number; sha256?: string; message?: string }
export interface Run {
  id: string
  jobId: string
  jobName: string
  revision: number
  state: RunState
  trigger: 'manual' | 'schedule' | 'agent'
  proposalId?: string
  createdAt: string
  startedAt?: string
  finishedAt?: string
  files: number
  bytes: number
  progress?: Progress
  error?: string
  warnings: string[]
}
export interface RunDetail extends Run { outcomes: Page<FileOutcome>; issues: Issue[] }
export interface Session { role: 'admin' | 'viewer' | 'agent'; name: string; scopes: string[]; jobIds: string[]; instanceId: string }
export interface Account {
  id: string
  provider: Provider
  label: string
  state: 'not_configured' | 'disconnected' | 'connected' | 'needs_login' | 'checking'
  lastCheckedAt?: string
  lastRefreshAt?: string
  reconsentAt?: string
  message?: string
}
export interface GoogleConfig { clientId: string; clientSecretSet: boolean; redirectUrl: string }
export interface SiteRule { id: string; name: string; hosts: string[]; valid: boolean; message?: string }
export interface AgentCredential { id: string; name: string; scopes: string[]; jobIds: string[]; createdAt: string; expiresAt?: string; revoked: boolean }
export interface CredentialDraft { name: string; scopes: string[]; jobIds: string[]; allJobs: boolean; expiresAt?: string }
export interface Config {
  instanceId: string
  version: string
  timeZone: string
  roots: Root[]
  schedulesPaused: boolean
  maxScans: number
  maxRuns: number
  previewHours: number
  deletionEnabled: false
  workerAvailable: boolean
  webhookConfigured: boolean
  google: GoogleConfig
  oneDrive: GoogleConfig
  scopes: string[]
}
export interface RecoveryIssue { id: string; version: number; runId: string; rootId: string; relativePath: string; message: string; updatedAt: string; artifactPaths: string[] }
export interface RecoveryReview { id: string; reviewedAt: string; reviewedBy: string }
export interface SeenItem { id: string; version: number; itemId: string; issuePeriod: string; runId: string; completedAt: string }
/** A drop the owner may already have, found by its folder in the job's destination. */
export interface OwnedDrop { number: string; folder?: string; empty: boolean; owned: boolean; filling: boolean }
export interface OwnedDrops { jobId: string; jobRevision: number; scope: string; items: OwnedDrop[]; unmatched?: string[] }
export interface SeenPage extends Page<SeenItem> { jobId: string; jobRevision: number; scope: string }
export interface ForgetSeenInput { expectedRevision: number; scope: string; entries: { id: string; version: number }[]; requestId: string; confirmForget: true }
export interface ForgetSeenResult { jobId: string; forgotten: number; stalePreviews: number; at: string; by: string }
export interface ImportSeenInput { expectedRevision: number; scope: string; items: { itemId: string; at?: string }[] }
export interface ImportSeenResult { jobId: string; imported: number; alreadyFetched: number; skipped: number; stalePreviews: number; at: string; by: string }
/** A preview, or the planning step of a run, that is working right now. */
export interface PreviewActivity { jobId: string; jobName: string; scheduled: boolean; startedAt: string; phase: string; detail?: string; done: number; waiting: boolean; cancelling: boolean }
export interface Inbox { proposals: Proposal[]; signIns: Account[]; failures: Run[]; recoveries?: RecoveryIssue[]; read?: string[] }
export interface InboxItem { kind: 'proposal' | 'run'; id: string }
export interface LoginSession { id: string; url: string; expiresAt: string }
export interface WebLoginStatus { state: 'waiting' | 'connected' | 'expired' | 'failed'; message?: string }
