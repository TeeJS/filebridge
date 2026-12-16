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
  // collectionNumbers: how to read {number} from a collection's path. With it, links to
  // other kinds of collections are ignored.
  listing: { itemSelector: string; collectionNumbers?: { prefix: string; label: string }[]; collectionSelector?: string; collectionItemSelector?: string; collectionNameSelector?: string; maxScrolls?: number }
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
  // Open at most this many collections that still hold something new. Left out: all.
  maxCollections?: number
  // Collections whose items have all been fetched; only the newest is looked at again.
  doneCollectionIds?: string[]
  // Numbers of collections the owner already has from elsewhere. Never opened.
  ownedCollections?: string[]
  // For a crawl: the collections its items were found in. No others are opened.
  collectionIds?: string[]
  runDate: string
  issueDate?: string
  // itemDelayMs: pause before each collection page and between items.
  // fileDelayMs: pause between the files of one item. Left out: none.
  // randomDelay: each pause is a random length, from one second up to those two.
  limits: { downloadStartMs: number; itemMaxMs: number; maxFileBytes: number; itemDelayMs: number; fileDelayMs?: number; randomDelay?: boolean }
}
export interface WorkerEvent {
  type: 'phase' | 'progress' | 'collection' | 'item' | 'item-start' | 'file-staged' | 'item-done' | 'needs-login' | 'blocked-request' | 'fatal' | 'end'
  taskId: string
  itemId?: string
  collection?: string
  collectionId?: string
  // On collection: it has items, and all of them had been fetched before this task.
  done?: boolean
  name?: string
  phase?: string
  // On phase "pausing": how long.
  seconds?: number
  // On progress: which file of the item is coming in, with bytes so far. The filename is
  // left out until the site has started the download.
  file?: number
  fileCount?: number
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
