import type { Debuggers } from './debugger'
import { isWebUrl } from './debugger'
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

export interface ToolContext {
  sessions: Sessions
  debuggers: Debuggers
  /** Covers the tabs now in sessions' groups with the sites they deny. */
  syncBlocking(): Promise<void>
}

export interface TabInfo {
  tabId: number
  title: string
  url: string
  active: boolean
}

export async function runTool(
  msg: ToolUseMessage,
  ctx: ToolContext
): Promise<unknown> {
  const session = ctx.sessions.ensure(msg.session, msg.client)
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
  const { groupId, windowId } = await openGroup(
    groupTitle(session.name, session.state),
    pickColor(used, session.id)
  )
  ctx.sessions.setGroup(session.id, groupId, windowId)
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
  const groupId = await ensureGroup(session, ctx)
  const tabs = await groupTabs(groupId)
  const blank = tabs.length === 1 && isNewTab(tabs[0]!) ? tabs[0] : undefined
  let tab: chrome.tabs.Tab | undefined
  let shown: Promise<void>
  if (blank?.id !== undefined) {
    shown = loaded(blank.id)
    tab = await chrome.tabs.update(blank.id, { url, active: true })
  } else {
    tab = await chrome.tabs.create({
      active: true,
      ...(tabs[0] ? { windowId: tabs[0].windowId } : {}),
    })
    await chrome.tabs.group({ groupId, tabIds: [tab.id!] })
    await ctx.syncBlocking()
    shown = loaded(tab.id!)
    await chrome.tabs.update(tab.id!, { url })
  }
  if (tab?.id === undefined) {
    throw new Error('The browser gave no tab for the page.')
  }
  await shown
  await ctx.debuggers.attach(tab.id)
  const shownTab = await chrome.tabs.get(tab.id)
  return {
    tabId: tab.id,
    title: shownTab.title ?? '',
    url: shownTab.url ?? url,
    active: true,
  }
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
 * Settles when the tab's next page commits, as the debugger can't attach while
 * the tab still shows the new tab page, or fails as that page did.
 */
function loaded(tabId: number): Promise<void> {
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
    // An abort is the new tab page's own load giving way to this one.
    const failed = (d: { tabId: number; frameId: number; error: string }) => {
      if (
        d.tabId === tabId &&
        d.frameId === 0 &&
        d.error !== 'net::ERR_ABORTED'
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

export function pageError(error: string): string {
  return error === 'net::ERR_BLOCKED_BY_CLIENT'
    ? "piko's rules deny this site, so the browser didn't load it."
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
