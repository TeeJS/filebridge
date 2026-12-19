// A local stand-in for a subscription site, used only by tests in fixture mode.
// It is not the real provider and proves nothing about it.
import { createServer } from 'node:http'
import type { IncomingMessage, Server, ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'

export interface FixtureSite {
  origin: string
  server: Server
  /** Paths requested so far, for assertions. */
  hits: string[]
  close: () => Promise<void>
}

interface FileSpec {
  name: string
  body: string
  type?: string
  status?: number
  delayMs?: number
  /** Serve the file from another host name to exercise the download allow-list. */
  offHost?: boolean
  /** The page builds the file itself, as a site does that zips photos in the browser. */
  inPage?: boolean
  /** The button shows this pop-up box and starts no download, as a site does for a missing file. */
  alertText?: string
  /** The button shows this notice on the page for a moment and starts no download. */
  toastText?: string
}

const ITEMS: Record<string, { title: string; issued?: string; files: FileSpec[] }> = {
  alpha: { title: 'Alpha: Ring/Set', issued: 'March 2026', files: [{ name: 'alpha-1.zip', body: 'ALPHA-ONE' }, { name: 'alpha-2.zip', body: 'ALPHA-TWO' }] },
  beta: { title: 'Beta', files: [{ name: 'beta.zip', body: 'BETA' }] },
  dup: { title: 'Duplicate names', files: [{ name: 'same.zip', body: 'FIRST' }, { name: 'SAME.zip', body: 'SECOND' }] },
  html: { title: 'Login page as file', files: [{ name: 'model.zip', body: '<!DOCTYPE html><html><body>Please sign in</body></html>', type: 'text/html' }] },
  broken: { title: 'Broken', files: [{ name: 'broken.zip', body: 'nope', status: 500 }] },
  slow: { title: 'Slow', files: [{ name: 'slow.zip', body: 'S'.repeat(64), delayMs: 60_000 }] },
  big: { title: 'Big', files: [{ name: 'big.bin', body: 'B'.repeat(200_000) }] },
  inpage: { title: 'In page', files: [{ name: 'model.zip', body: 'MODEL' }, { name: 'photos.zip', body: 'PHOTOS', inPage: true }] },
  nofile: { title: 'No file', files: [{ name: 'gone.zip', body: '', alertText: 'File not found.' }] },
  paused: { title: 'Paused', files: [{ name: 'later.zip', body: '', toastText: 'We temporarily paused downloads. You can download again from 1:33 PM.' }] },
  offhost: { title: 'Off host', files: [{ name: 'off.zip', body: 'OFF', offHost: true }] },
}

/** Groups of items, newest first, as on a site that releases them in drops. */
const DROPS: [string, string[]][] = [
  ['drop-3', ['beta']],
  ['drop-2', ['alpha', 'big']],
  ['drop-1', ['slow']],
]

function page(title: string, body: string): string {
  return `<!doctype html><html><head><meta charset="utf-8"><title>${title}</title></head><body>${body}</body></html>`
}

function signedIn(req: IncomingMessage): boolean {
  return (req.headers.cookie ?? '').split(';').some((part) => part.trim() === 'session=ok')
}

function send(res: ServerResponse, status: number, type: string, body: string, headers: Record<string, string> = {}): void {
  res.writeHead(status, { 'Content-Type': type, ...headers })
  res.end(body)
}

export async function startFixtureSite(order: string[] = Object.keys(ITEMS)): Promise<FixtureSite> {
  const hits: string[] = []
  let port = 0

  const server = createServer((req, res) => {
    const url = new URL(req.url ?? '/', 'http://127.0.0.1')
    hits.push(url.pathname)

    if (url.pathname === '/login') {
      // "?auto=1" stands in for a person completing the sign-in form.
      if (url.searchParams.get('auto') === '1') {
        send(res, 302, 'text/plain', '', { 'Set-Cookie': 'session=ok; Path=/; Max-Age=86400; HttpOnly', Location: '/projects' })
        return
      }
      send(res, 200, 'text/html', page('Sign in', '<h1>Sign in</h1>'))
      return
    }
    if (url.pathname === '/logout') {
      send(res, 302, 'text/plain', '', { 'Set-Cookie': 'session=; Path=/; Max-Age=0', Location: '/login' })
      return
    }
    if (!signedIn(req)) {
      send(res, 302, 'text/plain', '', { Location: '/login' })
      return
    }
    if (url.pathname === '/projects') {
      // Items appear after a delay, as on a script-rendered listing.
      const links = order.map((id) => `<a class="item" href="/projects/${id}">${ITEMS[id]?.title ?? id}</a>`).join('')
      const script = `<script>setTimeout(function(){document.getElementById('list').innerHTML=${JSON.stringify(links)}},300)</script>`
      send(res, 200, 'text/html', page('Projects', `<div id="account">member</div><div id="list"></div><a class="item" href="http://localhost:${port}/projects/elsewhere">other origin</a>${script}`))
      return
    }
    if (url.pathname === '/empty') {
      send(res, 200, 'text/html', page('Projects', '<div id="account">member</div><div id="list"></div>'))
      return
    }
    if (url.pathname === '/drops') {
      const links = DROPS.map(([id]) => `<a class="drop" href="/drops/${id}">Open</a>`).join('')
      send(res, 200, 'text/html', page('Drops', `<div id="account">member</div>${links}`))
      return
    }
    if (url.pathname === '/slow-drops') {
      // Shows the newest only; the rest comes some seconds after the first scroll.
      const [first, ...rest] = DROPS.map(([id]) => `<a class="drop" href="/drops/${id}">Open</a>`)
      const more = `addEventListener('scroll',()=>setTimeout(()=>{document.getElementById('more').innerHTML=${JSON.stringify(rest.join('')).replaceAll('<', '\\u003c')}},3500),{once:true})`
      send(res, 200, 'text/html', page('Drops', `<div id="account">member</div>${first}<div id="more"></div><div style="height:9000px"></div><script>${more}</script>`))
      return
    }
    const drop = DROPS.find(([id]) => url.pathname === `/drops/${id}`)
    if (drop) {
      const links = drop[1].map((id) => `<a class="item" href="/projects/${id}">${id}</a>`).join('')
      const late = JSON.stringify(`<h1>Theme of ${drop[0]}</h1>${links}`)
      send(res, 200, 'text/html', page(drop[0], `<div id="account">member</div><header><a class="item" href="/projects/old">A notice</a></header><main></main><script>setTimeout(() => { document.querySelector('main').innerHTML = ${late.replaceAll('<', '\\u003c')} }, 400)</script>`))
      return
    }
    const item = /^\/projects\/([a-z]+)$/.exec(url.pathname)
    if (item) {
      const spec = ITEMS[item[1] ?? '']
      if (!spec) {
        send(res, 404, 'text/html', page('Missing', '<div id="account">member</div>'))
        return
      }
      const rows = spec.files
        .map((file, index) => {
          if (file.inPage) {
            // In an inline handler a bare "URL" is document.URL, the address of the page.
            const build = `const a=document.createElement('a');a.href=window.URL.createObjectURL(new Blob(['${file.body}']));a.download='${file.name}';a.click();return false`
            return `<div class="file-row"><span>${file.name}</span><a href="#" onclick="${build}">Download</a></div>`
          }
          if (file.toastText) {
            const show = `const d=document.createElement('div');d.textContent='${file.toastText}';document.body.appendChild(d);setTimeout(function(){d.remove()},1200);return false`
            return `<div class="file-row"><span>${file.name}</span><a href="#" onclick="${show}">Download</a></div>`
          }
          if (file.alertText) {
            return `<div class="file-row"><span>${file.name}</span><a href="#" onclick="alert('${file.alertText}');return false">Download</a></div>`
          }
          const host = file.offHost ? `http://localhost:${port}` : ''
          return `<div class="file-row"><span>${file.name}</span><a href="${host}/files/${item[1]}/${index}">Download</a></div>`
        })
        .join('')
      // Rows stay hidden until the prepare step is clicked.
      const script = `<script>document.getElementById('show').addEventListener('click',function(){document.getElementById('files').hidden=false})</script>`
      send(res, 200, 'text/html', page(spec.title, `<div id="account">member</div><h1 class="title">${spec.title}</h1>${spec.issued ? `<time class="issued">${spec.issued}</time>` : ''}<button id="show">Show files</button><div id="files" hidden>${rows}</div>${script}`))
      return
    }
    const file = /^\/files\/([a-z]+)\/(\d+)$/.exec(url.pathname)
    if (file) {
      const spec = ITEMS[file[1] ?? '']?.files[Number(file[2])]
      if (!spec) {
        send(res, 404, 'text/plain', 'missing')
        return
      }
      if (spec.status && spec.status >= 400) {
        send(res, spec.status, 'text/plain', 'server error')
        return
      }
      res.writeHead(200, {
        'Content-Type': spec.type ?? 'application/zip',
        'Content-Disposition': `attachment; filename="${spec.name}"`,
      })
      if (spec.delayMs) {
        // Start the download, then stall, so cancellation and timeouts can be tested.
        res.write(spec.body.slice(0, 8))
        const timer = setTimeout(() => res.end(spec.body.slice(8)), spec.delayMs)
        res.on('close', () => clearTimeout(timer))
        return
      }
      res.end(spec.body)
      return
    }
    send(res, 404, 'text/plain', 'not found')
  })

  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  port = (server.address() as AddressInfo).port
  return {
    origin: `http://127.0.0.1:${port}`,
    server,
    hits,
    close: () =>
      new Promise<void>((resolve) => {
        server.closeAllConnections()
        server.close(() => resolve())
      }),
  }
}
