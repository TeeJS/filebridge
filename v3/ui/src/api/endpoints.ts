// Typed wrappers for docs/api-v1.md. Shapes come from types.ts only.
import { query, request } from './client'
import type {
  Account,
  AgentCredential,
  Config,
  CredentialDraft,
  FilterGroup,
  FolderList,
  ForgetSeenInput,
  ForgetSeenResult,
  GoogleConfig,
  ImportSeenInput,
  ImportSeenResult,
  Inbox,
  InboxItem,
  Job,
  JobDraft,
  LoginSession,
  Page,
  PreviewAction,
  PreviewActivity,
  PreviewRequest,
  Proposal,
  ProposalState,
  Provider,
  RecoveryReview,
  Run,
  RunDetail,
  RunState,
  Session,
  OwnedDrops,
  SeenPage,
  SiteRule,
  WebLoginStatus,
} from './types'

export interface Paging {
  offset?: number
  limit?: number
}

export interface Ok {
  ok: true
}

const id = (value: string): string => encodeURIComponent(value)

export const api = {
  session: (): Promise<Session> => request('GET', '/session'),
  loginState: (): Promise<{ configured: boolean; signedIn: boolean; username?: string }> => request('GET', '/login'),
  login: (username: string, password: string): Promise<Ok> => request('POST', '/login', { username, password }),
  logout: (): Promise<Ok> => request('POST', '/logout', {}),
  setLogin: (username: string, password: string): Promise<Ok> => request('PUT', '/login', { username, password }),
  logoutEverywhere: (): Promise<Ok> => request('DELETE', '/login/sessions', {}),

  config: (): Promise<Config> => request('GET', '/config'),
  patchConfig: (patch: {
    timeZone?: string
    schedulesPaused?: boolean
    webhookUrl?: string
    maxScans?: number
    maxRuns?: number
    previewHours?: number
  }): Promise<Config> =>
    request('PATCH', '/config', patch),

  folders: (rootId: string, path: string): Promise<FolderList> =>
    request('GET', `/roots/${id(rootId)}/folders${query({ path })}`),
  createFolder: (rootId: string, parent: string, name: string): Promise<{ rootId: string; path: string }> =>
    request('POST', `/roots/${id(rootId)}/folders`, { parent, name }),

  jobs: (params: Paging & { enabled?: boolean; provider?: Provider } = {}): Promise<Page<Job>> =>
    request('GET', `/jobs${query({ ...params })}`),
  job: (jobId: string): Promise<Job> => request('GET', `/jobs/${id(jobId)}`),
  seenItems: (jobId: string, params: Paging = {}): Promise<SeenPage> =>
    request('GET', `/jobs/${id(jobId)}/seen${query({ ...params })}`),
  ownedDrops: (jobId: string): Promise<OwnedDrops> => request('GET', `/jobs/${id(jobId)}/owned`),
  saveOwnedDrops: (jobId: string, body: { expectedRevision: number; scope: string; numbers: string[] }): Promise<{ owned: number; stalePreviews: number }> =>
    request('PUT', `/jobs/${id(jobId)}/owned`, body),
  forgetSeen: (jobId: string, body: ForgetSeenInput): Promise<ForgetSeenResult> =>
    request('POST', `/jobs/${id(jobId)}/seen/forget`, body),
  importSeen: (jobId: string, body: ImportSeenInput): Promise<ImportSeenResult> =>
    request('POST', `/jobs/${id(jobId)}/seen/import`, body),
  createJob: (job: JobDraft): Promise<Job> => request('POST', '/jobs', job),
  updateJob: (jobId: string, expectedRevision: number, job: JobDraft): Promise<Job> =>
    request('PUT', `/jobs/${id(jobId)}`, { expectedRevision, job }),
  deleteJob: (jobId: string, expectedRevision: number): Promise<Ok> =>
    request('DELETE', `/jobs/${id(jobId)}`, { expectedRevision }),

  preview: (jobId: string, body: PreviewRequest, signal?: AbortSignal): Promise<Proposal> =>
    request('POST', `/jobs/${id(jobId)}/preview`, body, signal),
  activePreviews: (): Promise<PreviewActivity[]> => request('GET', '/previews/active'),
  cancelPreview: (jobId: string): Promise<Ok> => request('POST', `/jobs/${id(jobId)}/preview/cancel`, {}),
  previewActions: (previewId: string, params: Paging = {}): Promise<Page<PreviewAction>> =>
    request('GET', `/previews/${id(previewId)}/actions${query({ ...params })}`),

  proposals: (params: Paging & { status?: ProposalState; jobId?: string } = {}): Promise<Page<Proposal>> =>
    request('GET', `/proposals${query({ ...params })}`),
  approveProposal: (proposalId: string): Promise<Proposal> =>
    request('POST', `/proposals/${id(proposalId)}/approve`, {}),
  rejectProposal: (proposalId: string): Promise<Proposal> =>
    request('POST', `/proposals/${id(proposalId)}/reject`, {}),
  applyProposal: (proposalId: string): Promise<Run> => request('POST', `/proposals/${id(proposalId)}/apply`, {}),

  runJob: (jobId: string, expectedRevision: number, requestId: string): Promise<Run> =>
    request('POST', `/jobs/${id(jobId)}/runs`, { expectedRevision, requestId }),
  /** `states` is sent as one comma-separated `state` filter. */
  runs: (params: Paging & { jobId?: string; states?: RunState[] } = {}): Promise<Page<Run>> => {
    const { states, ...rest } = params
    return request('GET', `/runs${query({ ...rest, state: states && states.length > 0 ? states.join(',') : undefined })}`)
  },
  run: (runId: string, params: Paging = {}): Promise<RunDetail> =>
    request('GET', `/runs/${id(runId)}${query({ ...params })}`),
  cancelRun: (runId: string): Promise<Run> => request('POST', `/runs/${id(runId)}/cancel`, {}),

  inbox: (): Promise<Inbox> => request('GET', '/inbox'),
  markInbox: (action: 'read' | 'unread' | 'dismiss', items: InboxItem[]): Promise<Ok> =>
    request('POST', '/inbox/mark', { action, items }),
  clearInbox: (body: { proposalIds: string[]; failuresThrough?: string }): Promise<Ok> =>
    request('POST', '/inbox/clear', body),
  reviewRecovery: (recoveryId: string, expectedVersion: number): Promise<RecoveryReview> =>
    request('POST', `/recoveries/${id(recoveryId)}/reviewed`, { expectedVersion, confirmReviewed: true }),

  accounts: (): Promise<Account[]> => request('GET', '/accounts'),
  saveGoogleConfig: (body: { clientId: string; clientSecret: string; redirectUrl: string }): Promise<GoogleConfig> =>
    request('PUT', '/accounts/google/config', body),
  connectGoogle: (): Promise<{ url: string; expiresAt: string }> => request('POST', '/accounts/google/connect', {}),
  disconnectGoogle: (): Promise<Ok> => request('DELETE', '/accounts/google', {}),
  saveOneDriveConfig: (body: { clientId: string; clientSecret: string; redirectUrl: string }): Promise<GoogleConfig> =>
    request('PUT', '/accounts/onedrive/config', body),
  connectOneDrive: (): Promise<{ url: string; expiresAt: string }> => request('POST', '/accounts/onedrive/connect', {}),
  disconnectOneDrive: (): Promise<Ok> => request('DELETE', '/accounts/onedrive', {}),
  startWebLogin: (ruleId: string, signal?: AbortSignal): Promise<LoginSession> =>
    request('POST', `/accounts/web/${id(ruleId)}/login`, {}, signal),
  /** Reads a sign-in in progress; it does not finish it. */
  webLoginStatus: (ruleId: string, leaseId: string): Promise<WebLoginStatus> =>
    request('GET', `/accounts/web/${id(ruleId)}/login/${id(leaseId)}`),
  /** Asks the engine to check the site and, if it is signed in, to finish the sign-in. */
  completeWebLogin: (ruleId: string, leaseId: string, signal?: AbortSignal): Promise<WebLoginStatus> =>
    request('POST', `/accounts/web/${id(ruleId)}/login/${id(leaseId)}/complete`, {}, signal),
  closeWebLogin: (ruleId: string, leaseId: string): Promise<unknown> =>
    request('DELETE', `/accounts/web/${id(ruleId)}/login/${id(leaseId)}`, {}),

  filters: (): Promise<FilterGroup[]> => request('GET', '/filters'),
  saveFilter: (group: { id: string; name: string; patterns: string[] }): Promise<FilterGroup> => {
    const body = { name: group.name, patterns: group.patterns }
    return group.id === '' ? request('POST', '/filters', body) : request('PUT', `/filters/${id(group.id)}`, body)
  },
  deleteFilter: (groupId: string): Promise<Ok> => request('DELETE', `/filters/${id(groupId)}`, {}),

  rules: (): Promise<SiteRule[]> => request('GET', '/rules'),
  ruleDefinition: (ruleId: string): Promise<{ definition: unknown }> => request('GET', `/rules/${id(ruleId)}`),
  saveRule: (ruleId: string, definition: object): Promise<SiteRule> =>
    request('PUT', `/rules/${id(ruleId)}`, { definition }),

  credentials: (): Promise<AgentCredential[]> => request('GET', '/credentials'),
  createCredential: (draft: CredentialDraft): Promise<{ credential: AgentCredential; token: string }> =>
    request('POST', '/credentials', draft),
  revokeCredential: (credentialId: string): Promise<Ok> =>
    request('DELETE', `/credentials/${id(credentialId)}`, {}),

  testNotification: (): Promise<Ok> => request('POST', '/notifications/test', {}),
}
