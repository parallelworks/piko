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
  /** The tab the call acts on. */
  tabId?: number
  /**
   * The host that piko checked the call against: the page's for a call that
   * acts on it, the destination's for one that loads a page. The extension
   * refuses the call when the site is another.
   */
  site?: string
  /**
   * Lets a recording keep frames of the tab: piko may take a screenshot of the
   * site without asking.
   */
  frames?: boolean
}

/**
 * One part of a file that the next call with this id puts into a page. Every
 * file has at least one part, and the parts' base64 joins into the file's.
 */
export interface BlobMessage {
  type: 'blob'
  client: number
  id: string
  file: number
  data: string
}

/** Stops a call that still waits, such as one for a page to load. */
interface CancelMessage {
  type: 'cancel'
  client: number
  id: string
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
  | BlobMessage
  | CancelMessage
  | HelperMessage
  | ClientClosedMessage

export interface HelloMessage {
  type: 'hello'
  protocol: number
  extension: string
  browser: string
  os: string
}

/** A tab that a call acted on, as the call left it. */
export interface TabState {
  tabId: number
  url: string
  title: string
}

/**
 * A tab that left the site that piko checked during a call: only its new
 * host, which is empty for a page that isn't on the web.
 */
export interface MovedTab {
  tabId: number
  host: string
}

/** A call's result, with its tab as the call left it when it acted on one. */
export interface ToolOutput {
  result?: unknown
  tab?: TabState
  moved?: MovedTab
}

/**
 * A call refused because its tab is on, or would go to, another site than
 * piko checked. Only that site's host goes back, so nothing else of it
 * reaches piko before piko allows it.
 */
interface SiteChangedError {
  error: string
  code: 'site_changed'
  tabId: number
  host: string
}

type ToolResultMessage = {
  type: 'tool_result'
  client: number
  id: string
} & (
  | { result: unknown; tab?: TabState; moved?: MovedTab }
  | { error: string }
  | SiteChangedError
)

/** The user stopped the session's turn, from the indicator or the browser. */
interface StopMessage {
  type: 'stop'
  client: number
  session: string
}

export type Outgoing = HelloMessage | ToolResultMessage | StopMessage
