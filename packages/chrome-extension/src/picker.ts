import type { PickerState, WorkerRequest } from './messages'

function hostOf(url: string): string {
  try {
    return new URL(url).host
  } catch {
    return url
  }
}

function span(className: string, text: string): HTMLSpanElement {
  const node = document.createElement('span')
  node.className = className
  node.textContent = text
  return node
}

async function render(): Promise<void> {
  const request: WorkerRequest = { type: 'picker' }
  const state: PickerState | undefined =
    await chrome.runtime.sendMessage(request)
  if (!state) {
    window.close()
    return
  }
  document.getElementById('session')!.textContent = state.session
  document.getElementById('hint')!.textContent = state.hint
  document.getElementById('tabs')!.replaceChildren(
    ...state.offers.map(offer => {
      const button = document.createElement('button')
      button.type = 'button'
      button.setAttribute('data-tab', String(offer.tabId))
      button.append(
        span('title', offer.title || offer.url),
        span('host', hostOf(offer.url))
      )
      button.addEventListener('click', () => {
        const pick: WorkerRequest = { type: 'picker_pick', tabId: offer.tabId }
        void chrome.runtime.sendMessage(pick)
      })
      const item = document.createElement('li')
      item.append(button)
      return item
    })
  )
}

document
  .getElementById('cancel')!
  .addEventListener('click', () => window.close())
void render()
