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
import type { Logs } from './logs'
import type { Session, Sessions } from './sessions'
import {
  type AXNode,
  cut,
  defaultSnapshot,
  renderSnapshot,
  renderText,
  type SnapshotOptions,
} from './snapshot'

interface ToolContext {
  sessions: Sessions
  /** Covers the tabs now in sessions' groups with the sites they deny. */
  syncBlocking(): Promise<void>
  logs: Logs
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
    case 'BrowserSnapshot':
      return readTab(session, msg, ctx, tabId =>
        snapshot(tabId, snapshotOptions(msg))
      )
    case 'BrowserFind':
      // piko picks the matches from the elements that take input.
      return readTab(session, msg, ctx, tabId =>
        snapshot(tabId, {
          ...defaultSnapshot,
          filter: 'interactive',
          maxChars: 60_000,
        })
      )
    case 'BrowserPageText':
      return readTab(session, msg, ctx, tabId =>
        pageText(tabId, numberInput(msg, 'maxChars', 40_000))
      )
    case 'BrowserScreenshot':
      return readTab(session, msg, ctx, tabId => screenshot(tabId, msg))
    case 'BrowserConsole':
      return readTab(session, msg, ctx, (tabId, site) =>
        ctx.logs.console(tabId, site, {
          pattern: optionalString(msg, 'pattern'),
          onlyErrors: boolInput(msg, 'onlyErrors'),
          clear: boolInput(msg, 'clear'),
          limit: numberInput(msg, 'limit', 100),
        })
      )
    case 'BrowserNetwork':
      return readTab(session, msg, ctx, (tabId, site) =>
        ctx.logs.network(tabId, site, {
          urlPattern: optionalString(msg, 'urlPattern'),
          clear: boolInput(msg, 'clear'),
          limit: numberInput(msg, 'limit', 100),
        })
      )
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
  await debugTab(tabId, ctx)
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
    await debugTab(tabId, ctx)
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
  await debugTab(tabId, ctx)
  return { tab: await tabState(tabId, site) }
}

