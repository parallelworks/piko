import type { PickerState } from './messages'

interface Picker {
  state: PickerState
  choose(tabId: number): void
}

/** The tab pickers that wait for the user, by their window. */
const pickers = new Map<number, Picker>()

/**
 * Shows the user the tabs that state offers, in a window of its own, and
 * returns the one they pick. It fails when they close the window, after a
 * minute, or when piko cancels the call.
 */
export async function pickTab(
  state: PickerState,
  signal: AbortSignal
): Promise<number> {
  const window = await chrome.windows.create({
    url: 'picker.html',
    type: 'popup',
    width: 480,
    height: 600,
    focused: true,
  })
  const windowId = window?.id
  if (windowId === undefined) {
    throw new Error('The browser opened no window for the tab picker.')
  }
  const done = new AbortController()
  try {
    return await new Promise<number>((resolve, reject) => {
      const fail = (message: string) => () => reject(new Error(message))
      const timer = setTimeout(
        fail("The user didn't pick a tab within a minute."),
        60_000
      )
      const closed = (id: number) => {
        if (id === windowId) {
          reject(new Error('The user closed the tab picker without a pick.'))
        }
      }
      chrome.windows.onRemoved.addListener(closed)
      done.signal.addEventListener('abort', () => {
        clearTimeout(timer)
        chrome.windows.onRemoved.removeListener(closed)
      })
      signal.addEventListener('abort', fail('piko canceled the call.'), {
        signal: done.signal,
      })
      if (signal.aborted) {
        fail('piko canceled the call.')()
      }
      pickers.set(windowId, { state, choose: resolve })
    })
  } finally {
    done.abort()
    pickers.delete(windowId)
    await chrome.windows.remove(windowId).catch(() => undefined)
  }
}

/** What the picker in windowId shows, or undefined if no picker waits there. */
export function pickerState(windowId: number): PickerState | undefined {
  return pickers.get(windowId)?.state
}

/** Takes the user's pick in windowId's picker, if the picker offered it. */
export function pick(windowId: number, tabId: number): void {
  const picker = pickers.get(windowId)
  if (picker?.state.offers.some(o => o.tabId === tabId)) {
    picker.choose(tabId)
  }
}
