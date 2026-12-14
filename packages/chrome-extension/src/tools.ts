import { isDeniedUrl } from './blocking'
import { attachDebugger, isWebUrl } from './debugger'
import {
  groupExists,
  groupTabs,
  groupTitle,
  isNewTab,
  openGroup,
  pickColor,
} from './groups'
import type { ToolUseMessage } from './protocol'
import type { Session, Sessions } from './sessions'

interface ToolContext {
  sessions: Sessions
  /** Covers the tabs now in sessions' groups with the sites they deny. */
  syncBlocking(): Promise<void>
}

interface TabInfo {
  tabId: number
  title: string
  url: string
  active: boolean
}

export async function runTool(
  msg: ToolUseMessage,
  ctx: ToolContext
): Promise<unknown> {
  // Without the session's message, its denied sites aren't known.
  const session = ctx.sessions.get(msg.session)
  if (!session) {
    throw new Error(
      `piko sent no state for session ${msg.session} before its tool call.`
    )
  }
  switch (msg.tool) {
    case 'BrowserTabs':
      return listTabs(await ensureGroup(session, ctx))
    case 'BrowserOpen':
      return open(session, stringInput(msg, 'url'), ctx)
    case 'BrowserClose':
      return close(session, numberInput(msg, 'tabId'))
    default:
      throw new Error(
        `This version of the extension doesn't run ${msg.tool}. Update the extension.`
      )
  }
}

/** A session's first browser use opens its window and group. */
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

async function listTabs(groupId: number): Promise<TabInfo[]> {
  return (await groupTabs(groupId)).flatMap(tab =>
    tab.id === undefined
      ? []
      : [
          {
            tabId: tab.id,
            title: tab.title ?? '',
            url: tab.pendingUrl ?? tab.url ?? '',
            active: tab.active,
          },
        ]
  )
}

async function open(
  session: Session,
  url: string,
  ctx: ToolContext
): Promise<TabInfo> {
  if (!isWebUrl(url) || !URL.canParse(url)) {
    throw new Error('BrowserOpen takes an http or https URL.')
  }
  if (isDeniedUrl(url, session.blockedSites)) {
    throw new Error(deniedSite)
  }
  const groupId = await ensureGroup(session, ctx)
  const tabs = await groupTabs(groupId)
  const blank =
    tabs.length === 1 && isNewTab(tabs[0]!) ? tabs[0]!.id : undefined
  const tabId = blank ?? (await newTabIn(groupId, tabs[0]?.windowId))
  // The rules must cover the tab before its first request.
  await ctx.syncBlocking()
  await Promise.all([
    nextCommit(tabId),
    chrome.tabs.update(tabId, { url, active: true }),
  ])
  await attachDebugger(tabId)
  const tab = await chrome.tabs.get(tabId)
  return { tabId, title: tab.title ?? '', url: tab.url ?? url, active: true }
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

async function close(session: Session, tabId: number): Promise<string> {
  const tab = await chrome.tabs.get(tabId).catch(() => null)
  if (
    !tab ||
    session.groupId === undefined ||
    tab.groupId !== session.groupId
  ) {
    throw new Error(`Tab ${tabId} isn't in this session's group.`)
  }
  await chrome.tabs.remove(tabId)
  return `Closed tab ${tabId}.`
}

/**
 * Settles when a web page commits in the tab, or fails as that page does. The
 * debugger can't attach while the tab still shows the new tab page.
 */
function nextCommit(tabId: number): Promise<void> {
  return new Promise((resolve, reject) => {
    const stop = () => {
      clearTimeout(timer)
      chrome.webNavigation.onCommitted.removeListener(committed)
      chrome.webNavigation.onErrorOccurred.removeListener(failed)
    }
    const committed = (d: { tabId: number; frameId: number; url: string }) => {
      if (d.tabId === tabId && d.frameId === 0 && isWebUrl(d.url)) {
        stop()
        resolve()
      }
    }
    // The new tab page's own load aborts as this one starts. A web page's
    // abort, such as a download, means no page will commit.
    const failed = (d: {
      tabId: number
      frameId: number
      url: string
      error: string
    }) => {
      if (
        d.tabId === tabId &&
        d.frameId === 0 &&
        (d.error !== 'net::ERR_ABORTED' || isWebUrl(d.url))
      ) {
        stop()
        reject(new Error(pageError(d.error)))
      }
    }
    const timer = setTimeout(() => {
      stop()
      reject(new Error("The page didn't start loading within 30 seconds."))
    }, 30_000)
    chrome.webNavigation.onCommitted.addListener(committed)
    chrome.webNavigation.onErrorOccurred.addListener(failed)
  })
}

const deniedSite = "piko's rules deny this site, so the browser didn't load it."

export function pageError(error: string): string {
  return error === 'net::ERR_BLOCKED_BY_CLIENT'
    ? deniedSite
    : `The page didn't load: ${error}.`
}

function stringInput(msg: ToolUseMessage, name: string): string {
  const value = msg.input[name]
  if (typeof value !== 'string') {
    throw new Error(`${msg.tool} needs a string ${name}.`)
  }
  return value
}

function numberInput(msg: ToolUseMessage, name: string): number {
  const value = msg.input[name]
  if (typeof value !== 'number') {
    throw new Error(`${msg.tool} needs a number ${name}.`)
  }
  return value
}