/** Attaches the debugger, and keeps a log of the page that the tab shows. */
async function debugTab(tabId: number, ctx: ToolContext): Promise<void> {
  const tab = await attachDebugger(tabId)
  ctx.logs.watch(tabId, siteOf(tab.url ?? ''))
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

/**
 * Reads a session's tab while it shows the site that piko checked. A page that
 * left the site during the read gives back only its host.
 */
async function readTab(
  session: Session,
  msg: ToolUseMessage,
  ctx: ToolContext,
  read: (tabId: number, site: string) => unknown
): Promise<ToolOutput> {
  const tabId = await sessionTab(session, tabOf(msg))
  const site = checkedSite(msg)
  await tabState(tabId, site)
  await debugTab(tabId, ctx)
  const result = await read(tabId, site)
  return { result, tab: await tabState(tabId, site) }
}

function snapshotOptions(msg: ToolUseMessage): SnapshotOptions {
  const filter = optionalString(msg, 'filter') ?? defaultSnapshot.filter
  if (filter !== 'all' && filter !== 'interactive') {
    throw new Error('filter is "interactive" or "all".')
  }
  const ref = optionalString(msg, 'ref')
  return {
    filter,
    depth: numberInput(msg, 'depth', defaultSnapshot.depth),
    maxChars: numberInput(msg, 'maxChars', defaultSnapshot.maxChars),
    ...(ref === undefined ? {} : { ref }),
  }
}

async function snapshot(
  tabId: number,
  options: SnapshotOptions
): Promise<string> {
  return renderSnapshot(await pageTree(tabId), options)
}

async function pageText(tabId: number, maxChars: number): Promise<string> {
  return cut(
    renderText(await pageTree(tabId)),
    maxChars,
    'Pass a larger maxChars.'
  )
}

interface DomNode {
  nodeName: string
  backendNodeId: number
  children?: DomNode[]
  shadowRoots?: DomNode[]
}

/**
 * The page's accessibility tree without piko's indicator, whose buttons are
 * the user's to press.
 */
async function pageTree(tabId: number): Promise<AXNode[]> {
  const [{ nodes }, ours] = await Promise.all([
    cdp<{ nodes: AXNode[] }>(tabId, 'Accessibility.getFullAXTree'),
    indicatorNodes(tabId),
  ])
  const byId = new Map(nodes.map(n => [n.nodeId, n]))
  // A ref inside the indicator would still find its buttons.
  const dropped = new Set<string>()
  const drop = (n: AXNode) => {
    dropped.add(n.nodeId)
    for (const id of n.childIds ?? []) {
      const child = byId.get(id)
      if (child && !dropped.has(id)) {
        drop(child)
      }
    }
  }
  for (const n of nodes) {
    if (ours.has(n.backendDOMNodeId ?? -1)) {
      drop(n)
    }
  }
  return nodes.filter(n => !dropped.has(n.nodeId))
}

// The tree has no node for the indicator's element: the children of its
// shadow root stand in its place.
async function indicatorNodes(tabId: number): Promise<Set<number>> {
  const { root } = await cdp<{ root: DomNode }>(tabId, 'DOM.getDocument', {
    depth: 2,
  })
  const hosts = (root.children ?? [])
    .flatMap(html => html.children ?? [])
    .filter(n => n.nodeName === 'PIKO-INDICATOR')
  const described = await Promise.all(
    hosts.map(host =>
      cdp<{ node: DomNode }>(tabId, 'DOM.describeNode', {
        backendNodeId: host.backendNodeId,
        depth: 2,
        pierce: true,
      })
    )
  )
  return new Set(
    described
      .flatMap(({ node }) => node.shadowRoots ?? [])
      .flatMap(shadow => shadow.children ?? [])
      .map(n => n.backendNodeId)
  )
}

interface LayoutMetrics {
  cssVisualViewport: {
    pageX: number
    pageY: number
    clientWidth: number
    clientHeight: number
  }
  /** In device pixels. */
  visualViewport: { clientWidth: number }
}

// The model takes an image up to 2000 pixels a side and 3.75 MiB. piko never
// resizes one, so that its coordinates hold.
const maxImageSide = 2000
const maxImageBytes = 3_932_160

/**
 * What the tab shows, or a region of it, at scale image pixels for each page
 * pixel: 1 by default, 2 for a region, and less when the size limit says so.
 */
async function screenshot(
  tabId: number,
  msg: ToolUseMessage
): Promise<{ image: string; text: string }> {
  // A tab in the background may not paint.
  await chrome.tabs.update(tabId, { active: true })
  const m = await cdp<LayoutMetrics>(tabId, 'Page.getLayoutMetrics')
  const view = m.cssVisualViewport
  const deviceScale = m.visualViewport.clientWidth / view.clientWidth || 1
  const region = regionInput(msg, 'region', view.clientWidth, view.clientHeight)
  const [x0, y0, x1, y1] = region ?? [0, 0, view.clientWidth, view.clientHeight]
  const width = x1 - x0
  const height = y1 - y0
  const wanted = numberInput(msg, 'scale', region ? 2 : 1)
  if (wanted < 0.1 || wanted > 4) {
    throw new Error('scale is from 0.1 to 4.')
  }
  const scale = Math.min(wanted, maxImageSide / width, maxImageSide / height)
  const clip = {
    x: view.pageX + x0,
    y: view.pageY + y0,
    width,
    height,
    scale: scale / deviceScale,
  }
  return {
    image: await capture(tabId, clip),
    text: screenshotText(tabId, region, width, height, scale),
  }
}

/** A PNG, or a JPEG when the PNG is too large for the model. */
async function capture(tabId: number, clip: object): Promise<string> {
  for (const format of ['png', 'jpeg'] as const) {
    const { data } = await cdp<{ data: string }>(
      tabId,
      'Page.captureScreenshot',
      { format, clip, ...(format === 'jpeg' ? { quality: 80 } : {}) }
    )
    if ((data.length / 4) * 3 <= maxImageBytes) {
      return data
    }
  }
  throw new Error(
    'The screenshot is too large for the model. Pass a smaller scale or a region.'
  )
}

function screenshotText(
  tabId: number,
  region: Region | undefined,
  width: number,
  height: number,
  scale: number
): string {
  const s = Number(scale.toFixed(2))
  if (region) {
    const [x0, y0, x1, y1] = region
    return `Region (${x0}, ${y0}) to (${x1}, ${y1}) of tab ${tabId}, shown at ${s}×: page x = ${x0} + image x ÷ ${s}, page y = ${y0} + image y ÷ ${s}.`
  }
  const size = `Screenshot of tab ${tabId}: ${Math.round(width)}×${Math.round(height)} page pixels`
  return s === 1
    ? `${size}, one image pixel for each.`
    : `${size}, shown at ${s}×: divide image coordinates by ${s} for the action tools.`
}

type Region = [x0: number, y0: number, x1: number, y1: number]

/** The [x0, y0, x1, y1] that the call names, within the view. */
function regionInput(
  msg: ToolUseMessage,
  name: string,
  width: number,
  height: number
): Region | undefined {
  const value = msg.input[name]
  if (value === undefined) {
    return undefined
  }
  if (
    !Array.isArray(value) ||
    value.length !== 4 ||
    !value.every(v => typeof v === 'number' && Number.isFinite(v))
  ) {
    throw new Error(`${name} is [x0, y0, x1, y1] in page pixels.`)
  }
  const [a, b, c, d] = value as Region
  const region: Region = [
    Math.max(0, a),
    Math.max(0, b),
    Math.min(width, c),
    Math.min(height, d),
  ]
  if (region[2] <= region[0] || region[3] <= region[1]) {
    throw new Error(`${name} has no area inside the view.`)
  }
  return region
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

function optionalString(msg: ToolUseMessage, name: string): string | undefined {
  const value = msg.input[name]
  return value === undefined ? undefined : stringInput(msg, name)
}

function boolInput(msg: ToolUseMessage, name: string): boolean {
  const value = msg.input[name]
  if (value !== undefined && typeof value !== 'boolean') {
    throw new Error(`${msg.tool} needs true or false for ${name}.`)
  }
  return value === true
}

function numberInput(
  msg: ToolUseMessage,
  name: string,
  fallback: number
): number {
  const value = msg.input[name]
  if (value === undefined) {
    return fallback
  }
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) {
    throw new Error(`${msg.tool} needs a positive number ${name}.`)
  }
  return value
}

function stringInput(msg: ToolUseMessage, name: string): string {
  const value = msg.input[name]
  if (typeof value !== 'string') {
    throw new Error(`${msg.tool} needs a string ${name}.`)
  }
  return value
}
