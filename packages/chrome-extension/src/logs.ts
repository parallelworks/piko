import { siteOf } from './blocking'

interface ConsoleEntry {
  level: string
  text: string
}

interface NetworkEntry {
  id: string
  loaderId?: string | undefined
  method: string
  url: string
  type: string
  status?: number
  failed?: string
}

/** What a tab's page logged and loaded since it last moved to another site. */
interface TabLog {
  site: string | undefined
  console: ConsoleEntry[]
  network: NetworkEntry[]
  requests: Map<string, NetworkEntry>
}

export interface ConsoleQuery {
  pattern?: string | undefined
  onlyErrors?: boolean
  clear?: boolean
  limit?: number
}

export interface NetworkQuery {
  urlPattern?: string | undefined
  clear?: boolean
  limit?: number
}

const maxEntries = 500
const maxTextChars = 2_000
const maxUrlChars = 1_000
const defaultLimit = 100

// Names of query values that often carry a credential. Others that match
// are hidden too, which is the safe side.
const secretName =
  /token|key|secret|passw|pwd|code|sig|auth|session|credential/i

/**
 * A URL without its user name, password, fragment, or the values of query
 * parameters that look like credentials.
 */
export function redactUrl(raw: string): string {
  let url: URL
  try {
    url = new URL(raw)
  } catch {
    return clip(raw, maxUrlChars)
  }
  url.username = ''
  url.password = ''
  url.hash = ''
  for (const name of new Set(url.searchParams.keys())) {
    if (secretName.test(name)) {
      url.searchParams.set(name, 'REDACTED')
    }
  }
  return clip(url.href, maxUrlChars)
}

function clip(text: string, max: number): string {
  return text.length > max ? `${text.slice(0, max)}…` : text
}

interface RemoteObject {
  type?: string
  value?: unknown
  unserializableValue?: string
  description?: string
}

function remoteText(o: RemoteObject): string {
  if (o.value !== undefined) {
    return typeof o.value === 'string' ? o.value : JSON.stringify(o.value)
  }
  return o.unserializableValue ?? o.description ?? o.type ?? ''
}

/** The console and network logs of the tabs that the debugger watches. */
export class Logs {
  private readonly tabs = new Map<number, TabLog>()

  /** Starts a tab's log, on the site it shows, unless it has one. */
  watch(tabId: number, site: string | undefined): void {
    if (!this.tabs.has(tabId)) {
      this.tabs.set(tabId, emptyLog(site))
    }
  }

  forget(tabId: number): void {
    this.tabs.delete(tabId)
  }

  /** Records one DevTools event from a tab's page. */
  record(tabId: number, method: string, params: unknown): void {
    const log = this.tabs.get(tabId)
    // A move also starts a log: only attached tabs send events, and a log
    // that watch started before the move would name the site it left.
    if (method === 'Page.frameNavigated') {
      const { frame } = params as {
        frame: { parentId?: string; url: string; loaderId?: string }
      }
      const site = siteOf(frame.url)
      if (!frame.parentId && site !== log?.site) {
        this.tabs.set(tabId, movedLog(site, log, frame.loaderId))
      }
      return
    }
    if (log) {
      addEvent(log, method, params)
    }
  }

  /** The console messages of the page on site, as the model reads them. */
  console(tabId: number, site: string, q: ConsoleQuery): string {
    const log = this.on(tabId, site)
    let pattern: RegExp | undefined
    try {
      pattern = q.pattern ? new RegExp(q.pattern) : undefined
    } catch (e) {
      throw new Error(`pattern isn't a regular expression: ${String(e)}`)
    }
    const entries = (log?.console ?? []).filter(
      e =>
        (!q.onlyErrors || e.level === 'error') &&
        (!pattern || pattern.test(e.text))
    )
    if (q.clear && log) {
      log.console = []
    }
    return listed(
      entries.map(e => `[${e.level}] ${e.text}`),
      `No console messages${q.pattern || q.onlyErrors ? ' match' : ''} since piko began to watch tab ${tabId} on ${site}.`,
      q.limit
    )
  }

