import type { PopupState, WorkerRequest } from './messages'

const statusText: Record<PopupState['status'], string> = {
  connected: 'Connected to piko on this computer.',
  connecting: 'Connecting to piko…',
  no_helper:
    "piko isn't set up on this computer yet. Start piko with --chrome to connect this browser.",
  disconnected: "Lost the connection to piko's helper. Reconnecting…",
}

const stateText: Record<PopupState['sessions'][number]['state'], string> = {
  working: 'working',
  needs_input: 'needs input',
  done: 'done',
  stopped: 'stopped',
}

async function render(): Promise<void> {
  const request: WorkerRequest = { type: 'popup' }
  const state: PopupState = await chrome.runtime.sendMessage(request)
  const status = document.getElementById('status')!
  status.textContent = statusText[state.status]
  if (state.status === 'connected' && state.helperVersion) {
    status.title = `Helper ${state.helperVersion}`
  }
  const list = document.getElementById('sessions')!
  list.replaceChildren(
    ...state.sessions.map(session => {
      const item = document.createElement('li')
      const name = document.createElement('span')
      name.textContent = session.name
      const label = document.createElement('span')
      label.className = 'state'
      label.textContent = stateText[session.state]
      item.append(name, label)
      return item
    })
  )
  if (state.sessions.length === 0) {
    const item = document.createElement('li')
    item.textContent = 'No piko session uses this browser.'
    list.append(item)
  }
}

void render()
