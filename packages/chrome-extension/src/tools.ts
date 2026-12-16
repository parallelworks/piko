import { isDeniedUrl, siteOf } from './blocking'
import { attachDebugger, cdp, isWebUrl } from './debugger'
import {
  groupExists,
  groupTabs,
  groupTitle,
  isNewTab,
  openGroup,
  pickColor,
} from './groups'
import type { TabState, ToolOutput, ToolUseMessage } from './protocol'
import type { Session, Sessions } from './sessions'

interface ToolContext {
  sessions: Sessions
  /** Covers the tabs now in sessions' groups with the sites they deny. */
  syncBlocking(): Promise<void>
  /** Aborts when piko cancels the call. */
  signal: AbortSignal
}

interface TabInfo extends TabState {
  active: boolean
}

/** A call refused because its tab is on, or would go to, another site. */
export class SiteChanged extends Error {
  readonly code = 'site_changed'

  constructor(
    readonly tabId: number,
    readonly host: string,
    message = `Tab ${tabId} is on ${host}, not the site that piko checked. Call again to act there, and piko checks ${host} first.`
  ) {
    super(message)
  }
}

export async function runTool(
  msg: ToolUseMessage,
  ctx: ToolContext
): Promise<ToolOutput> {
  // Without the session's message, its denied sites aren't known.
  const session = ctx.sessions.get(msg.session)
  if (!session) {
    throw new Error(
      `piko sent no state for session ${msg.session} before its tool call.`
    )
  }
  switch (msg.tool) {
    case 'BrowserTabs':
      return { result: await listTabs(session) }
    case 'BrowserOpen':
      return open(session, stringInput(msg, 'url'), checkedSite(msg), ctx)
    case 'BrowserNavigate':
      return navigate(
        session,
        await sessionTab(session, tabOf(msg)),
        stringInput(msg, 'url'),
        checkedSite(msg),
        ctx
      )
    case 'BrowserClose':
      return { result: await close(session, tabOf(msg)) }
    default:
      throw new Error(
        `This version of the extension doesn't run ${msg.tool}. Update the extension.`
      )
  }
}

/** A session's first page opens its window and group. */
async function ensureGroup(
  session: Session,
  ctx: ToolContext
): Promise<number> {
  if (session.groupId !== undefined && (await groupExists(session.groupId))) {
    return session.groupId
  }
  const used = new Set<string>()
  for (const other of ctx.sessions.all()) {
    if (other.groupId !== undefined && other.id !== session.id) {
      const group = await chrome.tabGroups.get(other.groupId).catch(() => null)
      if (group) {
        used.add(group.color)
      }
    }
  }
  const groupId = await openGroup(
    groupTitle(session.name, session.state),
    pickColor(used, session.id)
  )
  ctx.sessions.setGroup(session.id, groupId)
  return groupId
}

async function listTabs(session: Session): Promise<TabInfo[]> {
  if (session.groupId === undefined || !(await groupExists(session.groupId))) {
    return []
  }
  return (await groupTabs(session.groupId)).flatMap(tab =>
    tab.id === undefined
      ? []
      : [
          {
            tabId: tab.id,
            title: tab.title ?? '',
            // The title is the shown page's until a load commits, so the URL is too.
            url: tab.url ?? '',
            active: tab.active,
          },
        ]
  )
}

async function open(
  session: Session,
  url: string,
  site: string,
  ctx: ToolContext
): Promise<ToolOutput> {
  checkUrl(url, site, session)
  const groupId = await ensureGroup(session, ctx)
  const tabs = await groupTabs(groupId)
  const blank =
    tabs.length === 1 && isNewTab(tabs[0]!) ? tabs[0]!.id : undefined
  const tabId = blank ?? (await newTabIn(groupId, tabs[0]?.windowId))
  // The rules must cover the tab before its first request.
  await ctx.syncBlocking()
  await Promise.all([
    nextNavigation(tabId, url, ctx.signal),
    chrome.tabs.update(tabId, { url, active: true }),
  ])
  await attachDebugger(tabId)
  return { tab: await tabState(tabId, site) }
}

async function navigate(
  session: Session,
  tabId: number,
  url: string,
  site: string,
  ctx: ToolContext
): Promise<ToolOutput> {
  if (url === 'back' || url === 'forward') {
    await attachDebugger(tabId)
    const history = await cdp<{
      currentIndex: number
      entries: { id: number; url: string }[]
    }>(tabId, 'Page.getNavigationHistory')
    const entry =
      history.entries[history.currentIndex + (url === 'back' ? -1 : 1)]
    if (!entry || !isWebUrl(entry.url)) {
      throw new Error(`Tab ${tabId} has no web page to go ${url} to.`)
    }
    // piko doesn't know where the move goes, so it learns the site first.
    const host = siteOf(entry.url) ?? ''
    if (host !== site) {
      throw new SiteChanged(
        tabId,
        host,
        `Going ${url} in tab ${tabId} would load ${host}, not the site that piko checked.`
      )
    }
    checkUrl(entry.url, site, session)
    // By the entry, since the browser's own back skips the pages that the
    // extension loaded: no user gesture added them.
    await Promise.all([
      nextNavigation(tabId, entry.url, ctx.signal),
      cdp(tabId, 'Page.navigateToHistoryEntry', { entryId: entry.id }),
    ])
  } else {
    checkUrl(url, site, session)
    await Promise.all([
      nextNavigation(tabId, url, ctx.signal),
      chrome.tabs.update(tabId, { url }),
    ])
  }
  await attachDebugger(tabId)
  return { tab: await tabState(tabId, site) }
}

