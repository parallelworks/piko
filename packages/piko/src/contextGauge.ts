import { useFormatter } from 'use-intl'
import { usePwCodeTranslations } from './messages'
import type { PwCodeContextUsage } from './types'
import { tokenCount } from './wording'

/** How close the context is to auto-compaction. */
export type PwCodeContextLevel = 'room' | 'near' | 'due'

export interface PwCodeContextGauge {
  /** How full the window is, from 0 to 1. */
  fill: number
  level: PwCodeContextLevel
  /** Beside the gauge once compaction is near, such as "68%"; null before. */
  percent: string | null
  /** Names the gauge and heads its detail. */
  label: string
  /** The tokens used of the window. */
  tokens: string
  /** When auto-compaction runs. */
  compacts: string
}

// Three quarters of the way to compaction: 60% of a window that compacts at 80%.
const NEAR_COMPACTION = 0.75

/** The composer's context gauge; null from a daemon that doesn't report the context. */
export function useContextGauge(
  context: PwCodeContextUsage | undefined
): PwCodeContextGauge | null {
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  if (!context?.limit) {
    return null
  }
  const { tokens, limit } = context
  const compactAt = Math.min(context.compactAt, limit)
  const level: PwCodeContextLevel =
    tokens >= compactAt
      ? 'due'
      : tokens >= compactAt * NEAR_COMPACTION
        ? 'near'
        : 'room'
  const fill = Math.min(tokens / limit, 1)
  const percent = format.number(fill, { style: 'percent' })
  const words = { t, format }
  return {
    fill,
    level,
    percent: level === 'room' ? null : percent,
    label: t('contextGauge.label', { percent }),
    tokens: t('contextGauge.tokens', {
      used: tokenCount(words, tokens, context.tokensEstimated),
      total: tokenCount(words, limit, context.limitEstimated),
    }),
    compacts: t('contextGauge.compacts', {
      percent: format.number(compactAt / limit, { style: 'percent' }),
    }),
  }
}
