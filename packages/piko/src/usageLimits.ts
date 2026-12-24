import { sanitizeLabel } from '@parallelworks/ui/ai/headless'
import { DateTime } from 'luxon'
import { useCallback } from 'react'
import { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'

export interface ClaudeUsageReset {
  /** When, as "resets Fri, Oct 30, 5:00 PM". */
  at: string
  countdown: string
  /** The countdown for a narrow row. */
  shortCountdown: string
}

export interface ClaudeUsageLimit {
  window: 'fiveHour' | 'week'
  label: string
  /** Percent of the window used; undefined when not reported. */
  used: number | undefined
  reset: ClaudeUsageReset | null
}

export interface ClaudeAccountUsage {
  /** Shown in place of the limits, which are then empty. */
  status: string | null
  limits: ClaudeUsageLimit[]
}

/** When a usage limit resets, worded as the Claude accounts panel words it. */
export function useUsageReset(): (
  resetsAt: string | undefined
) => ClaudeUsageReset | null {
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  return useCallback(
    (resetsAt: string | undefined) => {
      const at = resetsAt ? DateTime.fromISO(resetsAt) : null
      if (!at?.isValid) {
        return null
      }
      const minutes = Math.max(0, Math.ceil(at.diffNow('minutes').minutes))
      const unit = minutes >= 1440 ? 'day' : minutes >= 60 ? 'hour' : 'minute'
      const duration = format.number(
        Math.ceil(minutes / (unit === 'day' ? 1440 : unit === 'hour' ? 60 : 1)),
        { style: 'unit', unit, unitDisplay: 'narrow' }
      )
      return {
        at: t('claude.resets', {
          time: format.dateTime(at.toJSDate(), {
            weekday: 'short',
            month: 'short',
            day: 'numeric',
            hour: 'numeric',
            minute: '2-digit',
            timeZoneName: 'short',
          }),
        }),
        countdown: t('claude.resetsIn', { time: duration }),
        shortCountdown: t('claude.resetsInShort', { time: duration }),
      }
    },
    [t, format]
  )
}

/** Why an account shows no limits, or null once it can. */
export function accountUsageStatus(
  account: Pick<
    Schemas['AgentClaudeAccount'],
    'signInRequired' | 'error' | 'refreshing' | 'fetchedAt'
  >,
  loaded: boolean,
  t: PwCodeTranslator<'agents'>
): string | null {
  if (account.signInRequired) {
    return t('claude.signedOut')
  }
  if (account.error) {
    return t('claude.usageUnavailable')
  }
  return !loaded || (account.refreshing && !account.fetchedAt)
    ? t('claude.loadingUsage')
    : null
}

/** An account's usage limits as its row words them. */
export function useClaudeAccountUsage(
  account: Schemas['AgentClaudeAccount'],
  loaded: boolean
): ClaudeAccountUsage {
  const t = usePwCodeTranslations('agents')
  const reset = useUsageReset()
  const status = accountUsageStatus(account, loaded, t)
  if (status) {
    return { status, limits: [] }
  }
  return {
    status: null,
    limits: [
      {
        window: 'fiveHour',
        label: t('claude.fiveHourColumn'),
        used: account.fiveHourUsedPercent,
        reset: reset(account.fiveHourResetsAt),
      },
      {
        window: 'week',
        label: t('claude.weekColumn'),
        used: account.weeklyUsedPercent,
        reset: reset(account.weeklyResetsAt),
      },
    ],
  }
}

/** The words and formats a provider's limits are written in. */
export interface UsageWords {
  t: PwCodeTranslator<'agents'>
  format: ReturnType<typeof useFormatter>
  reset: ReturnType<typeof useUsageReset>
}

/** A provider's limit as it reads: its name, how much is used and when it resets. */
export interface UsageLimitReading {
  id: string
  label: string
  value: string
  /** How full it is, as a percent the value reads out; null for a plain value. */
  used: number | null
  detail: { text: string; title?: string } | null
}

export function percentOf(part: number, whole: number): number {
  return Math.min(100, Math.max(0, (part / whole) * 100))
}

/** A window's limit, as "5-hour limit". */
function windowLimit(minutes: number, { t, format }: UsageWords): string {
  const [unit, count] =
    minutes === 10_080
      ? ['week', 0]
      : minutes % 1440 === 0
        ? ['day', minutes / 1440]
        : minutes % 60 === 0
          ? ['hour', minutes / 60]
          : ['minute', minutes]
  return t('statusPanel.limit', { unit, count: format.number(count) })
}

/** A limit's name: piko's own for those it names, else its window, else the provider's. */
function limitLabel(l: Schemas['UsageLimit'], w: UsageWords): string {
  const minutes = l.windowMinutes ?? 0
  const named = (unit: string) => w.t('statusPanel.limit', { unit, count: '' })
  const label =
    l.kind === 'extra_usage'
      ? named('extra')
      : l.kind === 'weekly_scoped'
        ? named('weeklyScoped')
        : minutes > 0
          ? windowLimit(minutes, w)
          : sanitizeLabel(l.name ?? '') || named('none')
  return l.model
    ? w.t('statusPanel.qualifiedLimit', {
        limit: label,
        qualifier: sanitizeLabel(l.model),
      })
    : label
}

/** How much of a limit is used, as it reads and as a percent for its meter. */
function limitReading(
  l: Schemas['UsageLimit'],
  { t, format }: UsageWords
): [string, number | null] {
  const amount = (n: number) =>
    l.unit ? `${format.number(n)} ${sanitizeLabel(l.unit)}` : format.number(n)
  if (l.usedPercent !== undefined) {
    return [
      format.number(l.usedPercent / 100, {
        style: 'percent',
        maximumFractionDigits: 1,
      }),
      Math.min(100, Math.max(0, l.usedPercent)),
    ]
  }
  if (l.used !== undefined && l.limit) {
    return [
      t('statusPanel.ofTotal', {
        used: format.number(l.used),
        total: amount(l.limit),
      }),
      percentOf(l.used, l.limit),
    ]
  }
  if (l.remaining !== undefined) {
    return [t('statusPanel.left', { amount: amount(l.remaining) }), null]
  }
  return l.used !== undefined
    ? [t('statusPanel.used', { amount: amount(l.used) }), null]
    : ['', null]
}

/** A provider's limits, those that would share a label told apart by the provider's own names. */
export function limitItems(
  limits: Schemas['UsageLimit'][],
  w: UsageWords
): UsageLimitReading[] {
  const labels = limits.map(l => limitLabel(l, w))
  return limits.map((l, i) => {
    const label = labels[i] ?? ''
    const shared = labels.filter(other => other === label).length > 1
    const [value, used] = limitReading(l, w)
    const reset = w.reset(l.resetsAt)
    return {
      id: `limit-${l.id}`,
      label:
        shared && l.name
          ? w.t('statusPanel.qualifiedLimit', {
              limit: label,
              qualifier: sanitizeLabel(l.name),
            })
          : label,
      value,
      used,
      detail: reset ? { text: reset.countdown, title: reset.at } : null,
    }
  })
}
