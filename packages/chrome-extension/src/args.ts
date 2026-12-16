import type { ToolUseMessage } from './protocol'

// Readers of a tool call's input. Each takes the field's name, and throws an
// error that the model can act on.

export type Point = [x: number, y: number]

export type Region = [x0: number, y0: number, x1: number, y1: number]

export function checkedSite(msg: ToolUseMessage): string {
  if (!msg.site) {
    throw new Error(`piko sent ${msg.tool} without the site it checked.`)
  }
  return msg.site
}

export function tabOf(msg: ToolUseMessage): number {
  if (msg.tabId === undefined) {
    throw new Error(`piko sent ${msg.tool} without its tab.`)
  }
  return msg.tabId
}

export function stringInput(msg: ToolUseMessage, name: string): string {
  const value = msg.input[name]
  if (typeof value !== 'string') {
    throw new Error(`${msg.tool} needs a string ${name}.`)
  }
  return value
}

export function optionalString(
  msg: ToolUseMessage,
  name: string
): string | undefined {
  const value = msg.input[name]
  return value === undefined ? undefined : stringInput(msg, name)
}

/** One of choices, the first when the call names none. */
export function choiceInput<T extends string>(
  msg: ToolUseMessage,
  name: string,
  choices: readonly [T, ...T[]]
): T {
  const value = optionalString(msg, name) ?? choices[0]
  const choice = choices.find(c => c === value)
  if (choice === undefined) {
    throw new Error(
      `${name} is ${choices.map(c => JSON.stringify(c)).join(', ')}.`
    )
  }
  return choice
}

export function boolInput(msg: ToolUseMessage, name: string): boolean {
  const value = msg.input[name]
  if (value !== undefined && typeof value !== 'boolean') {
    throw new Error(`${msg.tool} needs true or false for ${name}.`)
  }
  return value === true
}

/** A number above 0 and at most max, or fallback when the call names none. */
export function numberInput(
  msg: ToolUseMessage,
  name: string,
  fallback?: number,
  max = Number.POSITIVE_INFINITY
): number {
  const value = msg.input[name]
  if (value === undefined && fallback !== undefined) {
    return fallback
  }
  if (
    typeof value !== 'number' ||
    !Number.isFinite(value) ||
    value <= 0 ||
    value > max
  ) {
    const most = max === Number.POSITIVE_INFINITY ? '' : ` up to ${max}`
    throw new Error(`${msg.tool} needs a positive number ${name}${most}.`)
  }
  return value
}

export function pointInput(
  msg: ToolUseMessage,
  name: string
): Point | undefined {
  const value = msg.input[name]
  if (value === undefined) {
    return undefined
  }
  if (!isNumbers(value, 2) || value.some(v => v < 0)) {
    throw new Error(`${name} is [x, y] in page pixels.`)
  }
  return value as Point
}

/** The [x0, y0, x1, y1] that the call names, within the view. */
export function regionInput(
  msg: ToolUseMessage,
  name: string,
  width: number,
  height: number
): Region | undefined {
  const value = msg.input[name]
  if (value === undefined) {
    return undefined
  }
  if (!isNumbers(value, 4)) {
    throw new Error(`${name} is [x0, y0, x1, y1] in page pixels.`)
  }
  const [a, b, c, d] = value as Region
  const region: Region = [
    Math.max(0, a),
    Math.max(0, b),
    Math.min(width, c),
    Math.min(height, d),
  ]
  if (region[2] <= region[0] || region[3] <= region[1]) {
    throw new Error(`${name} has no area inside the view.`)
  }
  return region
}

function isNumbers(value: unknown, length: number): value is number[] {
  return (
    Array.isArray(value) &&
    value.length === length &&
    value.every(v => typeof v === 'number' && Number.isFinite(v))
  )
}
