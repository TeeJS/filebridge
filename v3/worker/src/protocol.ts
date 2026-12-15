// Versioned private worker contract. Ernie owns implementation; Codex owns the
// Go client and reviews coordinated protocol changes before either depends on them.
export type Locator = { by: 'css'; selector: string } | { by: 'role'; role: 'button' | 'link'; name: string; exact?: boolean }
export interface Rule {
  protocol: 1
  id: string
  name: string
  hosts: string[]
  // auth.hosts and downloadHosts are accepted from older rules and ignored: the browser
  // may go to any public address, never to a local network one.
  auth: { loginUrl: string; signedInSelector: string; loggedOutUrlIncludes: string[]; hosts?: string[] }
  listing: { itemSelector: string; collectionSelector?: string; collectionItemSelector?: string; maxScrolls?: number }
  // dateSelector: element on the item page whose datetime attribute or text gives the issue date.
  item: { nameSelector?: string; dateSelector?: string; prepare: Locator[]; download: Locator; downloadRows?: string }
  pathPattern: string
  downloadHosts?: string[]
}
export interface Task {
  protocol: 1
  taskId: string
  kind: 'preview' | 'crawl'
  profile: string
  startUrl: string
  rule: Rule
  allowedHosts?: { navigate: string[]; download: string[] }
  seenItemIds: string[]
  // When present, fetch only these already-previewed item identities.
  itemIds?: string[]
  maxItems: number
  runDate: string
  issueDate?: string
  limits: { downloadStartMs: number; itemMaxMs: number; maxFileBytes: number; itemDelayMs: number }
}
export interface WorkerEvent {
  type: 'phase' | 'item' | 'item-start' | 'file-staged' | 'item-done' | 'needs-login' | 'blocked-request' | 'fatal' | 'end'
  taskId: string
  itemId?: string
  collection?: string
  name?: string
  phase?: string
  relativeFolder?: string
  // On item and item-start: the date used for relativeFolder when it came from the item page.
  issueDate?: string
  filename?: string
  relativeStagedPath?: string
  bytes?: number
  sha256?: string
  finalUrlHost?: string
  contentType?: string
  ok?: boolean
  files?: string[]
  error?: string
  errorKind?: string
  stopped?: boolean
}
export interface LoginRequest { profile: string; startUrl: string; rule: Rule }
export interface LoginSession { id: string; path: string; expiresAt: string }
