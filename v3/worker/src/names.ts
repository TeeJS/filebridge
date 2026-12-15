// Provider text is never trusted as a path. Every segment is cleaned here, and the
// engine checks the result again before anything reaches a destination.

const FORBIDDEN = /[\u0000-\u001f\u007f-\u009f<>:"/\\|?*]/g
const DEVICE = /^(con|prn|aux|nul|conin\$|conout\$|com[1-9¹²³]|lpt[1-9¹²³])$/i
const RESERVED_PREFIX = '.filebridge3-'
const MAX_SEGMENT = 150

export const PATH_TOKENS = ['site', 'collection', 'item', 'number', 'yyyy', 'mm', 'dd'] as const
export type PathToken = (typeof PATH_TOKENS)[number]

function clip(text: string, limit: number, byteLimit = 240): string {
  const points = Array.from(text)
  let result = points.slice(0, limit).join('')
  while (Buffer.byteLength(result, 'utf8') > byteLimit) result = Array.from(result).slice(0, -1).join('')
  return result
}

/** Turns arbitrary provider text into one portable path segment. Never returns an empty string. */
export function sanitizeSegment(input: string): string {
  let text = input.normalize('NFC').replace(FORBIDDEN, ' ').replace(/\s+/g, ' ').trim()
  text = clip(text, MAX_SEGMENT).replace(/[. ]+$/, '')
  if (text === '') return '_'
  const base = (text.split('.')[0] ?? '').trim()
  if (DEVICE.test(base) || text.toLowerCase().startsWith(RESERVED_PREFIX)) text = `_${clip(text, MAX_SEGMENT - 1, 239).replace(/[. ]+$/, '')}`
  if (/\.~fsync-(old|dl)$/i.test(text)) text = clip(text, MAX_SEGMENT - 1, 239) + '_'
  return text
}

/** Like sanitizeSegment, but keeps a short extension when the name has to be shortened. */
export function sanitizeFilename(input: string): string {
  const cleaned = input.normalize('NFC').replace(FORBIDDEN, ' ').replace(/\s+/g, ' ').trim()
  const dot = cleaned.lastIndexOf('.')
  const extension = dot > 0 && cleaned.length - dot <= 12 ? cleaned.slice(dot) : ''
  if (extension === '' || (Array.from(cleaned).length <= MAX_SEGMENT && Buffer.byteLength(cleaned, 'utf8') <= 240)) return sanitizeSegment(cleaned)
  const stem = clip(sanitizeSegment(cleaned.slice(0, dot)), MAX_SEGMENT - Array.from(extension).length, 240 - Buffer.byteLength(extension, 'utf8')).replace(/[. ]+$/, '')
  return sanitizeSegment((stem === '' ? '_' : stem) + extension)
}

/** Two names that differ only by case or Unicode form are the same file on common destinations. */
export function filenameKey(name: string): string {
  return name.normalize('NFC').toLowerCase()
}

/** True when a segment is safe exactly as written (used for the fixed text of a path pattern). */
export function isSafeSegment(segment: string): boolean {
  return segment !== '' && segment !== '.' && segment !== '..' && sanitizeSegment(segment) === segment
}

export function patternIssues(pattern: string): string[] {
  const issues: string[] = []
  if (pattern === '' || pattern.startsWith('/') || pattern.includes('\\')) {
    issues.push('Use a relative pattern with forward slashes.')
    return issues
  }
  for (const match of pattern.matchAll(/\{([^{}]*)\}/g)) {
    const token = match[1] ?? ''
    if (!(PATH_TOKENS as readonly string[]).includes(token)) issues.push(`Unknown placeholder {${token}}.`)
  }
  const bare = pattern.replace(/\{[^{}]*\}/g, 'x')
  if (/[{}]/.test(bare)) issues.push('Unbalanced braces.')
  for (const segment of bare.split('/')) {
    if (!isSafeSegment(segment)) issues.push(`Unsafe path segment "${segment}".`)
  }
  return issues
}

export interface PathValues {
  site: string
  collection: string
  item: string
  /** The collection's number, such as 394 or E11; see collectionNumber. */
  number?: string
  /** YYYY-MM-DD */
  date: string
}

export interface CollectionNumber {
  /** The start of a collection's path, up to its number: "/drops/extra-drop-". */
  prefix: string
  /** What goes before the number, to tell kinds of collections apart: "#" or "E". */
  label: string
}

/**
 * Reads a collection's number from its path, as label and digits without leading zeros:
 * "/drops/extra-drop-11-the-song" is E11. Empty when no prefix fits. The engine works it
 * out again in the same way.
 */
export function collectionNumber(numbers: CollectionNumber[] | undefined, collectionId: string): string {
  for (const { prefix, label } of numbers ?? []) {
    if (!collectionId.startsWith(prefix)) continue
    const digits = /^\d{1,9}/.exec(collectionId.slice(prefix.length))?.[0]
    if (digits !== undefined) return label + String(Number(digits))
  }
  return ''
}

/**
 * Fills a path pattern. Provider-supplied values are sanitized per placeholder, so a
 * value can never add a separator or climb out of the folder. A segment that consists
 * only of an empty {collection} is dropped.
 */
export function resolveFolder(pattern: string, values: PathValues): string {
  const problems = patternIssues(pattern)
  if (problems.length > 0) throw new Error(problems.join(' '))
  const dateMatch = /^(\d{4})-(\d{2})-(\d{2})$/.exec(values.date)
  if (!dateMatch) throw new Error('The run date must be YYYY-MM-DD.')
  const replacements: Record<PathToken, string> = {
    site: sanitizeSegment(values.site),
    collection: values.collection.trim() === '' ? '' : sanitizeSegment(values.collection),
    item: sanitizeSegment(values.item),
    number: values.number ?? '',
    yyyy: dateMatch[1] ?? '',
    mm: dateMatch[2] ?? '',
    dd: dateMatch[3] ?? '',
  }
  const segments: string[] = []
  for (const raw of pattern.split('/')) {
    const filled = raw.replace(/\{([a-z]+)\}/g, (_whole, token: string) => replacements[token as PathToken] ?? '')
    if (filled.trim() === '' && raw.includes('{collection}')) continue
    const segment = sanitizeSegment(filled)
    if (!isSafeSegment(segment)) throw new Error('The resolved folder is not a safe path.')
    segments.push(segment)
  }
  if (segments.length === 0) throw new Error('The resolved folder is empty.')
  return segments.join('/')
}

const MONTH_NAMES = ['january', 'february', 'march', 'april', 'may', 'june', 'july', 'august', 'september', 'october', 'november', 'december']

function validDate(year: number, month: number, day: number): string | null {
  if (year < 2000 || year > 2100 || month < 1 || month > 12 || day < 1) return null
  const days = new Date(Date.UTC(year, month, 0)).getUTCDate()
  if (day > days) return null
  return `${String(year).padStart(4, '0')}-${String(month).padStart(2, '0')}-${String(day).padStart(2, '0')}`
}

/**
 * Reads an issue date from site text or a datetime attribute. Accepts YYYY-MM-DD,
 * YYYY-MM and English month names with a four-digit year ("December 2026",
 * "Dec 5, 2026", "5 December 2026"). A month with no day means the first.
 * Returns null for anything else, including ambiguous numeric dates such as 5/12/2026.
 */
export function parseIssueDate(raw: string): string | null {
  const text = raw.replace(/\s+/g, ' ').trim().slice(0, 200)
  const iso = /(?<!\d)(\d{4})-(\d{2})(?:-(\d{2}))?(?!\d)/.exec(text)
  if (iso) return validDate(Number(iso[1]), Number(iso[2]), iso[3] === undefined ? 1 : Number(iso[3]))
  const named = /(?:(?<!\d)(\d{1,2})(?:st|nd|rd|th)?\s+)?(?<![A-Za-z])([A-Za-z]{3,9})\.?(?:\s+(\d{1,2})(?:st|nd|rd|th)?)?,?\s+(\d{4})(?!\d)/.exec(text)
  if (!named) return null
  const word = (named[2] ?? '').toLowerCase()
  const month = MONTH_NAMES.findIndex((name) => name.startsWith(word))
  if (month < 0) return null
  const day = named[1] ?? named[3]
  return validDate(Number(named[4]), month + 1, day === undefined ? 1 : Number(day))
}
