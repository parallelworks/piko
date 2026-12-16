import {
  applyBlockRules,
  blockRules,
  isDeniedUrl,
  isHighRisk,
} from './blocking'
import { describeBrowser } from './browser'
import { HelperConnection, reconnectAlarm } from './connection'
import { detachDebugger, watchDebugger } from './debugger'
import {
  clearGroup,
  groupExists,
  groupTabs,
  groupTitle,
  groupWindow,
  idsOf,
  releaseGroup,
  ungroupTabs,
} from './groups'
import type { IndicatorCommand, PopupState, WorkerRequest } from './messages'
import { Logs } from './logs'
import { notifyState, sessionNotification } from './notify'
import { pick, pickerState } from './pick'
import type { Incoming, SessionState, ToolUseMessage } from './protocol'
import { Recorder } from './recorder'
import { type Session, Sessions } from './sessions'
import { runTool, SiteChanged } from './tools'
import { Uploads } from './uploads'

// Listeners register in the first turn of the worker, so the events that
// start a stopped worker reach them.

const sessions = new Sessions()
const loaded = sessions.load()
const logs = new Logs()
const recorder = new Recorder()
const uploads = new Uploads()
// Each session's messages run one at a time, so parallel tool calls don't each
// open a group or load into the same new tab.
const queues = new Map<string, Promise<void>>()
// The calls that wait or run, by piko connection and call, so piko can cancel
// one before it reaches the front of its session's queue.
const running = new Map<string, AbortController>()
const connection = new HelperConnection(
  msg => {
    // A file's parts come before its call, which may run first if they queue.
    if (msg.type === 'blob') {
      uploads.add(msg)
      return
    }
    if (msg.type === 'tool_use') {
      running.set(callKey(msg), new AbortController())
    }
    enqueue('session' in msg ? msg.session : '', () => handle(msg))
  },
  describeBrowser,
  // Every piko reached the extension through the helper.
  () => enqueue('', () => showStopped(sessions.stop(() => true)))
)
connection.connect()
watchDebugger({
  canceled: tabId => void stopFromTab(tabId),
  detached: tabId => logs.forget(tabId),
  event: (tabId, method, params) => logs.record(tabId, method, params),
})

chrome.alarms.onAlarm.addListener(alarm => {
  if (alarm.name === reconnectAlarm) {
    connection.connect()
  }
})

/** Hands a tab back to the user: no debugger, and no log of its page. */
async function letGo(tabId: number): Promise<void> {
  await detachDebugger(tabId)
  logs.forget(tabId)
}

function callKey(msg: { client: number; id: string }): string {
  return `${msg.client}:${msg.id}`
}

function enqueue(key: string, work: () => Promise<void>): void {
  const run = (queues.get(key) ?? loaded).then(work).catch(console.error)
  queues.set(key, run)
  void run.then(() => {
    if (queues.get(key) === run) {
      queues.delete(key)
    }
  })
}

async function handle(msg: Incoming): Promise<void> {
  switch (msg.type) {
    case 'session': {
      const before = sessions.get(msg.session)?.blockedSites
      await showState(msg.session, sessions.apply(msg))
      if (before && before.join() !== (msg.blockedSites ?? []).join()) {
        await keepSitesOut(sessions.get(msg.session))
      }
      return
    }
    case 'session_end':
      await endSession(msg.session, msg.reason)
      return
    case 'tool_use':
      await runCall(msg)
      return
    case 'cancel':
      running.get(callKey(msg))?.abort()
      return
    case 'client_closed':
      uploads.dropClient(msg.client)
      await showStopped(sessions.stop(s => s.client === msg.client))
      return
    case 'helper':
      return
  }
}

/** Runs a tool call and sends piko its result, unless piko canceled it first. */
async function runCall(msg: ToolUseMessage): Promise<void> {
  const reply = { type: 'tool_result', client: msg.client, id: msg.id } as const
  const call = callKey(msg)
  const abort = running.get(call) ?? new AbortController()
  try {
    if (abort.signal.aborted) {
      throw new Error('piko canceled the call.')
    }
    // A tool fails closed if the browser refuses the rules.
    const { result, tab, moved } = await runTool(msg, {
      sessions,
      syncBlocking: rebuildBlocking,
      logs,
      recorder,
      files: uploads.files(msg.client, msg.id),
      signal: abort.signal,
    })
    connection.send({
      ...reply,
      result: result ?? null,
      ...(tab && { tab }),
      ...(moved && { moved }),
    })
  } catch (e) {
    if (e instanceof SiteChanged) {
      const { message: error, code, tabId, host } = e
      connection.send({ ...reply, error, code, tabId, host })
    } else {
      const error = e instanceof Error ? e.message : String(e)
      connection.send({ ...reply, error })
    }
  } finally {
    running.delete(call)
    uploads.drop(msg.client, msg.id)
  }
}

