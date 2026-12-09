import type { PwCodeTranslator } from './messages'
import { RC_SETUP } from './setupGuide'

export interface HowSessionsAppearStep {
  before: string
  /** What to run, offered for copying. */
  command: string
  after?: string | undefined
}

/** How a session gets listed: nothing is until its owner opens it to remote control. */
export function howSessionsAppear(t: PwCodeTranslator<'agents'>): {
  title: string
  steps: HowSessionsAppearStep[]
} {
  return {
    title: t('start.howTitle'),
    steps: [
      {
        before: t('start.howRemoteBefore'),
        command: '/rc',
        after: t('start.howRemoteAfter'),
      },
      { before: t('start.howNewBefore'), command: 'pw code --remote' },
      {
        before: t('start.howAllBefore'),
        command: RC_SETUP,
        after: t('start.howAllAfter'),
      },
    ],
  }
}
