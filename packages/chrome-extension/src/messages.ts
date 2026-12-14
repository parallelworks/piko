// Messages inside the extension: between the service worker, the indicator in
// each page, and the popup.

import type { ConnectionStatus } from './connection'
import type { SessionState } from './protocol'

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

export interface PopupState {
  status: ConnectionStatus
  helperVersion: string
  sessions: { name: string; state: SessionState }[]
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
