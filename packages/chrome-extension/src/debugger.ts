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

/** canceled runs for each tab when the user cancels on the browser's bar. */
export function watchDebugger(canceled: (tabId: number) => void): void {
  chrome.debugger.onDetach.addListener(({ tabId }, reason) => {
    if (tabId !== undefined && reason === 'canceled_by_user') {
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

export async function attachDebugger(tabId: number): Promise<void> {
  const tab = await chrome.tabs.get(tabId)
  if (!isWebUrl(tab.pendingUrl ?? tab.url ?? '')) {
    throw new Error('piko acts only on http and https pages.')
  }
  try {
    await chrome.debugger.attach({ tabId }, '1.3')
  } catch (e) {
    if (!String(e).includes('already attached')) {
      throw e
    }
  }
  await chrome.debugger.sendCommand({ tabId }, 'Page.enable')
}

/**
 * A restarted service worker doesn't know which tabs it attached to, so this
 * tries every tab it's given.
 */
export async function detachDebugger(tabId: number): Promise<void> {
  await chrome.debugger.detach({ tabId }).catch(() => undefined)
}
