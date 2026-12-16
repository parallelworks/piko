import {
  type IndicatorCommand,
  type IndicatorUpdate,
  indicatorText,
} from './messages'

// The indicator in a page that a piko session acts on: a border, and a pill
// with the session's state, Stop, Open chat, and a control that moves it.

type Position = 'top' | 'bottom'

const positionKey = 'indicatorPosition'

const stateColors: Record<IndicatorUpdate['state'], string> = {
  working: '#1f6feb',
  needs_input: '#d97706',
  done: '#16a34a',
  stopped: '#6b7280',
}

const css = `
:host { all: initial; }
.frame {
  position: fixed; inset: 0; pointer-events: none; z-index: 2147483647;
  box-shadow: inset 0 0 0 3px var(--color);
}
.pill {
  position: fixed; left: 50%; transform: translateX(-50%); z-index: 2147483647;
  display: flex; align-items: center; gap: 8px; padding: 6px 8px 6px 14px;
  border-radius: 999px; background: #111827; color: #fff;
  font: 13px/1.2 system-ui, sans-serif; box-shadow: 0 2px 8px rgb(0 0 0 / 0.3);
}
.pill[data-position='top'] { top: 12px; }
.pill[data-position='bottom'] { bottom: 12px; }
.dot { width: 8px; height: 8px; border-radius: 50%; background: var(--color); }
button {
  all: unset; cursor: pointer; padding: 3px 10px; border-radius: 999px;
  background: rgb(255 255 255 / 0.12); color: #fff; font: inherit;
}
button:hover { background: rgb(255 255 255 / 0.24); }
button[hidden] { display: none; }
`

declare global {
  interface Window {
    __pikoIndicator?: true
  }
}

function el<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  className: string,
  text = ''
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag)
  node.className = className
  node.textContent = text
  return node
}

// Out of the page's tab order, so that keys piko presses never reach them.
function button(className: string, text: string): HTMLButtonElement {
  const node = el('button', className, text)
  node.type = 'button'
  node.tabIndex = -1
  return node
}

function mount(): void {
  const host = document.createElement('piko-indicator')
  const root = host.attachShadow({ mode: 'closed' })
  const style = document.createElement('style')
  style.textContent = css
  const frame = el('div', 'frame')
  const pill = el('div', 'pill')
  pill.setAttribute('role', 'status')
  const text = el('span', 'text')
  const stop = button('stop', 'Stop')
  const chat = button('chat', 'Open chat')
  const move = button('move', '')
  pill.append(el('span', 'dot'), text, stop, chat, move)
  root.append(style, frame, pill)

  let position: Position = 'top'
  const place = (next: Position) => {
    position = next
    pill.setAttribute('data-position', next)
    move.textContent = next === 'top' ? '↓' : '↑'
    move.setAttribute(
      'aria-label',
      next === 'top' ? 'Move to the bottom' : 'Move to the top'
    )
  }
  place(position)
  void chrome.storage.local.get(positionKey).then(stored => {
    if (stored[positionKey] === 'bottom') {
      place('bottom')
    }
  })

  stop.addEventListener('click', () => {
    void chrome.runtime.sendMessage({ type: 'indicator_stop' })
  })
  chat.addEventListener('click', () => {
    void chrome.runtime.sendMessage({ type: 'indicator_open_chat' })
  })
  move.addEventListener('click', () => {
    place(position === 'top' ? 'bottom' : 'top')
    void chrome.storage.local.set({ [positionKey]: position })
  })

  const render = (update: IndicatorUpdate) => {
    host.style.setProperty('--color', stateColors[update.state])
    text.textContent = indicatorText(update.state)
    stop.hidden = update.state !== 'working' && update.state !== 'needs_input'
    chat.hidden = !update.chat
    if (!host.isConnected) {
      document.documentElement.append(host)
    }
  }

  const onCommand = (command: IndicatorCommand) => {
    if (command.type === 'indicator') {
      render(command)
    } else {
      host.remove()
      chrome.runtime.onMessage.removeListener(onCommand)
      delete window.__pikoIndicator
    }
  }
  chrome.runtime.onMessage.addListener(onCommand)
}

if (!window.__pikoIndicator) {
  window.__pikoIndicator = true
  mount()
}
