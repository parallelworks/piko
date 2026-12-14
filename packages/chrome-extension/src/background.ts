import { applyBlockRules, blockRules, isHighRisk } from './blocking'
import { describeBrowser } from './browser'
import { HelperConnection, reconnectAlarm } from './connection'
import { Debuggers } from './debugger'
import {
  closeGroup,
  groupExists,
  groupTabs,
  groupTitle,
  idsOf,
  releaseGroup,
} from './groups'
import type { IndicatorCommand, PopupState, WorkerRequest } from './messages'
import { notifyState, sessionNotification } from './notify'
import type { Incoming, SessionState } from './protocol'
import { type Session, Sessions } from './sessions'
import { runTool } from './tools'

// Listeners register in the first turn of the worker, so the events that
// start a stopped worker reach them.

const sessions = new Sessions()
const loaded = sessions.load()
const debuggers = new Debuggers(tabId => void stopFromTab(tabId))
const connection = new HelperConnection(
  msg => void loaded.then(() => handle(msg)),
  describeBrowser
)
connection.connect()

chrome.alarms.onAlarm.addListener(alarm => {
  if (alarm.name === reconnectAlarm) {
    connection.connect()
  }
})

const toolContext = {
  sessions,
  debuggers,
  syncBlocking,
}

async function handle(msg: Incoming): Promise<void> {
  switch (msg.type) {
    case 'session':
      await showState(msg.session, sessions.apply(msg))
      return
    case 'session_end':
      await endSession(msg.session, msg.reason)
      return
    case 'tool_use': {
      try {
        const result = await runTool(msg, toolContext)
        connection.send({
          type: 'tool_result',
          client: msg.client,
          id: msg.id,
          result,
        })
      } catch (e) {
        const error = e instanceof Error ? e.message : String(e)
        connection.send({
          type: 'tool_result',
          client: msg.client,
          id: msg.id,
          error,
        })
      }
      await syncBlocking()
      return
    }
    case 'client_closed':
      for (const session of sessions.stopClient(msg.client)) {
        await showState(session.id, session.state)
      }
      return
    case 'helper':
      return
  }
}

/** Shows a session's state in its group's title, its pages and a notification. */
async function showState(id: string, previous: SessionState | undefined) {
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
  await syncBlocking()
}

async function endSession(id: string, reason: 'clear' | 'leave') {
  const session = sessions.get(id)
  if (!session) {
    return
  }
  if (session.groupId !== undefined && (await groupExists(session.groupId))) {
    for (const tabId of idsOf(await groupTabs(session.groupId))) {
      await debuggers.detach(tabId)
      await removeIndicator(tabId)
    }
    await (reason === 'clear' ? closeGroup : releaseGroup)(session.groupId)
  }
  await chrome.notifications.clear(sessionNotification(id))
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
  const sessionWindows = new Set(sessions.all().map(s => s.windowId))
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
function syncBlocking(): Promise<void> {
  blocking = blocking
    .then(async () => {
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
    .catch(() => undefined)
  return blocking
}

chrome.tabs.onUpdated.addListener((tabId, change, tab) => {
  void loaded.then(async () => {
    const session = sessionOfTab(tab)
    if (change.url && session && isHighRisk(change.url)) {
      await chrome.tabs.update(tabId, { url: 'about:blank' })
      return
    }
    if (change.groupId !== undefined) {
      await (session ? sendIndicator(tabId, session) : removeIndicator(tabId))
      await syncBlocking()
    } else if (change.status === 'complete' && session) {
      await sendIndicator(tabId, session)
    }
  })
})

// A page in a session's tab can open another tab into the group. Its first
// load starts as the browser creates it, so cover it as soon as it exists.
chrome.tabs.onCreated.addListener(() => {
  void loaded.then(() => {
    if (sessions.all().some(s => s.blockedSites.length > 0)) {
      return syncBlocking()
    }
    return undefined
  })
})

chrome.tabGroups.onRemoved.addListener(group => {
  void loaded.then(() => sessions.forgetGroup(group.id))
})

chrome.notifications.onClicked.addListener(id => {
  void loaded.then(async () => {
    const session = sessions.all().find(s => sessionNotification(s.id) === id)
    if (session?.windowId !== undefined) {
      await chrome.windows.update(session.windowId, { focused: true })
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
    case 'popup':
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
