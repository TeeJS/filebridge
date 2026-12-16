// Structural checks for rules, tasks and login requests. Nothing here starts a browser.
import { patternIssues } from './names.js'
import { isHostname, urlProblem } from './net.js'
import type { Locator, LoginRequest, Rule, Task } from './protocol.js'

export interface Issue {
  path: string
  message: string
}

export const TASK_ID = /^[0-9a-f]{32}$/
export const PROFILE_ID = /^[a-z0-9-]{2,40}$/
const RULE_ID = /^[a-z0-9][a-z0-9-]{1,39}$/
const DATE = /^\d{4}-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])$/

type Obj = Record<string, unknown>

function isObj(value: unknown): value is Obj {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function text(value: unknown, max = 500): value is string {
  return typeof value === 'string' && value.trim() !== '' && value.length <= max
}

function hostList(value: unknown, at: string, issues: Issue[], fixture: URL | null, allowEmpty = false): string[] {
  if (!Array.isArray(value) || (!allowEmpty && value.length === 0) || value.length > 50) {
    issues.push({ path: at, message: 'List the exact host names (1 to 50).' })
    return []
  }
  const out: string[] = []
  value.forEach((entry, index) => {
    if (typeof entry === 'string' && (isHostname(entry) || (fixture !== null && entry === fixture.hostname))) out.push(entry)
    else issues.push({ path: `${at}[${index}]`, message: 'Use a lower-case host name without scheme, port, path or wildcard.' })
  })
  return out
}

function locatorIssues(value: unknown, at: string, issues: Issue[]): void {
  if (!isObj(value)) {
    issues.push({ path: at, message: 'A locator is an object with "by".' })
    return
  }
  if (value.by === 'css') {
    if (!text(value.selector)) issues.push({ path: `${at}.selector`, message: 'Enter a CSS selector.' })
  } else if (value.by === 'role') {
    if (value.role !== 'button' && value.role !== 'link') issues.push({ path: `${at}.role`, message: 'Role must be button or link.' })
    if (!text(value.name, 200)) issues.push({ path: `${at}.name`, message: 'Enter the accessible name.' })
    if (value.exact !== undefined && typeof value.exact !== 'boolean') issues.push({ path: `${at}.exact`, message: 'exact must be true or false.' })
  } else {
    issues.push({ path: `${at}.by`, message: 'Use "css" or "role".' })
  }
}

function optionalSelector(value: unknown, at: string, issues: Issue[]): void {
  if (value !== undefined && !text(value)) issues.push({ path: at, message: 'Enter a CSS selector or leave it out.' })
}

export function ruleIssues(definition: unknown, fixture: URL | null): Issue[] {
  const issues: Issue[] = []
  if (!isObj(definition)) return [{ path: '', message: 'A rule is a JSON object.' }]
  if (definition.protocol !== 1) issues.push({ path: 'protocol', message: 'protocol must be 1.' })
  if (typeof definition.id !== 'string' || !RULE_ID.test(definition.id)) {
    issues.push({ path: 'id', message: 'Use 2 to 40 lower-case letters, digits or hyphens.' })
  }
  if (!text(definition.name, 120)) issues.push({ path: 'name', message: 'Enter a name of at most 120 characters.' })
  // "hosts" names the site a rule is for; it is not a limit on where the browser goes.
  hostList(definition.hosts, 'hosts', issues, fixture)
  // Kept only so older rules still load; neither list limits anything any more.
  if (definition.downloadHosts != null) hostList(definition.downloadHosts, 'downloadHosts', issues, fixture, true)

  const auth = definition.auth
  if (!isObj(auth)) {
    issues.push({ path: 'auth', message: 'auth is required.' })
  } else {
    if (auth.hosts != null) hostList(auth.hosts, 'auth.hosts', issues, fixture, true)
    if (typeof auth.loginUrl !== 'string') {
      issues.push({ path: 'auth.loginUrl', message: 'Enter the sign-in page address.' })
    } else {
      const problem = urlProblem(auth.loginUrl, fixture)
      if (problem) issues.push({ path: 'auth.loginUrl', message: `Sign-in address refused: ${problem}.` })
    }
    if (!text(auth.signedInSelector)) issues.push({ path: 'auth.signedInSelector', message: 'Enter a selector that exists only when signed in.' })
    if (!Array.isArray(auth.loggedOutUrlIncludes) || !auth.loggedOutUrlIncludes.every((v) => text(v, 200))) {
      issues.push({ path: 'auth.loggedOutUrlIncludes', message: 'List address fragments that mean signed out (may be empty).' })
    }
  }

  const listing = definition.listing
  if (!isObj(listing)) {
    issues.push({ path: 'listing', message: 'listing is required.' })
  } else {
    if (!text(listing.itemSelector)) issues.push({ path: 'listing.itemSelector', message: 'Enter the selector for item links.' })
    optionalSelector(listing.collectionSelector, 'listing.collectionSelector', issues)
    optionalSelector(listing.collectionItemSelector, 'listing.collectionItemSelector', issues)
    optionalSelector(listing.collectionNameSelector, 'listing.collectionNameSelector', issues)
    const numbers = listing.collectionNumbers
    if (numbers !== undefined) {
      const fits = (v: unknown): boolean =>
        isObj(v) && text(v.prefix, 200) && v.prefix.startsWith('/') && typeof v.label === 'string' && /^#?[A-Z]{0,3}$/.test(v.label)
      if (!Array.isArray(numbers) || numbers.length === 0 || numbers.length > 20 || !numbers.every(fits)) {
        issues.push({ path: 'listing.collectionNumbers', message: 'List 1 to 20 entries with a "prefix" that starts with / and a "label" of # and up to three capital letters (both optional).' })
      }
    } else if (typeof definition.pathPattern === 'string' && definition.pathPattern.includes('{number}')) {
      issues.push({ path: 'pathPattern', message: '{number} needs listing.collectionNumbers.' })
    }
    const scrolls = listing.maxScrolls
    if (scrolls !== undefined && (typeof scrolls !== 'number' || !Number.isInteger(scrolls) || scrolls < 0 || scrolls > 200)) {
      issues.push({ path: 'listing.maxScrolls', message: 'Use a whole number from 0 to 200.' })
    }
  }

  const item = definition.item
  if (!isObj(item)) {
    issues.push({ path: 'item', message: 'item is required.' })
  } else {
    optionalSelector(item.nameSelector, 'item.nameSelector', issues)
    optionalSelector(item.dateSelector, 'item.dateSelector', issues)
    optionalSelector(item.downloadRows, 'item.downloadRows', issues)
    if (!Array.isArray(item.prepare) || item.prepare.length > 10) {
      issues.push({ path: 'item.prepare', message: 'prepare is a list of at most 10 locators (may be empty).' })
    } else {
      item.prepare.forEach((step, index) => locatorIssues(step, `item.prepare[${index}]`, issues))
    }
    locatorIssues(item.download, 'item.download', issues)
  }

  if (typeof definition.pathPattern !== 'string') {
    issues.push({ path: 'pathPattern', message: 'Enter the folder pattern.' })
  } else {
    for (const message of patternIssues(definition.pathPattern)) issues.push({ path: 'pathPattern', message })
  }
  return issues
}

function limit(value: unknown, at: string, min: number, max: number, issues: Issue[]): void {
  if (typeof value !== 'number' || !Number.isFinite(value) || value < min || value > max) {
    issues.push({ path: at, message: `Use a number from ${min} to ${max}.` })
  }
}

export function taskIssues(task: unknown, fixture: URL | null): Issue[] {
  if (!isObj(task)) return [{ path: '', message: 'A task is a JSON object.' }]
  const issues: Issue[] = []
  if (task.protocol !== 1) issues.push({ path: 'protocol', message: 'protocol must be 1.' })
  if (typeof task.taskId !== 'string' || !TASK_ID.test(task.taskId)) issues.push({ path: 'taskId', message: 'Use 32 lower-case hex characters.' })
  if (task.kind !== 'preview' && task.kind !== 'crawl') issues.push({ path: 'kind', message: 'kind must be preview or crawl.' })
  if (typeof task.profile !== 'string' || !PROFILE_ID.test(task.profile)) issues.push({ path: 'profile', message: 'Use 2 to 40 lower-case letters, digits or hyphens.' })
  for (const issue of ruleIssues(task.rule, fixture)) issues.push({ path: issue.path === '' ? 'rule' : `rule.${issue.path}`, message: issue.message })

  // allowedHosts from older engines is accepted and ignored.
  if (typeof task.startUrl !== 'string') {
    issues.push({ path: 'startUrl', message: 'Enter the start address.' })
  } else {
    const problem = urlProblem(task.startUrl, fixture)
    if (problem) issues.push({ path: 'startUrl', message: `Start address refused: ${problem}.` })
  }
  if (!Array.isArray(task.seenItemIds) || !task.seenItemIds.every((v) => typeof v === 'string')) {
    issues.push({ path: 'seenItemIds', message: 'seenItemIds is a list of item identities.' })
  }
  if (task.itemIds !== undefined && (!Array.isArray(task.itemIds) || !task.itemIds.every((v) => typeof v === 'string' && v.startsWith('/')))) {
    issues.push({ path: 'itemIds', message: 'itemIds is a list of item paths.' })
  }
  if (typeof task.maxItems !== 'number' || !Number.isInteger(task.maxItems) || task.maxItems < 0 || task.maxItems > 10_000) {
    issues.push({ path: 'maxItems', message: 'Use a whole number from 0 to 10000.' })
  }
  const collections = task.maxCollections
  if (collections !== undefined && (typeof collections !== 'number' || !Number.isInteger(collections) || collections < 1 || collections > 1000)) {
    issues.push({ path: 'maxCollections', message: 'Use a whole number from 1 to 1000, or leave it out.' })
  }
  for (const key of ['doneCollectionIds', 'collectionIds'] as const) {
    const list = task[key]
    if (list !== undefined && (!Array.isArray(list) || !list.every((v) => typeof v === 'string' && v.startsWith('/')))) {
      issues.push({ path: key, message: `${key} is a list of collection paths.` })
    }
  }
  const owned = task.ownedCollections
  if (owned !== undefined && (!Array.isArray(owned) || !owned.every((v) => typeof v === 'string' && /^#?[A-Z]{0,3}\d{1,9}$/.test(v)))) {
    issues.push({ path: 'ownedCollections', message: 'ownedCollections is a list of collection numbers.' })
  }
  if (typeof task.runDate !== 'string' || !DATE.test(task.runDate)) issues.push({ path: 'runDate', message: 'Use YYYY-MM-DD.' })
  if (task.issueDate !== undefined && (typeof task.issueDate !== 'string' || !DATE.test(task.issueDate))) {
    issues.push({ path: 'issueDate', message: 'Use YYYY-MM-DD.' })
  }
  if (!isObj(task.limits)) {
    issues.push({ path: 'limits', message: 'limits is required.' })
  } else {
    limit(task.limits.downloadStartMs, 'limits.downloadStartMs', 1000, 300_000, issues)
    limit(task.limits.itemMaxMs, 'limits.itemMaxMs', 1000, 6 * 3_600_000, issues)
    limit(task.limits.maxFileBytes, 'limits.maxFileBytes', 1, 2 ** 40, issues)
    limit(task.limits.itemDelayMs, 'limits.itemDelayMs', 0, 600_000, issues)
    if (task.limits.fileDelayMs !== undefined) limit(task.limits.fileDelayMs, 'limits.fileDelayMs', 0, 600_000, issues)
    if (task.limits.randomDelay !== undefined && typeof task.limits.randomDelay !== 'boolean') {
      issues.push({ path: 'limits.randomDelay', message: 'Use true or false.' })
    }
  }
  return issues
}

export function loginIssues(request: unknown, fixture: URL | null): Issue[] {
  if (!isObj(request)) return [{ path: '', message: 'A login request is a JSON object.' }]
  const issues: Issue[] = []
  if (typeof request.profile !== 'string' || !PROFILE_ID.test(request.profile)) issues.push({ path: 'profile', message: 'Use 2 to 40 lower-case letters, digits or hyphens.' })
  for (const issue of ruleIssues(request.rule, fixture)) issues.push({ path: issue.path === '' ? 'rule' : `rule.${issue.path}`, message: issue.message })
  if (issues.length === 0 && isObj(request.rule)) {
    const problem = typeof request.startUrl === 'string' ? urlProblem(request.startUrl, fixture) : 'missing'
    if (problem) issues.push({ path: 'startUrl', message: `Start address refused: ${problem}.` })
  }
  return issues
}

/** Narrowing helpers used after the issue lists came back empty. */
export function asTask(value: unknown): Task {
  return value as Task
}
export function asLogin(value: unknown): LoginRequest {
  return value as LoginRequest
}
export function asRule(value: unknown): Rule {
  return value as Rule
}

export function describeLocator(locator: Locator): string {
  return locator.by === 'css' ? `css ${locator.selector}` : `${locator.role} "${locator.name}"`
}