/** Shows a session's state in its group's title, its pages and a notification. */
async function showState(id: string, previous: SessionState | undefined) {
  await syncBlocking()
  const session = sessions.get(id)
  if (session?.groupId === undefined || !(await groupExists(session.groupId))) {
    return
  }
  await chrome.tabGroups.update(session.groupId, {
    title: groupTitle(session.name, session.state),
  })
  for (const id of idsOf(await groupTabs(session.groupId))) {
    await sendIndicator(id, session)
  }
  await notifyState(session, previous)
}

/** Shows that the sessions' piko is gone, and lets go of their tabs. */
async function showStopped(previous: Session[]) {
  for (const session of previous) {
    if (session.groupId !== undefined) {
      for (const tabId of idsOf(await groupTabs(session.groupId))) {
        await letGo(tabId)
      }
    }
    await showState(session.id, session.state)
  }
}

/**
 * Takes the tabs on a page that the session may not show out of its group: a
 * tab the user drags in, or one on a site that piko's rules now deny. Returns
 * the tabs it took out.
 */
async function keepSitesOut(
  session: Session | undefined,
  tabIds?: number[]
): Promise<number[]> {
  if (session?.groupId === undefined) {
    return []
  }
  const tabs = (await groupTabs(session.groupId)).filter(
    t => tabIds === undefined || (t.id !== undefined && tabIds.includes(t.id))
  )
  const out = idsOf(
    tabs.filter(t => {
      const url = t.pendingUrl ?? t.url ?? ''
      return isHighRisk(url) || isDeniedUrl(url, session.blockedSites)
    })
  )
  await ungroupTabs(out)
  return out
}

async function endSession(id: string, reason: 'clear' | 'leave') {
  const session = sessions.get(id)
  if (!session) {
    return
  }
  if (session.groupId !== undefined && (await groupExists(session.groupId))) {
    for (const tabId of idsOf(await groupTabs(session.groupId))) {
      await letGo(tabId)
      await removeIndicator(tabId)
    }
    await (reason === 'clear'
      ? clearGroup(session.groupId, session.opened)
      : releaseGroup(session.groupId))
  }
  await chrome.notifications.clear(sessionNotification(id))
  recorder.clear(id)
  sessions.remove(id)
  await syncBlocking()
}

function sessionOfTab(tab: chrome.tabs.Tab | null): Session | undefined {
  return tab && tab.groupId >= 0 ? sessions.byGroup(tab.groupId) : undefined
}

// Cancel on the browser's bar detaches every tab at once; tell piko once.
const stopping = new Set<string>()

async function stopFromTab(tabId: number) {
  await loaded
  const session = sessionOfTab(await chrome.tabs.get(tabId).catch(() => null))
  if (!session || stopping.has(session.id)) {
    return
  }
  stopping.add(session.id)
  setTimeout(() => stopping.delete(session.id), 1000)
  connection.send({ type: 'stop', client: session.client, session: session.id })
}

async function sendIndicator(tabId: number, session: Session) {
  const command: IndicatorCommand = {
    type: 'indicator',
    state: session.state,
    chat: session.chatUrl !== undefined,
  }
  try {
    await chrome.scripting.executeScript({
      target: { tabId },
      files: ['content.js'],
    })
    await chrome.tabs.sendMessage(tabId, command)
  } catch {
    // Only web pages take the indicator.
  }
}

async function removeIndicator(tabId: number) {
  const command: IndicatorCommand = { type: 'indicator_remove' }
  await chrome.tabs.sendMessage(tabId, command).catch(() => undefined)
}

