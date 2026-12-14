// Messages between piko and the extension. The local helper carries them
// unchanged, except that it sets `client` on each message from piko, and it
// sends an extension message that has a `client` only to that piko.

export const protocolVersion = 1

/** The native messaging host that the local helper registers. */
export const helperName = 'com.parallelworks.piko'

export type SessionState = 'working' | 'needs_input' | 'done' | 'stopped'

/**
 * A session's name, state and settings. piko sends one before the session's
 * first tool call, after it reconnects, and whenever any of them changes, with
 * every field: each replaces the one before.
 */
export interface SessionMessage {
  type: 'session'
  client: number
  session: string
  name: string
  state: SessionState
  /** Opens the session in the ACTIVATE web app, when remote control is on. */
  chatUrl?: string
  /**
   * Hosts that piko's rules deny the session, such as `bank.example` or
   * `*.bank.example`. The session's tabs don't load them or their subdomains.
   */
  blockedSites?: string[]
}

/**
 * `clear` closes the session's tabs. `leave` ungroups them, or closes them if
 * they're all new tabs.
 */
interface SessionEndMessage {
  type: 'session_end'
  client: number
  session: string
  reason: 'clear' | 'leave'
}

export interface ToolUseMessage {
  type: 'tool_use'
  client: number
  id: string
  session: string
  tool: string
  input: Record<string, unknown>
}

/** The helper's first message. */
interface HelperMessage {
  type: 'helper'
  version: string
}

/** The helper's notice that a piko disconnected. */
interface ClientClosedMessage {
  type: 'client_closed'
  client: number
}

export type Incoming =
  | SessionMessage
  | SessionEndMessage
  | ToolUseMessage
  | HelperMessage
  | ClientClosedMessage

export interface HelloMessage {
  type: 'hello'
  protocol: number
  extension: string
  browser: string
  os: string
}

type ToolResultMessage = {
  type: 'tool_result'
  client: number
  id: string
} & ({ result: unknown } | { error: string })

/** The user stopped the session's turn, from the indicator or the browser. */
interface StopMessage {
  type: 'stop'
  client: number
  session: string
}

export type Outgoing = HelloMessage | ToolResultMessage | StopMessage
