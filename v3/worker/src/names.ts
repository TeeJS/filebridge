// Provider text is never trusted as a path. Every segment is cleaned here, and the
// engine checks the result again before anything reaches a destination.

const FORBIDDEN = /[\u0000-\u001f\u007f-\u009f<>:"/\\|?*]/g
const DEVICE = /^(con|prn|aux|nul|conin\$|conout\$|com[1-9¹²³]|lpt[1-9¹²³])$/i
const RESERVED_PREFIX = '.filebridge3-'
const MAX_SEGMENT = 150

export const PATH_TOKENS = ['site', 'collection', 'item', 'yyyy', 'mm', 'dd'] as const
export type PathToken = (typeof PATH_TOKENS)[number]

function clip(text: string, limit: number): string {
  const points = Array.from(text)
  return points.length <= limit ? text : points.slice(0, limit).join('')
}

/** Turns arbitrary provider text into one portable path segment. Never returns an empty string. */
export function sanitizeSegment(input: string): string {
  let text = input.normalize('NFC').replace(FORBIDDEN, ' ').replace(/\s+/g, ' ').trim()
  text = clip(text, MAX_SEGMENT).replace(/[. ]+$/, '')
  if (text === '') return '_'
  const base = (text.split('.')[0] ?? '').trim()
  if (DEVICE.test(base)) text = `_${text}`
  if (text.toLowerCase().startsWith(RESERVED_PREFIX)) text = `_${text}`
  return text
}

/** Like sanitizeSegment, but keeps a short extension when the name has to be shortened. */
export function sanitizeFilename(input: string): string {
  const cleaned = input.normalize('NFC').replace(FORBIDDEN, ' ').replace(/\s+/g, ' ').trim()
  const dot = cleaned.lastIndexOf('.')
  const extension = dot > 0 && cleaned.length - dot <= 12 ? cleaned.slice(dot) : ''
  if (extension === '' || Array.from(cleaned).length <= MAX_SEGMENT) return sanitizeSegment(cleaned)
  const stem = clip(cleaned.slice(0, dot), MAX_SEGMENT - Array.from(extension).length).replace(/[. ]+$/, '')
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
  /** YYYY-MM-DD */
  date: string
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