/** Opens the session in the web app, in a window that holds no session's group. */
async function openChat(tabId: number) {
  const url = sessionOfTab(
    await chrome.tabs.get(tabId).catch(() => null)
  )?.chatUrl
  if (!url) {
    return
  }
  const sessionWindows = new Set(
    await Promise.all(sessions.all().map(s => groupWindow(s.groupId)))
  )
  const windows = await chrome.windows.getAll({ windowTypes: ['normal'] })
  const other = windows.find(
    w => w.id !== undefined && !sessionWindows.has(w.id)
  )
  if (other?.id === undefined) {
    await chrome.windows.create({ url, focused: true })
    return
  }
  await chrome.tabs.create({ windowId: other.id, url, active: true })
  await chrome.windows.update(other.id, { focused: true })
}

let blocking = Promise.resolve()

/** Rules are rebuilt whole, one rebuild at a time, as groups gain and lose tabs. */
function rebuildBlocking(): Promise<void> {
  const run = blocking.then(async () => {
    const entries = []
    for (const s of sessions.all()) {
      if (s.groupId !== undefined && s.blockedSites.length > 0) {
        entries.push({
          sites: s.blockedSites,
          tabIds: idsOf(await groupTabs(s.groupId)),
        })
      }
    }
    await applyBlockRules(blockRules(entries))
  })
  blocking = run.catch(() => undefined)
  return run
}

function syncBlocking(): Promise<void> {
  return rebuildBlocking().catch(console.error)
}

chrome.tabs.onUpdated.addListener((tabId, change, tab) => {
  void loaded.then(async () => {
    const session = sessionOfTab(tab)
    if (change.url && session && isHighRisk(change.url)) {
      await chrome.tabs.update(tabId, { url: 'about:blank' })
      return
    }
    if (change.groupId !== undefined) {
      if (session && (await keepSitesOut(session, [tabId])).length === 0) {
        await sendIndicator(tabId, session)
      } else if (!session) {
        await removeIndicator(tabId)
        await letGo(tabId)
      }
      await syncBlocking()
    } else if (change.status === 'complete' && session) {
      await sendIndicator(tabId, session)
    }
  })
})

// A page in a session's tab can open a tab into the group: the session's, as
// the tabs piko opens are. Its first page loads before the rules cover the
// tab, so a denied one is sent away.
chrome.tabs.onCreated.addListener(tab => {
  void loaded.then(() => {
    const session = sessionOfTab(tab)
    if (session && tab.id !== undefined) {
      sessions.addOpened(session.id, tab.id)
    }
    if (session?.blockedSites.length) {
      return syncBlocking()
    }
    return undefined
  })
})

// A frame too: the rules may not cover a new tab yet.
chrome.webNavigation.onCommitted.addListener(({ tabId, url }) => {
  void loaded.then(async () => {
    const session = sessionOfTab(await chrome.tabs.get(tabId).catch(() => null))
    if (session && isDeniedUrl(url, session.blockedSites)) {
      await chrome.tabs.update(tabId, { url: 'about:blank' })
    }
  })
})

chrome.tabGroups.onRemoved.addListener(group => {
  void loaded.then(() => sessions.forgetGroup(group.id))
})

chrome.notifications.onClicked.addListener(id => {
  void loaded.then(async () => {
    const session = sessions.all().find(s => sessionNotification(s.id) === id)
    const windowId = await groupWindow(session?.groupId)
    if (windowId !== undefined) {
      await chrome.windows.update(windowId, { focused: true })
    }
  })
})

chrome.runtime.onMessage.addListener((msg: WorkerRequest, sender, reply) => {
  const tabId = sender.tab?.id
  switch (msg.type) {
    case 'indicator_stop':
      if (tabId !== undefined) {
        void stopFromTab(tabId)
      }
      return false
    case 'indicator_open_chat':
      if (tabId !== undefined) {
        void openChat(tabId)
      }
      return false
    case 'picker':
    case 'picker_pick': {
      // Only the picker's own page: no web page has its address.
      const windowId = sender.url?.startsWith(
        chrome.runtime.getURL('picker.html')
      )
        ? sender.tab?.windowId
        : undefined
      if (windowId === undefined) {
        return false
      }
      if (msg.type === 'picker') {
        reply(pickerState(windowId))
      } else {
        pick(windowId, msg.tabId)
      }
      return false
    }
    case 'popup':
      // Only the popup, which has no tab, may list the sessions.
      if (sender.tab) {
        return false
      }
      void loaded.then(() =>
        reply({
          status: connection.status,
          helperVersion: connection.helperVersion,
          sessions: sessions.all().map(s => ({ name: s.name, state: s.state })),
        } satisfies PopupState)
      )
      return true
  }
})
