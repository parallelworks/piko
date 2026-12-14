/**
 * A dialog left open stops the page, and every call on it, until someone
 * answers. Accept those that only inform and dismiss those that ask.
 */
export function acceptsDialog(type: string): boolean {
  return type === 'alert' || type === 'beforeunload'
}

export function isWebUrl(url: string): boolean {
  return url.startsWith('https://') || url.startsWith('http://')
}

/** The extension's debugger attachments, one for each tab it acts on. */
export class Debuggers {
  #attached = new Set<number>()

  /** canceled runs for each tab when the user cancels on the browser's bar. */
  constructor(canceled: (tabId: number) => void) {
    chrome.debugger.onDetach.addListener(({ tabId }, reason) => {
      if (tabId === undefined) {
        return
      }
      this.#attached.delete(tabId)
      if (reason === 'canceled_by_user') {
        canceled(tabId)
      }
    })
    chrome.debugger.onEvent.addListener(({ tabId }, method, params) => {
      if (tabId !== undefined && method === 'Page.javascriptDialogOpening') {
        const { type } = params as { type: string }
        void chrome.debugger.sendCommand(
          { tabId },
          'Page.handleJavaScriptDialog',
          { accept: acceptsDialog(type) }
        )
      }
    })
  }

  async attach(tabId: number): Promise<void> {
    if (this.#attached.has(tabId)) {
      return
    }
    const tab = await chrome.tabs.get(tabId)
    if (!isWebUrl(tab.pendingUrl ?? tab.url ?? '')) {
      throw new Error('piko acts only on http and https pages.')
    }
    try {
      await chrome.debugger.attach({ tabId }, '1.3')
    } catch (e) {
      // A restarted service worker forgets the tabs it attached to.
      if (!String(e).includes('already attached')) {
        throw e
      }
    }
    this.#attached.add(tabId)
    await chrome.debugger.sendCommand({ tabId }, 'Page.enable')
  }

  async detach(tabId: number): Promise<void> {
    if (!this.#attached.delete(tabId)) {
      return
    }
    try {
      await chrome.debugger.detach({ tabId })
    } catch {
      // The tab closed first.
    }
  }
}
