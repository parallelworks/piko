import {
  CodeThrew,
  click,
  drag,
  evaluate,
  fill,
  hover,
  pressKeys,
  scroll,
  type,
  wait,
} from './actions'
import {
  boolInput,
  checkedSite,
  choiceInput,
  numberInput,
  optionalString,
  type Region,
  regionInput,
  stringInput,
  tabOf,
} from './args'
import { isDeniedUrl, isHighRisk, siteOf } from './blocking'
import { attachDebugger, cdp, isWebUrl } from './debugger'
import {
  addToGroup,
  groupExists,
  groupTabs,
  groupTitle,
  groupWindow,
  isNewTab,
  openGroup,
  pickColor,
} from './groups'
import type { Logs } from './logs'
import type { Offer } from './messages'
import { pageTree, viewOf } from './page'
import { pickTab } from './pick'
import type { MovedTab, TabState, ToolOutput, ToolUseMessage } from './protocol'
import {
  Acted,
  captureFrame,
  type Mark,
  type Recorder,
  record,
} from './recorder'
import type { Session, Sessions } from './sessions'
import {
  cut,
  defaultSnapshot,
  renderSnapshot,
  renderText,
  type SnapshotOptions,
} from './snapshot'
import { upload } from './upload'

interface ToolContext {
  sessions: Sessions
  /** Covers the tabs now in sessions' groups with the sites they deny. */
  syncBlocking(): Promise<void>
  logs: Logs
  recorder: Recorder
  /** The base64 of the files that piko sent for the call. */
  files: string[]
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

/** A tool that reads or acts on one tab of the session's. */
interface TabTool {
  run(
    tabId: number,
    msg: ToolUseMessage,
    ctx: ToolContext,
    site: string
  ): Promise<unknown>
  /** Its result is the page's, so none goes back from a page that left. */
  reads?: true
  /** It may run as a step of BrowserBatch. */
  batch?: true
  /** It adds a frame to a recording, as each action does. */
  frame?: true
}

const tabTools: Record<string, TabTool> = {
  BrowserSnapshot: {
    run: (tabId, msg) => snapshot(tabId, snapshotOptions(msg)),
    reads: true,
    batch: true,
  },
  // piko picks the matches from the elements that take input, with a model
  // that a batch can't wait for.
  BrowserFind: {
    run: tabId =>
      snapshot(tabId, {
        ...defaultSnapshot,
        filter: 'interactive',
        maxChars: 60_000,
      }),
    reads: true,
  },
  BrowserPageText: {
    run: (tabId, msg) => pageText(tabId, numberInput(msg, 'maxChars', 40_000)),
    reads: true,
    batch: true,
  },
  BrowserScreenshot: {
    run: (tabId, msg) => screenshot(tabId, msg),
    reads: true,
    batch: true,
    frame: true,
  },
  BrowserConsole: {
    run: async (tabId, msg, ctx, site) =>
      ctx.logs.console(tabId, site, {
        pattern: optionalString(msg, 'pattern'),
        onlyErrors: boolInput(msg, 'onlyErrors'),
        clear: boolInput(msg, 'clear'),
        limit: numberInput(msg, 'limit', 100),
      }),
    reads: true,
    batch: true,
  },
  BrowserNetwork: {
    run: async (tabId, msg, ctx, site) =>
      ctx.logs.network(tabId, site, {
        urlPattern: optionalString(msg, 'urlPattern'),
        clear: boolInput(msg, 'clear'),
        limit: numberInput(msg, 'limit', 100),
      }),
    reads: true,
    batch: true,
  },
  BrowserEval: {
    run: (tabId, msg, ctx) => evaluate(tabId, msg, ctx.signal),
    reads: true,
    batch: true,
  },
  BrowserClick: { run: click, batch: true },
  BrowserHover: { run: hover, batch: true },
  BrowserType: { run: type, batch: true },
  BrowserPressKey: {
    run: (tabId, msg, _ctx, site) => pressKeys(tabId, msg, site),
    batch: true,
  },
  BrowserScroll: { run: scroll, batch: true },
  BrowserDrag: { run: drag, batch: true },
  BrowserFill: { run: fill, batch: true },
  BrowserWait: { run: (_, msg, ctx) => wait(msg, ctx.signal), batch: true },
  BrowserUpload: { run: (tabId, msg, ctx) => upload(tabId, msg, ctx.files) },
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
    case 'BrowserWait':
      return { result: await wait(msg, ctx.signal) }
    case 'BrowserResize':
      return { result: await resize(session, msg) }
    case 'BrowserUseTab':
      return useTab(session, stringInput(msg, 'hint'), ctx)
    case 'BrowserBatch':
      return batch(session, msg, ctx)
    case 'BrowserRecord':
      return { result: await record(msg, ctx.recorder) }
  }
  const tool = tabTools[msg.tool]
  if (!tool) {
    throw new Error(
      `This version of the extension doesn't run ${msg.tool}. Update the extension.`
    )
  }
  const tabId = await sessionTab(session, tabOf(msg))
  const site = checkedSite(msg)
  const result = await step(tabId, site, msg, ctx, tool).catch((e: unknown) => {
    if (e instanceof CodeThrew) {
      return e.message
    }
    throw e
  })
  return { result, ...(await tabAfter(tabId, site)) }
}

