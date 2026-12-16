// Messages inside the extension: between the service worker, the indicator in
// each page, and the popup.

import type { ConnectionStatus } from './connection'
import type { SessionState } from './protocol'
import type { Frame } from './recorder'

export interface IndicatorUpdate {
  type: 'indicator'
  state: SessionState
  chat: boolean
}

export type IndicatorCommand = IndicatorUpdate | { type: 'indicator_remove' }

export type WorkerRequest =
  | { type: 'indicator_stop' }
  | { type: 'indicator_open_chat' }
  | { type: 'popup' }
  | { type: 'picker' }
  | { type: 'picker_pick'; tabId: number }

export interface PopupState {
  status: ConnectionStatus
  helperVersion: string
  sessions: { name: string; state: SessionState }[]
}

/** A tab of the user's that the tab picker offers. */
export interface Offer {
  tabId: number
  title: string
  url: string
}

/** What the tab picker shows: the session that asks, its hint and the tabs. */
export interface PickerState {
  session: string
  hint: string
  offers: Offer[]
}

export const stateLabels: Record<SessionState, string> = {
  working: 'working',
  needs_input: 'needs input',
  done: 'done',
  stopped: 'stopped',
}

export function indicatorText(state: SessionState): string {
  switch (state) {
    case 'working':
      return 'piko is working here'
    case 'needs_input':
      return 'piko needs your input'
    case 'done':
      return 'piko finished'
    case 'stopped':
      return 'piko stopped'
  }
}

/**
 * The worker's requests to the offscreen document: make a recording's GIF, or
 * free one that the browser downloaded.
 */
export type OffscreenRequest =
  | {
      type: 'gif'
      frames: readonly Frame[]
      /** Reply with a blob URL to download, in place of the GIF's base64. */
      download: boolean
    }
  | { type: 'gif_free'; url: string }

export type GifReply = { gif: string } | { url: string } | { error: string }
