import type { PwCodeSessionStatus } from './types'

/** The tone a session's status shows in; a web host passes it to a status badge. */
export function sessionStatusVariant(
  status: PwCodeSessionStatus
): 'info' | 'warning' | 'muted' {
  switch (status) {
    case 'running':
    case 'live_elsewhere':
      return 'info'
    case 'awaiting_approval':
      return 'warning'
    default:
      return 'muted'
  }
}