/**
 * Runs a tool on a tab that shows the site that piko checked, and drops what
 * it read if the page left the site meanwhile.
 */
async function step(
  tabId: number,
  site: string,
  msg: ToolUseMessage,
  ctx: ToolContext,
  tool: TabTool
): Promise<unknown> {
  await tabState(tabId, site)
  await debugTab(tabId, ctx)
  const result = await tool
    .run(tabId, msg, ctx, site)
    .catch((e: unknown) => (e instanceof CodeThrew ? e : Promise.reject(e)))
  if (tool.reads) {
    await tabState(tabId, site)
  }
  if (result instanceof CodeThrew) {
    throw result
  }
  const mark = result instanceof Acted ? result.mark : undefined
  if (
    (mark || tool.frame) &&
    msg.frames === true &&
    ctx.recorder.recording(msg.session)
  ) {
    await addFrame(tabId, site, msg.session, ctx.recorder, mark)
  }
  return result instanceof Acted ? result.text : result
}

/** Adds a frame of the tab, unless the tab left the site that piko checked. */
async function addFrame(
  tabId: number,
  site: string,
  session: string,
  recorder: Recorder,
  mark: Mark | undefined
): Promise<void> {
  // The action happened, so a frame that the tab couldn't paint is only missed.
  const frame = await captureFrame(tabId, mark).catch(() => undefined)
  // A frame of another site would show piko a page it may not read.
  const onSite = await tabState(tabId, site).then(
    () => true,
    () => false
  )
  if (frame && onSite) {
    recorder.add(session, frame)
  }
}

// piko waits 90 seconds for a call, and one step can take 30.
const batchTime = 45_000

interface BatchStep {
  tool: string
  result?: unknown
  error?: string
}

/**
 * Runs the call's actions on its tab in turn, each on the site that piko
 * checked, until one fails.
 */
async function batch(
  session: Session,
  msg: ToolUseMessage,
  ctx: ToolContext
): Promise<ToolOutput> {
  const tabId = await sessionTab(session, tabOf(msg))
  const site = checkedSite(msg)
  const steps: BatchStep[] = []
  const started = Date.now()
  for (const action of actionsInput(msg, 'actions')) {
    if (ctx.signal.aborted) {
      throw new Error('piko canceled the call.')
    }
    if (Date.now() - started > batchTime) {
      break
    }
    const call = { ...msg, tool: action.tool, input: action.input }
    try {
      const result = await step(tabId, site, call, ctx, action.run)
      steps.push({ tool: action.tool, result })
    } catch (e) {
      const error = e instanceof Error ? e.message : String(e)
      steps.push({ tool: action.tool, error })
      break
    }
  }
  return { result: steps, ...(await tabAfter(tabId, site)) }
}

function actionsInput(
  msg: ToolUseMessage,
  name: string
): { tool: string; input: Record<string, unknown>; run: TabTool }[] {
  const actions = msg.input[name]
  if (!Array.isArray(actions) || actions.length === 0) {
    throw new Error(`${name} lists at least one {tool, input}.`)
  }
  return actions.map((action: { tool?: unknown; input?: unknown } | null) => {
    const tool = action?.tool
    const input = action?.input ?? {}
    const run = typeof tool === 'string' ? tabTools[tool] : undefined
    if (typeof tool !== 'string' || !run?.batch) {
      throw new Error(`A batch can't run ${String(tool)}.`)
    }
    if (typeof input !== 'object' || input === null || Array.isArray(input)) {
      throw new Error(`The input of ${tool} isn't an object.`)
    }
    return { tool, input: input as Record<string, unknown>, run }
  })
}

