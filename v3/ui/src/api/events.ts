// Server-sent events over an authenticated fetch stream (no token in the URL).
// The stream only says "something changed"; callers refetch from the server.
import { apiUrl, authHeaders } from './client'

export interface ChangeEvent {
  kind: string
  id?: string
}

export interface EventHandlers {
  onOpen: () => void
  onClose: () => void
  onChange: (event: ChangeEvent) => void
  onUnauthorized: () => void
}

function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const onAbort = (): void => {
      clearTimeout(timer)
      resolve()
    }
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    if (signal.aborted) onAbort()
    else signal.addEventListener('abort', onAbort, { once: true })
  })
}

function parseChange(data: string): ChangeEvent | null {
  try {
    const value: unknown = JSON.parse(data)
    if (typeof value !== 'object' || value === null) return null
    const record = value as { kind?: unknown; id?: unknown }
    if (typeof record.kind !== 'string') return null
    return typeof record.id === 'string' ? { kind: record.kind, id: record.id } : { kind: record.kind }
  } catch {
    return null
  }
}

async function readStream(body: ReadableStream<Uint8Array>, onChange: (event: ChangeEvent) => void): Promise<void> {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  let eventName = 'message'
  let dataLines: string[] = []

  for (;;) {
    const { done, value } = await reader.read()
    if (done) return
    buffer += decoder.decode(value, { stream: true })
    const lines = buffer.split(/\r?\n/)
    buffer = lines.pop() ?? ''
    for (const line of lines) {
      if (line === '') {
        if (eventName === 'changed' && dataLines.length > 0) {
          const change = parseChange(dataLines.join('\n'))
          if (change) onChange(change)
        }
        eventName = 'message'
        dataLines = []
      } else if (line.startsWith(':')) {
        // Heartbeat comment.
      } else if (line.startsWith('event:')) {
        eventName = line.slice(6).trim()
      } else if (line.startsWith('data:')) {
        dataLines.push(line.slice(5).replace(/^ /, ''))
      }
    }
  }
}

/** Starts the stream and keeps reconnecting. Returns a function that stops it. */
export function startEvents(handlers: EventHandlers): () => void {
  const controller = new AbortController()
  const signal = controller.signal

  async function loop(): Promise<void> {
    let delay = 1000
    while (!signal.aborted) {
      try {
        const response = await fetch(apiUrl('/events'), {
          headers: { Accept: 'text/event-stream', ...authHeaders() },
          cache: 'no-store',
          credentials: 'same-origin',
          signal,
        })
        if (signal.aborted) return
        if (response.status === 401) {
          handlers.onUnauthorized()
          return
        }
        if (!response.ok || !response.body) throw new Error('event stream unavailable')
        delay = 1000
        handlers.onOpen()
        await readStream(response.body, handlers.onChange)
      } catch {
        // Fall through to reconnect.
      }
      if (signal.aborted) return
      handlers.onClose()
      await sleep(delay, signal)
      delay = Math.min(delay * 2, 30000)
    }
  }

  void loop()
  return () => controller.abort()
}
