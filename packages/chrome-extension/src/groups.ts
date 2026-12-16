import { stateLabels } from './messages'
import type { SessionState } from './protocol'

type Color = `${chrome.tabGroups.Color}`

const colors: Color[] = [
  'blue',
  'green',
  'purple',
  'orange',
  'cyan',
  'pink',
  'yellow',
  'red',
  'grey',
]

export function groupTitle(name: string, state: SessionState): string {
  return `${name} · ${stateLabels[state]}`
}

/** The first color no other session's group has, so groups tell apart. */
export function pickColor(used: ReadonlySet<string>, sessionId: string): Color {
  const free = colors.find(c => !used.has(c))
  if (free) {
    return free
  }
  let hash = 0
  for (const ch of sessionId) {
    hash = (hash * 31 + ch.charCodeAt(0)) >>> 0
  }
  return colors[hash % colors.length]!
}

const newTabUrls = new Set([
  '',
  'about:blank',
  'chrome://newtab/',
  'chrome://new-tab-page/',
  'edge://newtab/',
  'brave://newtab/',
])

export function isNewTabUrl(url: string): boolean {
  return newTabUrls.has(url)
}

export function isNewTab(tab: chrome.tabs.Tab): boolean {
  return isNewTabUrl(tab.pendingUrl ?? tab.url ?? '')
}

export function groupTabs(groupId: number): Promise<chrome.tabs.Tab[]> {
  return chrome.tabs.query({ groupId })
}

export async function groupExists(groupId: number): Promise<boolean> {
  try {
    await chrome.tabGroups.get(groupId)
    return true
  } catch {
    return false
  }
}

/**
 * Opens a window that holds the new group and one tab: tabId, moved there, or
 * a new tab. Returns the group and its tab.
 */
export async function openGroup(
  title: string,
  color: Color,
  tabId?: number
): Promise<{ groupId: number; tabId: number }> {
  const window = await chrome.windows.create({
    focused: true,
    ...(tabId === undefined ? {} : { tabId }),
  })
  const first = window?.tabs?.[0]?.id
  if (window?.id === undefined || first === undefined) {
    throw new Error('The browser opened no window for the session.')
  }
  const groupId = await chrome.tabs.group({
    tabIds: [first],
    createProperties: { windowId: window.id },
  })
  await chrome.tabGroups.update(groupId, { title, color })
  return { groupId, tabId: first }
}

/** Moves a tab into a group, and into the group's window. */
export async function addToGroup(
  tabId: number,
  groupId: number
): Promise<void> {
  const { windowId } = await chrome.tabGroups.get(groupId)
  await chrome.tabs.move(tabId, { windowId, index: -1 })
  await chrome.tabs.group({ groupId, tabIds: [tabId] })
}

export async function groupWindow(
  groupId: number | undefined
): Promise<number | undefined> {
  if (groupId === undefined) {
    return undefined
  }
  const group = await chrome.tabGroups.get(groupId).catch(() => null)
  return group?.windowId
}

/**
 * Closes the tabs in the group that piko opened, and hands the others, which
 * the user brought in, back.
 */
export async function clearGroup(
  groupId: number,
  opened: readonly number[]
): Promise<void> {
  const ids = idsOf(await groupTabs(groupId))
  const ours = ids.filter(id => opened.includes(id))
  if (ours.length > 0) {
    await chrome.tabs.remove(ours)
  }
  await ungroupTabs(ids.filter(id => !opened.includes(id)))
}

/** Closes the group if it holds only new tabs, and otherwise hands it back. */
export async function releaseGroup(groupId: number): Promise<void> {
  const tabs = await groupTabs(groupId)
  if (tabs.every(isNewTab)) {
    await clearGroup(groupId, idsOf(tabs))
    return
  }
  await ungroupTabs(idsOf(tabs))
}

export async function ungroupTabs(ids: number[]): Promise<void> {
  const [first, ...rest] = ids
  if (first !== undefined) {
    await chrome.tabs.ungroup([first, ...rest])
  }
}

export function idsOf(tabs: chrome.tabs.Tab[]): number[] {
  return tabs.flatMap(t => (t.id === undefined ? [] : [t.id]))
}
