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

const stateLabels: Record<SessionState, string> = {
  working: 'working',
  needs_input: 'needs input',
  done: 'done',
  stopped: 'stopped',
}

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

/** Opens a window that holds the new group and one new tab. */
export async function openGroup(
  title: string,
  color: Color
): Promise<{ groupId: number; windowId: number }> {
  const window = await chrome.windows.create({ focused: true })
  const tabId = window?.tabs?.[0]?.id
  if (window?.id === undefined || tabId === undefined) {
    throw new Error('The browser opened no window for the session.')
  }
  const groupId = await chrome.tabs.group({
    tabIds: [tabId],
    createProperties: { windowId: window.id },
  })
  await chrome.tabGroups.update(groupId, { title, color })
  return { groupId, windowId: window.id }
}

export async function closeGroup(groupId: number): Promise<void> {
  const ids = idsOf(await groupTabs(groupId))
  if (ids.length > 0) {
    await chrome.tabs.remove(ids)
  }
}

/** Closes the group if it holds only new tabs, and otherwise hands it back. */
export async function releaseGroup(groupId: number): Promise<void> {
  const tabs = await groupTabs(groupId)
  if (tabs.every(isNewTab)) {
    await closeGroup(groupId)
    return
  }
  const [first, ...rest] = idsOf(tabs)
  if (first !== undefined) {
    await chrome.tabs.ungroup([first, ...rest])
  }
}

export function idsOf(tabs: chrome.tabs.Tab[]): number[] {
  return tabs.flatMap(t => (t.id === undefined ? [] : [t.id]))
}
