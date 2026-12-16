import {
  choiceInput,
  numberInput,
  optionalString,
  type Point,
  pointInput,
  stringInput,
} from './args'
import { siteOf } from './blocking'
import { cdp } from './debugger'
import { type KeyPress, parseKeys } from './keys'
import {
  callOnNode,
  checkHit,
  checkPoint,
  elementPoint,
  showElement,
  viewCenter,
} from './page'
import type { ToolUseMessage } from './protocol'
import { Acted } from './recorder'
import { cut, nodeOf } from './snapshot'

// The tools that act on a tab's page, as a person would with a mouse and a
// keyboard. Each returns what it did, and its mark for a recording, which shows
// no text that piko typed.

const clicks = {
  left: ['Clicked', 1],
  right: ['Right-clicked', 1],
  double: ['Double-clicked', 2],
  triple: ['Triple-clicked', 3],
} as const

export async function click(
  tabId: number,
  msg: ToolUseMessage
): Promise<Acted> {
  const kind = choiceInput(msg, 'click', ['left', 'right', 'double', 'triple'])
  const modifiers = modifiersInput(msg, 'modifiers')
  const { point, at, node } = await target(tabId, msg)
  const hit = await checkPoint(tabId, point)
  if (node !== undefined) {
    await checkHit(tabId, node, hit)
  }
  const button = kind === 'right' ? 'right' : 'left'
  const [done, count] = clicks[kind]
  await mouse(tabId, 'mouseMoved', point, { modifiers })
  for (let clickCount = 1; clickCount <= count; clickCount++) {
    const press = { button, clickCount, modifiers }
    await mouse(tabId, 'mousePressed', point, {
      ...press,
      buttons: button === 'right' ? 2 : 1,
    })
    await mouse(tabId, 'mouseReleased', point, press)
  }
  return new Acted(`${done} ${at}.`, { label: done, point })
}

export async function hover(
  tabId: number,
  msg: ToolUseMessage
): Promise<Acted> {
  const { point, at } = await target(tabId, msg)
  await mouse(tabId, 'mouseMoved', point)
  return new Acted(`Moved the pointer to ${at}.`, { label: 'Pointed', point })
}

export async function type(tabId: number, msg: ToolUseMessage): Promise<Acted> {
  await cdp(tabId, 'Input.insertText', { text: stringInput(msg, 'text') })
  return new Acted('Typed the text.', { label: 'Typed' })
}

export async function pressKeys(
  tabId: number,
  msg: ToolUseMessage,
  site: string
): Promise<Acted> {
  const keys = stringInput(msg, 'keys')
  const repeat = numberInput(msg, 'repeat', 1, 100)
  if (!Number.isInteger(repeat)) {
    throw new Error('repeat is a whole number.')
  }
  const { os } = await chrome.runtime.getPlatformInfo()
  const presses = parseKeys(keys, os === 'mac')
  const total = presses.length * repeat
  for (let pressed = 0; pressed < total; pressed++) {
    // A key can load another site's page, which no later key may reach.
    if (siteOf((await chrome.tabs.get(tabId)).url ?? '') !== site) {
      return new Acted(
        `Pressed ${pressed} of ${total} keys, then the tab left ${site}.`,
        { label: 'Pressed keys' }
      )
    }
    await press(tabId, presses[pressed % presses.length]!)
  }
  return new Acted(
    repeat === 1 ? `Pressed ${keys}.` : `Pressed ${keys} ${repeat} times.`,
    { label: 'Pressed keys' }
  )
}

async function press(tabId: number, p: KeyPress): Promise<void> {
  await cdp(tabId, 'Input.dispatchKeyEvent', {
    type: p.text === undefined ? 'rawKeyDown' : 'keyDown',
    ...p,
  })
  await cdp(tabId, 'Input.dispatchKeyEvent', {
    type: 'keyUp',
    key: p.key,
    code: p.code,
    windowsVirtualKeyCode: p.windowsVirtualKeyCode,
    modifiers: p.modifiers,
  })
}

const scrolls = {
  down: [0, 1],
  up: [0, -1],
  right: [1, 0],
  left: [-1, 0],
} as const

