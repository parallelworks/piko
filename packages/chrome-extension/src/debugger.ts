/**
 * A dialog left open stops the page, and every call on it, until someone
 * answers. Accept those that only inform and dismiss those that ask.
 */
export function acceptsDialog(type: string): boolean {
  return type === 'alert' || type === 'beforeunload'
}

/**
 * The DevTools methods that the extension calls, and the only ones it can: no
 * message names a method, and none outside this list runs.
 */
const methods = [
  'Page.enable',
  'Page.handleJavaScriptDialog',
  'Page.getNavigationHistory',
  'Page.navigateToHistoryEntry',
  'Page.getLayoutMetrics',
  'Page.captureScreenshot',
  'Accessibility.getFullAXTree',
  'DOM.getDocument',
  'DOM.describeNode',
  'DOM.scrollIntoViewIfNeeded',
  'DOM.getContentQuads',
  'DOM.getNodeForLocation',
  'DOM.resolveNode',
  'Input.dispatchMouseEvent',
  'Input.dispatchKeyEvent',
  'Input.insertText',
  'Input.setInterceptDrags',
  'Input.dispatchDragEvent',
  'Runtime.enable',
  'Runtime.evaluate',
  'Runtime.callFunctionOn',
  'Log.enable',
  'Network.enable',
] as const

export type Method = (typeof methods)[number]

export function cdp<T>(
  tabId: number,
  method: Method,
  params?: object
): Promise<T> {
  if (!(methods as readonly string[]).includes(method)) {
    return Promise.reject(new Error(`The extension doesn't call ${method}.`))
  }
  return chrome.debugger.sendCommand({ tabId }, method, params) as Promise<T>
}

export function isWebUrl(url: string): boolean {
  return url.startsWith('https://') || url.startsWith('http://')
}

/**
 * canceled runs for each tab when the user cancels on the browser's bar,
 * detached for each tab the debugger leaves, and event for each of its pages'
 * events.
 */
export function watchDebugger(handlers: {
  canceled(tabId: number): void
  detached(tabId: number): void
  event(tabId: number, method: string, params: unknown): void
}): void {
  chrome.debugger.onDetach.addListener(({ tabId }, reason) => {
    if (tabId === undefined) {
      return
    }
    handlers.detached(tabId)
    if (reason === 'canceled_by_user') {
      handlers.canceled(tabId)
    }
  })
  chrome.debugger.onEvent.addListener(({ tabId }, method, params) => {
    if (tabId === undefined) {
      return
    }
    if (method === 'Page.javascriptDialogOpening') {
      const { type } = params as { type: string }
      void cdp(tabId, 'Page.handleJavaScriptDialog', {
        accept: acceptsDialog(type),
      })
    }
    handlers.event(tabId, method, params)
  })
}

export async function attachDebugger(tabId: number): Promise<chrome.tabs.Tab> {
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
  // Runtime, Log and Network feed the tab's console and network log.
  for (const domain of [
    'Page.enable',
    'Runtime.enable',
    'Log.enable',
    'Network.enable',
  ] as const) {
    await cdp(tabId, domain)
  }
  // Page.enable reports only later moves: read the page that the tab shows now.
  return chrome.tabs.get(tabId)
}

/**
 * A restarted service worker doesn't know which tabs it attached to, so this
 * tries every tab it's given.
 */
export async function detachDebugger(tabId: number): Promise<void> {
  await chrome.debugger.detach({ tabId }).catch(() => undefined)
}