/** Refuses a URL that isn't on the site piko checked, or that piko denies. */
function checkUrl(url: string, site: string, session: Session): void {
  const host = siteOf(url)
  if (!host) {
    throw new Error('piko loads only http and https URLs.')
  }
  if (host !== site) {
    throw new Error(`piko checked ${site}, but the URL goes to ${host}.`)
  }
  if (isDeniedUrl(url, session.blockedSites)) {
    throw new Error(deniedSite)
  }
}

/** The tab as piko may see it: its page only on the site that piko checked. */
async function tabState(tabId: number, site: string): Promise<TabState> {
  const tab = await chrome.tabs.get(tabId)
  const url = tab.url ?? ''
  const host = siteOf(url)
  if (host !== site) {
    throw new SiteChanged(tabId, host ?? '')
  }
  return { tabId, url, title: tab.title ?? '' }
}

async function newTabIn(
  groupId: number,
  windowId: number | undefined
): Promise<number> {
  const tab = await chrome.tabs.create({
    active: true,
    ...(windowId === undefined ? {} : { windowId }),
  })
  if (tab.id === undefined) {
    throw new Error('The browser gave no tab for the page.')
  }
  await chrome.tabs.group({ groupId, tabIds: [tab.id] })
  return tab.id
}

async function sessionTab(session: Session, tabId: number): Promise<number> {
  const tab = await chrome.tabs.get(tabId).catch(() => null)
  if (
    !tab ||
    session.groupId === undefined ||
    tab.groupId !== session.groupId
  ) {
    throw new Error(`Tab ${tabId} isn't in this session's group.`)
  }
  return tabId
}

async function close(session: Session, tabId: number): Promise<string> {
  await chrome.tabs.remove(await sessionTab(session, tabId))
  return `Closed tab ${tabId}.`
}

/**
 * Settles when the tab moves to url: a web page commits, after any redirects,
 * or the page moves within itself to url. It fails as that page does. The
 * debugger can't attach while the tab still shows the new tab page.
 */
function nextNavigation(
  tabId: number,
  url: string,
  signal: AbortSignal
): Promise<void> {
  type Moved = { tabId: number; frameId: number; url: string }
  const target = new URL(url).href
  return new Promise((resolve, reject) => {
    const stop = () => {
      clearTimeout(timer)
      signal.removeEventListener('abort', canceled)
      chrome.webNavigation.onCommitted.removeListener(committed)
      chrome.webNavigation.onReferenceFragmentUpdated.removeListener(within)
      chrome.webNavigation.onHistoryStateUpdated.removeListener(within)
      chrome.webNavigation.onErrorOccurred.removeListener(failed)
    }
    const committed = (d: Moved) => {
      if (d.tabId === tabId && d.frameId === 0 && isWebUrl(d.url)) {
        stop()
        resolve()
      }
    }
    // The page that the tab shows can move within itself on its own.
    const within = (d: Moved) => {
      if (d.tabId === tabId && d.frameId === 0 && d.url === target) {
        stop()
        resolve()
      }
    }
    // An abort can be the load that this one replaces, such as the new tab
    // page's or one that piko canceled. It ends this one only when the tab no
    // longer loads anything, as after a download, even one after a redirect.
    const failed = (d: Moved & { error: string }) => {
      if (d.tabId !== tabId || d.frameId !== 0) {
        return
      }
      const fail = () => {
        stop()
        reject(new Error(pageError(d.error)))
      }
      if (d.error !== 'net::ERR_ABORTED') {
        fail()
        return
      }
      void chrome.tabs.get(tabId).then(tab => {
        if (tab.pendingUrl === undefined) {
          fail()
        }
      }, fail)
    }
    const canceled = () => {
      stop()
      reject(new Error('piko canceled the call.'))
    }
    const timer = setTimeout(() => {
      stop()
      reject(new Error("The page didn't start loading within 30 seconds."))
    }, 30_000)
    if (signal.aborted) {
      canceled()
      return
    }
    signal.addEventListener('abort', canceled)
    chrome.webNavigation.onCommitted.addListener(committed)
    chrome.webNavigation.onReferenceFragmentUpdated.addListener(within)
    chrome.webNavigation.onHistoryStateUpdated.addListener(within)
    chrome.webNavigation.onErrorOccurred.addListener(failed)
  })
}

const deniedSite = "piko's rules deny this site, so the browser didn't load it."

export function pageError(error: string): string {
  return error === 'net::ERR_BLOCKED_BY_CLIENT'
    ? deniedSite
    : `The page didn't load: ${error}.`
}

function checkedSite(msg: ToolUseMessage): string {
  if (!msg.site) {
    throw new Error(`piko sent ${msg.tool} without the site it checked.`)
  }
  return msg.site
}

function tabOf(msg: ToolUseMessage): number {
  if (msg.tabId === undefined) {
    throw new Error(`piko sent ${msg.tool} without its tab.`)
  }
  return msg.tabId
}

function stringInput(msg: ToolUseMessage, name: string): string {
  const value = msg.input[name]
  if (typeof value !== 'string') {
    throw new Error(`${msg.tool} needs a string ${name}.`)
  }
  return value
}