export async function scroll(
  tabId: number,
  msg: ToolUseMessage
): Promise<Acted> {
  const ref = optionalString(msg, 'ref')
  if (ref !== undefined) {
    await showElement(tabId, ref)
    return new Acted(`Scrolled ${ref} into view.`, { label: 'Scrolled' })
  }
  const direction = choiceInput(msg, 'direction', [
    'down',
    'up',
    'right',
    'left',
  ])
  const pixels = numberInput(msg, 'amount', 3, 50) * 100
  const point = pointInput(msg, 'coordinate') ?? (await viewCenter(tabId))
  const [x, y] = scrolls[direction]
  await mouse(tabId, 'mouseWheel', point, {
    deltaX: x * pixels,
    deltaY: y * pixels,
  })
  return new Acted(
    `Scrolled ${direction} ${pixels} pixels at ${shown(point)}.`,
    { label: `Scrolled ${direction}`, point }
  )
}

/**
 * Presses at from, moves to to, and lets go. A page's own drag and drop runs
 * through the browser's drag events, which the browser hands to piko rather
 * than to the computer, so no real drag starts.
 */
export async function drag(tabId: number, msg: ToolUseMessage): Promise<Acted> {
  const from = pointInput(msg, 'from')
  const to = pointInput(msg, 'to')
  if (!from || !to) {
    throw new Error('BrowserDrag needs from and to.')
  }
  await checkPoint(tabId, from)
  await checkPoint(tabId, to)
  let dragged: unknown
  const intercepted = (
    source: chrome.debugger.Debuggee,
    method: string,
    params?: object
  ) => {
    if (source.tabId === tabId && method === 'Input.dragIntercepted') {
      dragged = (params as { data: unknown }).data
    }
  }
  chrome.debugger.onEvent.addListener(intercepted)
  await cdp(tabId, 'Input.setInterceptDrags', { enabled: true })
  try {
    const held = { button: 'left', buttons: 1 }
    await mouse(tabId, 'mouseMoved', from)
    await mouse(tabId, 'mousePressed', from, { ...held, clickCount: 1 })
    const steps = 10
    for (let i = 1; i <= steps; i++) {
      const at = from.map((v, axis) => v + ((to[axis]! - v) * i) / steps)
      await mouse(tabId, 'mouseMoved', at as Point, held)
    }
    if (dragged !== undefined) {
      for (const type of ['dragEnter', 'dragOver', 'drop']) {
        await cdp(tabId, 'Input.dispatchDragEvent', {
          type,
          x: to[0],
          y: to[1],
          data: dragged,
        })
      }
    }
    await mouse(tabId, 'mouseReleased', to, { button: 'left', clickCount: 1 })
  } finally {
    chrome.debugger.onEvent.removeListener(intercepted)
    await cdp(tabId, 'Input.setInterceptDrags', { enabled: false })
  }
  return new Acted(`Dragged from ${shown(from)} to ${shown(to)}.`, {
    label: 'Dragged',
    point: from,
    to,
  })
}

// Runs in the page, on the element: piko's own code, never the model's.
const fillField = `function (value) {
  if (this.disabled) return 'disabled'
  if (this instanceof HTMLSelectElement) {
    const option = [...this.options].find(o => o.value === value || o.text.trim() === value)
    if (!option) return 'no_option'
    this.value = option.value
  } else if (this instanceof HTMLInputElement && (this.type === 'checkbox' || this.type === 'radio')) {
    if (value !== 'true' && value !== 'false') return 'not_boolean'
    if (this.type === 'radio' && value === 'false') return 'radio_off'
    if (this.checked !== (value === 'true')) this.click()
    return 'ok'
  } else if (this instanceof HTMLInputElement || this instanceof HTMLTextAreaElement) {
    if (this.readOnly) return 'read_only'
    // The prototype's setter, as typing does, so that frameworks see the change.
    const proto = this instanceof HTMLInputElement ? HTMLInputElement.prototype : HTMLTextAreaElement.prototype
    Object.getOwnPropertyDescriptor(proto, 'value').set.call(this, value)
    if (this.value !== value) return 'rejected'
  } else {
    return 'not_field'
  }
  this.dispatchEvent(new Event('input', { bubbles: true }))
  this.dispatchEvent(new Event('change', { bubbles: true }))
  return 'ok'
}`

const fillRefusals: Record<string, (ref: string, value: string) => string> = {
  disabled: ref => `${ref} is disabled.`,
  read_only: ref => `${ref} is read-only.`,
  no_option: (ref, value) => `${ref} has no option ${JSON.stringify(value)}.`,
  not_boolean: ref =>
    `${ref} is a checkbox or radio button: its value is "true" or "false".`,
  radio_off: ref =>
    `${ref} is a radio button: fill another one in its group to turn it off.`,
  rejected: (ref, value) => `${ref} didn't take ${JSON.stringify(value)}.`,
  not_field: ref =>
    `${ref} isn't a text field, select, checkbox or radio button. Click it, then use BrowserType.`,
}