/** A session's first page opens its window and group, with tabId or a new tab. */
async function ensureGroup(
  session: Session,
  ctx: ToolContext,
  tabId?: number
): Promise<number> {
  if (session.groupId !== undefined && (await groupExists(session.groupId))) {
    if (tabId !== undefined) {
      await addToGroup(tabId, session.groupId)
    }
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
  const group = await openGroup(
    groupTitle(session.name, session.state),
    pickColor(used, session.id),
    tabId
  )
  if (tabId === undefined) {
    ctx.sessions.addOpened(session.id, group.tabId)
  }
  ctx.sessions.setGroup(session.id, group.groupId)
  return group.groupId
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
  ctx.sessions.addOpened(session.id, tabId)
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

/**
 * The tab as a call left it: its page on the site that piko checked, and only
 * its host on another.
 */
async function tabAfter(
  tabId: number,
  site: string
): Promise<{ tab: TabState } | { moved: MovedTab }> {
  // A click can close its tab, as a page's pop-up closes itself.
  const tab = await chrome.tabs.get(tabId).catch(() => undefined)
  return tab ? placed(tabId, tab, site) : { moved: { tabId, host: '' } }
}

function placed(
  tabId: number,
  tab: chrome.tabs.Tab,
  site: string
): { tab: TabState } | { moved: MovedTab } {
  const url = tab.url ?? ''
  const host = siteOf(url) ?? ''
  return host === site
    ? { tab: { tabId, url, title: tab.title ?? '' } }
    : { moved: { tabId, host } }
}

/** The tab, which must show the site that piko checked. */
async function tabState(tabId: number, site: string): Promise<TabState> {
  const after = placed(tabId, await chrome.tabs.get(tabId), site)
  if ('moved' in after) {
    throw new SiteChanged(tabId, after.moved.host)
  }
  return after.tab
}

function snapshotOptions(msg: ToolUseMessage): SnapshotOptions {
  const ref = optionalString(msg, 'ref')
  return {
    filter: choiceInput(msg, 'filter', ['all', 'interactive']),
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
  const view = await viewOf(tabId)
  const region = regionInput(msg, 'region', view.width, view.height)
  const [x0, y0, x1, y1] = region ?? [0, 0, view.width, view.height]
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
    scale: scale / view.deviceScale,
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

/** Resizes the session's window, when it holds only the session's tabs. */
async function resize(session: Session, msg: ToolUseMessage): Promise<string> {
  const width = Math.round(numberInput(msg, 'width', undefined, 10_000))
  const height = Math.round(numberInput(msg, 'height', undefined, 10_000))
  const windowId = await groupWindow(session.groupId)
  if (windowId === undefined) {
    throw new Error('The session has no window yet. Open a page first.')
  }
  const tabs = await chrome.tabs.query({ windowId })
  if (tabs.some(t => t.groupId !== session.groupId)) {
    throw new Error(
      "The session's tabs share a window with other tabs, so piko doesn't resize it."
    )
  }
  const window = await chrome.windows.update(windowId, {
    state: 'normal',
    width,
    height,
  })
  return `Resized the session's window to ${window.width}×${window.height}.`
}

/**
 * Asks the user to pick one of their tabs, and moves it into the session's
 * group. piko learns of no tab of theirs until they pick one.
 */
async function useTab(
  session: Session,
  hint: string,
  ctx: ToolContext
): Promise<ToolOutput> {
  const offers = (await chrome.tabs.query({ windowType: 'normal' }))
    .filter(t => mayJoin(t, session, ctx.sessions))
    .flatMap((t): Offer[] =>
      t.id === undefined
        ? []
        : [{ tabId: t.id, title: t.title ?? '', url: t.url ?? '' }]
    )
  if (offers.length === 0) {
    throw new Error('The user has no web page open that piko may take.')
  }
  const tabId = await pickTab(
    { session: session.name, hint, offers },
    ctx.signal
  )
  // The tab may have moved on while the picker waited.
  const tab = await chrome.tabs.get(tabId).catch(() => null)
  if (!tab || !mayJoin(tab, session, ctx.sessions)) {
    throw new Error('The tab that the user picked closed, or left its page.')
  }
  await ensureGroup(session, ctx, tabId)
  await ctx.syncBlocking()
  const joined = await chrome.tabs.get(tabId)
  return {
    result: `The user picked tab ${tabId}.`,
    tab: { tabId, url: joined.url ?? '', title: joined.title ?? '' },
  }
}

/** A user's web page in no session's group, on a site that piko allows. */
function mayJoin(
  tab: chrome.tabs.Tab,
  session: Session,
  sessions: Sessions
): boolean {
  const url = tab.pendingUrl ?? tab.url ?? ''
  return (
    isWebUrl(url) &&
    sessions.byGroup(tab.groupId) === undefined &&
    !isHighRisk(url) &&
    !isDeniedUrl(url, session.blockedSites)
  )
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
