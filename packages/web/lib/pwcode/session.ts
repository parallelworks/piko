import type { BadgeVariant } from '@parallelworks/ui'
import type { PwCodeSessionStatus } from './types'

export function sessionStatusVariant(
  status: PwCodeSessionStatus
): BadgeVariant {
  switch (status) {
    case 'running':
      return 'success'
    case 'awaiting_approval':
      return 'warning'
    case 'live_elsewhere':
      return 'info'
    default:
      return 'muted'
  }
}