export async function fill(tabId: number, msg: ToolUseMessage): Promise<Acted> {
  const ref = stringInput(msg, 'ref')
  const value = stringInput(msg, 'value')
  const done = await callOnNode(tabId, nodeOf(ref), fillField, [value])
  if (done !== 'ok') {
    const refusal = fillRefusals[String(done)]
    throw new Error(
      refusal ? refusal(ref, value) : `piko couldn't fill ${ref}.`
    )
  }
  return new Acted(`Set ${ref} to ${JSON.stringify(value)}.`, {
    label: `Filled ${ref}`,
  })
}

/** The page's words: a single call returns them as its result; a batch stops. */
export class CodeThrew extends Error {}

interface Evaluation {
  result: { type: string; value?: unknown; description?: string }
  exceptionDetails?: { text: string; exception?: { description?: string } }
}

const codeTime = 30_000

/**
 * Runs the call's code in the page, as the browser's console does: the last
 * expression is the result, and a top-level await waits.
 */
export async function evaluate(
  tabId: number,
  msg: ToolUseMessage,
  signal: AbortSignal
): Promise<string> {
  const run = cdp<Evaluation>(tabId, 'Runtime.evaluate', {
    expression: stringInput(msg, 'code'),
    replMode: true,
    awaitPromise: true,
    returnByValue: true,
    // A loop that never yields holds the page, and every later call on it.
    // The browser stops it after piko gives up, which words the error.
    timeout: codeTime + 1_000,
  })
  const stop = new AbortController()
  const late = sleep(codeTime, AbortSignal.any([signal, stop.signal])).then(
    () => {
      throw new Error("The code didn't finish within 30 seconds.")
    }
  )
  try {
    const { result, exceptionDetails } = await Promise.race([run, late])
    if (exceptionDetails) {
      throw new CodeThrew(
        `The code threw: ${exceptionDetails.exception?.description ?? exceptionDetails.text}`
      )
    }
    return cut(valueText(result), 40_000, 'Return a smaller value.')
  } finally {
    stop.abort()
  }
}

function valueText(result: Evaluation['result']): string {
  if (typeof result.value === 'string') {
    return result.value
  }
  if (result.value !== undefined) {
    return JSON.stringify(result.value)
  }
  return result.description ?? result.type
}

export async function wait(
  msg: ToolUseMessage,
  signal: AbortSignal
): Promise<string> {
  const seconds = numberInput(msg, 'seconds', undefined, 10)
  await sleep(seconds * 1000, signal)
  return `Waited ${seconds} seconds.`
}

/** Resolves after ms, or fails when piko cancels the call first. */
function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const canceled = () => {
      clearTimeout(timer)
      reject(new Error('piko canceled the call.'))
    }
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', canceled)
      resolve()
    }, ms)
    if (signal.aborted) {
      canceled()
    } else {
      signal.addEventListener('abort', canceled, { once: true })
    }
  })
}

/** Where the call acts: its ref's element, or its coordinate. */
async function target(
  tabId: number,
  msg: ToolUseMessage
): Promise<{ point: Point; at: string; node?: number }> {
  const ref = optionalString(msg, 'ref')
  const coordinate = pointInput(msg, 'coordinate')
  if (ref !== undefined && coordinate === undefined) {
    const point = await elementPoint(tabId, ref)
    return { point, at: `${ref} at ${shown(point)}`, node: nodeOf(ref) }
  }
  if (coordinate !== undefined && ref === undefined) {
    return { point: coordinate, at: shown(coordinate) }
  }
  throw new Error(`${msg.tool} takes a ref or a coordinate.`)
}

const modifierBits = { alt: 1, ctrl: 2, meta: 4, shift: 8 } as const

function modifiersInput(msg: ToolUseMessage, name: string): number {
  const value = msg.input[name] ?? []
  if (
    !Array.isArray(value) ||
    !value.every(m => typeof m === 'string' && m in modifierBits)
  ) {
    throw new Error(`${name} lists "alt", "ctrl", "meta" or "shift".`)
  }
  return value.reduce(
    (bits: number, m: keyof typeof modifierBits) => bits | modifierBits[m],
    0
  )
}

function mouse(
  tabId: number,
  type: string,
  [x, y]: Point,
  rest: object = {}
): Promise<unknown> {
  return cdp(tabId, 'Input.dispatchMouseEvent', { type, x, y, ...rest })
}

export function shown([x, y]: Point): string {
  return `(${Math.round(x)}, ${Math.round(y)})`
}
