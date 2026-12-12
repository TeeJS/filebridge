// Host allow-listing and address checks. The browser only ever gets addresses this
// module has resolved and found public; every other name fails to resolve.
import { lookup } from 'node:dns/promises'
import { BlockList, isIP } from 'node:net'

const internal = new BlockList()
for (const [prefix, bits] of [
  ['0.0.0.0', 8],
  ['10.0.0.0', 8],
  ['100.64.0.0', 10],
  ['127.0.0.0', 8],
  ['169.254.0.0', 16],
  ['172.16.0.0', 12],
  ['192.0.0.0', 24],
  ['192.0.2.0', 24],
  ['192.168.0.0', 16],
  ['198.18.0.0', 15],
  ['198.51.100.0', 24],
  ['203.0.113.0', 24],
  ['224.0.0.0', 3],
] as const) {
  internal.addSubnet(prefix, bits, 'ipv4')
}
for (const [prefix, bits] of [
  ['::', 127],
  ['::ffff:0:0', 96],
  ['64:ff9b::', 96],
  ['100::', 64],
  ['2001:db8::', 32],
  ['fc00::', 7],
  ['fe80::', 10],
  ['ff00::', 8],
] as const) {
  internal.addSubnet(prefix, bits, 'ipv6')
}

export function isPublicAddress(address: string): boolean {
  const family = isIP(address)
  if (family === 4) return !internal.check(address, 'ipv4')
  if (family === 6) return !internal.check(address, 'ipv6')
  return false
}

const HOSTNAME = /^(?=.{1,253}$)([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$/

/** An exact, lower-case DNS name: no scheme, port, wildcard, path or bare IP address. */
export function isHostname(value: string): boolean {
  return HOSTNAME.test(value) && isIP(value) === 0
}

export function hostAllowed(host: string, allowed: readonly string[]): boolean {
  const wanted = host.toLowerCase()
  return allowed.some((entry) => entry.toLowerCase() === wanted)
}

/**
 * Returns null when the URL may be used, otherwise the reason. Normal mode accepts only
 * HTTPS on the default port to an allow-listed host, with no embedded credentials.
 * Fixture mode additionally accepts the one configured local origin, and nothing else local.
 */
export function urlProblem(raw: string, allowed: readonly string[], fixture: URL | null): string | null {
  let url: URL
  try {
    url = new URL(raw)
  } catch {
    return 'not a valid URL'
  }
  if (url.username !== '' || url.password !== '') return 'URL contains credentials'
  if (fixture && url.origin === fixture.origin) return null
  if (url.protocol !== 'https:') return 'only HTTPS is allowed'
  if (url.port !== '') return 'custom ports are not allowed'
  if (!isHostname(url.hostname)) return 'host is not a plain DNS name'
  if (!hostAllowed(url.hostname, allowed)) return 'host is not on the allow-list'
  return null
}

export type Pins = Map<string, string>

/**
 * Resolves each allowed host once and refuses the whole set if any answer is not a
 * public address. In fixture mode the only acceptable host is the fixture's own.
 */
export async function pinHosts(hosts: readonly string[], fixture: URL | null): Promise<Pins> {
  const pins: Pins = new Map()
  const unique = [...new Set(hosts.map((h) => h.toLowerCase()))]
  if (fixture) {
    for (const host of unique) {
      if (host !== fixture.hostname) throw new Error('fixture mode permits only the fixture host')
    }
    return pins
  }
  for (const host of unique) {
    if (!isHostname(host)) throw new Error('allow-list entry is not a plain DNS name')
    const answers = await lookup(host, { all: true })
    if (answers.length === 0) throw new Error('an allowed host did not resolve')
    if (!answers.every((answer) => isPublicAddress(answer.address))) {
      throw new Error('an allowed host resolves to a non-public address')
    }
    const chosen = answers.find((answer) => answer.family === 4) ?? answers[0]
    if (!chosen) throw new Error('an allowed host did not resolve')
    pins.set(host, chosen.address)
  }
  return pins
}

/** Chromium --host-resolver-rules value: pinned hosts first, then everything else unresolvable. */
export function resolverRules(pins: Pins, fixture: URL | null): string {
  const rules: string[] = []
  for (const [host, address] of pins) {
    rules.push(`MAP ${host} ${isIP(address) === 6 ? `[${address}]` : address}`)
  }
  if (fixture) rules.push(`EXCLUDE ${fixture.hostname}`)
  rules.push('MAP * ~NOTFOUND')
  return rules.join(', ')
}
