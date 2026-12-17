// Operator configuration. Paths, the token and fixture mode come only from the
// environment; nothing here can be chosen by a task or a rule.
import { readFileSync } from 'node:fs'
import path from 'node:path'

export interface Config {
  host: string
  port: number
  token: string
  profileDir: string
  stagingDir: string
  /** The one local origin tasks may use in fixture mode; null in normal operation. */
  fixtureOrigin: URL | null
  headless: boolean
  /** X display and local RFB port used for interactive sign-in. */
  display: string
  vncPort: number
  /** A finished task's spool is removed after this long; 0 keeps it until the engine deletes it. */
  spoolTtlMs: number
  /** Total spool size above which the oldest finished spools are removed and new tasks refused; 0 is no limit. */
  spoolMaxBytes: number
  /** Free space on the spool's file system that downloads never use. */
  spoolReserveBytes: number
  /** Room required before a file is started; 0 picks the smaller of 64 MiB and an eighth of the limit. */
  spoolFloorBytes: number
  /** How long a list that is being scrolled gets to show more. */
  listPatienceMs: number
}

function wholeNumber(env: Env, name: string, fallback: number): number {
  const raw = env[name]
  if (raw === undefined || raw === '') return fallback
  const value = Number(raw)
  if (!Number.isSafeInteger(value) || value < 0) throw new Error(`${name} must be a whole number of 0 or more`)
  return value
}

type Env = Record<string, string | undefined>

function isLoopback(host: string): boolean {
  return host === '127.0.0.1' || host === '::1' || host === 'localhost'
}

function requireDir(env: Env, name: string): string {
  const value = env[name]
  if (!value || !path.isAbsolute(value)) throw new Error(`${name} must be an absolute path`)
  return path.resolve(value)
}

export function loadConfig(env: Env = process.env): Config {
  const tokenFile = env.FILEBRIDGE_WORKER_TOKEN_FILE
  if (!tokenFile) throw new Error('FILEBRIDGE_WORKER_TOKEN_FILE is required; the worker has no default token')
  const token = readFileSync(tokenFile, 'utf8').trim()
  if (token.length < 32) throw new Error('the worker token must be at least 32 characters')

  const host = env.FILEBRIDGE_WORKER_HOST ?? '127.0.0.1'
  const port = Number(env.FILEBRIDGE_WORKER_PORT ?? '17332')
  if (!Number.isInteger(port) || port < 0 || port > 65535) throw new Error('FILEBRIDGE_WORKER_PORT is not a valid port')

  let fixtureOrigin: URL | null = null
  const fixture = env.FILEBRIDGE_WORKER_FIXTURE_ORIGIN
  if (fixture) {
    fixtureOrigin = new URL(fixture)
    if (fixtureOrigin.protocol !== 'http:' || fixtureOrigin.hostname !== '127.0.0.1' || fixtureOrigin.port === '') {
      throw new Error('the fixture origin must be http://127.0.0.1:<port>')
    }
    if (fixtureOrigin.pathname !== '/' || fixtureOrigin.search !== '' || fixtureOrigin.hash !== '') {
      throw new Error('the fixture origin must not have a path')
    }
    if (!isLoopback(host)) throw new Error('fixture mode requires a loopback bind address')
  }

  const vncPort = Number(env.FILEBRIDGE_WORKER_VNC_PORT ?? '5901')
  if (!Number.isInteger(vncPort) || vncPort < 1 || vncPort > 65535) throw new Error('FILEBRIDGE_WORKER_VNC_PORT is not a valid port')

  return {
    host,
    port,
    token,
    profileDir: requireDir(env, 'FILEBRIDGE_PROFILE_DIR'),
    stagingDir: requireDir(env, 'FILEBRIDGE_STAGING_DIR'),
    fixtureOrigin,
    headless: env.FILEBRIDGE_WORKER_HEADED !== '1',
    display: env.FILEBRIDGE_WORKER_DISPLAY ?? ':99',
    vncPort,
    spoolTtlMs: wholeNumber(env, 'FILEBRIDGE_WORKER_SPOOL_TTL_HOURS', 72) * 3_600_000,
    spoolMaxBytes: wholeNumber(env, 'FILEBRIDGE_WORKER_SPOOL_MAX_BYTES', 50 * 1024 ** 3),
    spoolReserveBytes: wholeNumber(env, 'FILEBRIDGE_WORKER_SPOOL_RESERVE_BYTES', 2 * 1024 ** 3),
    spoolFloorBytes: wholeNumber(env, 'FILEBRIDGE_WORKER_SPOOL_FLOOR_BYTES', 0),
    listPatienceMs: 6000,
  }
}