  /** The network requests of the page on site, as the model reads them. */
  network(tabId: number, site: string, q: NetworkQuery): string {
    const log = this.on(tabId, site)
    const entries = (log?.network ?? []).filter(
      e => !q.urlPattern || e.url.includes(q.urlPattern)
    )
    if (q.clear && log) {
      log.network = []
      log.requests.clear()
    }
    return listed(
      entries.map(e => {
        const outcome = e.failed
          ? `failed (${e.failed})`
          : String(e.status ?? 'pending')
        return `${e.method} ${outcome} ${e.type} ${e.url}`
      }),
      `No network requests${q.urlPattern ? ' match' : ''} since piko began to watch tab ${tabId} on ${site}.`,
      q.limit
    )
  }

  // A log from another site is never read, even if a move to it went unseen.
  private on(tabId: number, site: string): TabLog | undefined {
    const log = this.tabs.get(tabId)
    return log?.site === site ? log : undefined
  }
}

function emptyLog(site: string | undefined): TabLog {
  return { site, console: [], network: [], requests: new Map() }
}

// The new page's own request, and its redirects, come before the move.
function movedLog(
  site: string | undefined,
  before: TabLog | undefined,
  loaderId: string | undefined
): TabLog {
  const log = emptyLog(site)
  for (const e of before?.network ?? []) {
    if (loaderId !== undefined && e.loaderId === loaderId) {
      log.network.push(e)
      log.requests.set(e.id, e)
    }
  }
  return log
}

function addEvent(log: TabLog, method: string, params: unknown): void {
  switch (method) {
    case 'Runtime.consoleAPICalled': {
      const { type, args } = params as { type: string; args: RemoteObject[] }
      addConsole(log, {
        level: type,
        text: args.map(remoteText).join(' '),
      })
      return
    }
    case 'Runtime.exceptionThrown': {
      const { exceptionDetails: d } = params as {
        exceptionDetails: { text: string; exception?: RemoteObject }
      }
      addConsole(log, {
        level: 'error',
        text: d.exception?.description ?? d.text,
      })
      return
    }
    case 'Log.entryAdded': {
      const { entry: e } = params as {
        entry: { level: string; text: string; url?: string }
      }
      addConsole(log, {
        level: e.level,
        text: e.url ? `${e.text} (${redactUrl(e.url)})` : e.text,
      })
      return
    }
    case 'Network.requestWillBeSent':
      addRequest(
        log,
        params as {
          requestId: string
          loaderId?: string
          request: { url: string; method: string }
          type?: string
          redirectResponse?: { status: number }
        }
      )
      return
    case 'Network.responseReceived': {
      const { requestId, response } = params as {
        requestId: string
        response: { status: number }
      }
      const entry = log.requests.get(requestId)
      if (entry) {
        entry.status = response.status
      }
      return
    }
    case 'Network.loadingFailed': {
      const { requestId, errorText, canceled } = params as {
        requestId: string
        errorText: string
        canceled?: boolean
      }
      const entry = log.requests.get(requestId)
      if (entry) {
        entry.failed = canceled ? 'canceled' : errorText
      }
      return
    }
  }
}

function addRequest(
  log: TabLog,
  p: {
    requestId: string
    loaderId?: string
    request: { url: string; method: string }
    type?: string
    redirectResponse?: { status: number }
  }
): void {
  // A redirect keeps the request's ID: the hop before it ends with its status.
  const before = log.requests.get(p.requestId)
  if (before && p.redirectResponse) {
    before.status = p.redirectResponse.status
  }
  const entry: NetworkEntry = {
    id: p.requestId,
    loaderId: p.loaderId,
    method: p.request.method,
    url: redactUrl(p.request.url),
    type: p.type ?? 'Other',
  }
  log.requests.set(entry.id, entry)
  log.network.push(entry)
  if (log.network.length > maxEntries) {
    const old = log.network.shift()
    if (old && log.requests.get(old.id) === old) {
      log.requests.delete(old.id)
    }
  }
}

const urlInText = /https?:\/\/[^\s"'<>()]+/g

function addConsole(log: TabLog, entry: ConsoleEntry): void {
  const text = clip(entry.text, maxTextChars).replace(urlInText, redactUrl)
  log.console.push({ ...entry, text })
  if (log.console.length > maxEntries) {
    log.console.shift()
  }
}

function listed(lines: string[], none: string, limit = defaultLimit): string {
  if (lines.length === 0) {
    return none
  }
  const shown = lines.slice(-Math.max(1, limit))
  const head =
    shown.length < lines.length
      ? `(The last ${shown.length} of ${lines.length}.)\n`
      : ''
  return head + shown.join('\n')
}
