// Address checks. The browser may go anywhere public; it may never reach a private
// or local network address (the server, the LAN, other containers).
import { lookup } from 'node:dns/promises'
import { isIP } from 'node:net'

// Address ranges are matched here on parsed bytes rather than with net.BlockList,
// whose IPv6 subnet matching rejected ordinary public addresses in testing.
const DENIED_V4: readonly (readonly [string, number])[] = [
  ['0.0.0.0', 8],
  ['10.0.0.0', 8],
  ['100.64.0.0', 10],
  ['127.0.0.0', 8],
  ['169.254.0.0', 16],
  ['172.16.0.0', 12],
  ['192.0.0.0', 24],
  ['192.0.2.0', 24],
  ['192.88.99.0', 24],
  ['192.168.0.0', 16],
  ['198.18.0.0', 15],
  ['198.51.100.0', 24],
  ['203.0.113.0', 24],
  ['224.0.0.0', 3],
]
// Public IPv6 is 2000::/3 only; these are the special ranges inside it.
const DENIED_V6: readonly (readonly [string, number])[] = [
  ['2001::', 32], // Teredo
  ['2001:db8::', 32], // documentation
  ['2002::', 16], // 6to4, can embed a private IPv4 target
  ['3fff::', 20], // documentation
]

function bytesV4(address: string): number[] | null {
  const parts = address.split('.')
  if (parts.length !== 4) return null
  const bytes = parts.map((part) => (/^\d{1,3}$/.test(part) ? Number(part) : -1))
  return bytes.every((byte) => byte >= 0 && byte <= 255) ? bytes : null
}

function bytesV6(address: string): number[] | null {
  let text = address
  const tail: number[] = []
  // A dotted IPv4 ending, as in ::ffff:10.0.0.1.
  if (text.includes('.')) {
    const cut = text.lastIndexOf(':')
    const v4 = bytesV4(text.slice(cut + 1))
    if (cut < 0 || !v4) return null
    tail.push(...v4)
    text = text.slice(0, cut)
    if (text.endsWith(':')) text += ':'
  }
  const wanted = (16 - tail.length) / 2
  const halves = text.split('::')
  if (halves.length > 2) return null
  const groups = (part: string): string[] => (part === '' ? [] : part.split(':'))
  const head = groups(halves[0] ?? '')
  const rest = halves.length === 2 ? groups(halves[1] ?? '') : []
  const missing = wanted - head.length - rest.length
  if (halves.length === 2 ? missing < 1 : missing !== 0) return null
  const all = [...head, ...Array<string>(halves.length === 2 ? missing : 0).fill('0'), ...rest]
  const bytes: number[] = []
  for (const group of all) {
    if (!/^[0-9a-fA-F]{1,4}$/.test(group)) return null
    const value = parseInt(group, 16)
    bytes.push(value >> 8, value & 0xff)
  }
  return [...bytes, ...tail]
}

function inPrefix(bytes: readonly number[], prefix: readonly number[], bits: number): boolean {
  for (let index = 0; index < bits; index += 1) {
    const mask = 0x80 >> (index % 8)
    const at = index >> 3
    if (((bytes[at] ?? 0) & mask) !== ((prefix[at] ?? 0) & mask)) return false
  }
  return true
}

export function isPublicAddress(address: string): boolean {
  const family = isIP(address)
  if (family === 4) {
    const bytes = bytesV4(address)
    if (!bytes) return false
    return !DENIED_V4.some(([prefix, bits]) => inPrefix(bytes, bytesV4(prefix) ?? [], bits))
  }
  if (family === 6) {
    // No zone identifiers, and nothing outside global unicast: that excludes loopback,
    // unspecified, IPv4-mapped and IPv4-compatible, NAT64, discard, unique-local,
    // link-local, site-local and multicast in one test.
    if (address.includes('%')) return false
    const bytes = bytesV6(address)
    if (!bytes || bytes.length !== 16) return false
    if (!inPrefix(bytes, [0x20], 3)) return false
    return !DENIED_V6.some(([prefix, bits]) => inPrefix(bytes, bytesV6(prefix) ?? [], bits))
  }
  return false
}

const HOSTNAME = /^(?=.{1,253}$)([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$/

/** An exact, lower-case DNS name: no scheme, port, wildcard, path or bare IP address. */
export function isHostname(value: string): boolean {
  return HOSTNAME.test(value) && isIP(value) === 0
}

/**
 * Returns null when the address may be opened, otherwise the reason. Any public web
 * address is fine (http or https, any port); there are no host lists. What is refused:
 * other schemes, embedded passwords, and an IP address on a private or local network.
 * A host name is checked against the network by localTarget when it is requested.
 */
export function urlProblem(raw: string, fixture: URL | null): string | null {
  let url: URL
  try {
    url = new URL(raw)
  } catch {
    return 'not a valid URL'
  }
  if (url.username !== '' || url.password !== '') return 'URL contains credentials'
  if (fixture && url.origin === fixture.origin) return null
  if (url.protocol !== 'https:' && url.protocol !== 'http:') return 'only web addresses are allowed'
  const host = url.hostname.replace(/^\[|\]$/g, '')
  if (host === '') return 'no host'
  if (isIP(host) !== 0 && !isPublicAddress(host)) return 'a local network address'
  return null
}

export type Resolve = (host: string) => Promise<{ address: string; family: number }[]>

const systemResolve: Resolve = (host) => lookup(host, { all: true })

/**
 * True when the address points into a private or local network: the server itself,
 * the LAN, other containers. That is the one network rule; everything public is
 * allowed. A name that does not resolve is left to the browser, which will fail on it.
 * `cache` holds answers per host for one browser session.
 */
export async function localTarget(
  raw: string,
  fixture: URL | null,
  cache: Map<string, Promise<boolean>> = new Map(),
  resolve: Resolve = systemResolve,
): Promise<boolean> {
  if (urlProblem(raw, fixture) !== null) return true
  const url = new URL(raw)
  if (fixture && url.origin === fixture.origin) return false
  const host = url.hostname.replace(/^\[|\]$/g, '').toLowerCase()
  if (isIP(host) !== 0) return !isPublicAddress(host)
  let answer = cache.get(host)
  if (!answer) {
    answer = resolve(host).then(
      (answers) => answers.some((entry) => !isPublicAddress(entry.address)),
      () => false,
    )
    cache.set(host, answer)
  }
  return answer
}
