import {
  type SubagentNotice,
  sanitizeLabel,
} from '@parallelworks/ui/ai/headless'
import { formatDuration } from '@parallelworks/ui/headless'
import { DateTime } from 'luxon'
import { useCallback, useMemo } from 'react'
import { useFormatter, useLocale } from 'use-intl'
import { goalElapsed } from './goal'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import type {
  CompactionNotice,
  GoalNotice,
  RecapNotice,
  TranscriptWords,
} from './transcript'

/** The time of day on the day itself, with the weekday within a week and the date beyond. */
function nearTime(
  format: ReturnType<typeof useFormatter>,
  at: DateTime,
  weekday: 'long' | 'short'
): string {
  // Rounded, since a day that changes the clock is not 24 hours long.
  const days = Math.abs(
    Math.round(
      DateTime.now().startOf('day').diff(at.startOf('day'), 'days').days
    )
  )
  return format.dateTime(at.toJSDate(), {
    hour: 'numeric',
    minute: '2-digit',
    ...(days > 0 ? { weekday } : {}),
    ...(days >= 7 ? { month: 'short', day: 'numeric' } : {}),
  })
}

/** When a usage limit resets, short enough for a row in a list of sessions. */
export function useResumeClock(): (at: string) => string {
  const format = useFormatter()
  return useCallback(
    at => nearTime(format, DateTime.fromISO(at), 'short'),
    [format]
  )
}

/** When a usage limit resets, as a session's notices name it. */
export function useResumeTime(): (at: string) => string {
  const format = useFormatter()
  return useCallback(
    at =>
      format.dateTime(DateTime.fromISO(at).toJSDate(), {
        dateStyle: 'medium',
        timeStyle: 'short',
      }),
    [format]
  )
}

export function useGoalNotice(): GoalNotice {
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  const locale = useLocale()
  const resumeTime = useResumeTime()
  return useCallback(
    p => {
      if (p.resumeAt && p.err) {
        return t('detail.goalCheckRetrying', {
          error: p.err,
          time: resumeTime(p.resumeAt),
        })
      }
      if (p.resumeAt) {
        return t('detail.goalUsageLimit', { time: resumeTime(p.resumeAt) })
      }
      if (p.err) {
        return t('detail.goalCheckFailed', { error: p.err })
      }
      if (p.outcome === 'achieved') {
        return t('detail.goalAchieved', {
          elapsed: goalElapsed(p.elapsedMs ?? 0, 'panel', locale),
          turns: p.turns ?? 0,
          tokens: format.number(p.tokens ?? 0, {
            notation: 'compact',
            maximumFractionDigits: 1,
          }),
        })
      }
      if (p.waitedMs) {
        return t('detail.goalCheckin', {
          waited: formatDuration(
            Math.floor(p.waitedMs / 60_000) * 60_000,
            locale
          ),
        })
      }
      return t('detail.goalContinuing')
    },
    [t, format, locale, resumeTime]
  )
}

export function useCompactionNotice(): CompactionNotice {
  const t = usePwCodeTranslations('agents')
  return useMemo(
    () => ({
      command: t('detail.compacted'),
      automatic: t('detail.compactedAutomatically'),
    }),
    [t]
  )
}

export function useRecapNotice(): RecapNotice {
  const t = usePwCodeTranslations('agents')
  return useCallback((recap: string) => t('detail.recap', { recap }), [t])
}

/** How long a turn took, as the terminal says it: 42s, 2m 5s, 1h 4m. */
export function turnDuration(
  t: PwCodeTranslator<'agents'>,
  ms: number
): string {
  const total = Math.round(ms / 1000)
  if (total < 60) {
    return t('detail.turnSeconds', { seconds: total })
  }
  if (total < 3600) {
    return t('detail.turnMinutes', {
      minutes: Math.floor(total / 60),
      seconds: total % 60,
    })
  }
  return t('detail.turnHours', {
    hours: Math.floor(total / 3600),
    minutes: Math.floor(total / 60) % 60,
  })
}

/** A monitor's line: the first line an event's script printed, or how the monitor ended. */
function monitorLine(
  t: PwCodeTranslator<'agents'>,
  n: SubagentNotice,
  name: string
): string {
  const elapsed = turnDuration(t, n.elapsedMs ?? 0)
  switch (n.ended) {
    case 'exited':
      return n.exitCode
        ? t('detail.monitorFailed', { name, code: n.exitCode })
        : t('detail.monitorEnded', { name })
    case 'expired':
      return t('detail.monitorExpired', { name, elapsed, count: n.events ?? 0 })
    case 'flooded':
      return t('detail.monitorFlooded', { name, elapsed })
    default:
      return t('detail.monitorEvent', { name, line: n.preview })
  }
}

/** The line a background agent's report, a command's end or a monitor's notice enters the conversation with. */
function deliveryLine(
  t: PwCodeTranslator<'agents'>,
  n: SubagentNotice
): string {
  const name = sanitizeLabel(n.description) || n.id
  if (n.monitor) {
    return monitorLine(t, n, name)
  }
  if (n.interim) {
    return t('detail.subagentMessage', { name })
  }
  if (n.shell) {
    return n.exitCode
      ? t('detail.commandFailed', { name, code: n.exitCode })
      : t('detail.commandCompleted', { name })
  }
  const outcome = n.failed ? 'failed' : 'finished'
  return n.elapsedMs
    ? t('detail.agentEndedAfter', {
        name,
        outcome,
        elapsed: turnDuration(t, n.elapsedMs),
      })
    : t('detail.agentEnded', { name, outcome })
}

/** The session's own lines: what a goal step opens to, how a turn ended,
 *  which plan a /plan showed, and how a background task reported back. */
export function useTranscriptWords(): TranscriptWords {
  const t = usePwCodeTranslations('agents')
  const tTranscript = usePwCodeTranslations('agentTranscript')
  const format = useFormatter()
  return useMemo(
    () => ({
      goalDetail: p =>
        t('detail.goalDetail', {
          condition: p.condition ?? '',
          reason: p.reason ?? '',
        }),
      turnEnd: (te, verb, waiting) => {
        if (waiting) {
          return t('detail.turnEndWaiting', { count: te.pendingAgents ?? 0 })
        }
        return t('detail.turnEnd', {
          verb,
          duration: turnDuration(t, te.durationMs),
          time: nearTime(format, DateTime.fromISO(te.endedAt), 'long'),
        })
      },
      planAnswer: (path, opened) =>
        opened ? t('detail.planOpened', { path }) : path,
      deliveryLine: n => deliveryLine(t, n),
      allowDirectory: ({ path, subtree }) =>
        subtree
          ? tTranscript('transcript.allowDirectoryTree', { path })
          : tTranscript('transcript.allowDirectoryOnly', { path }),
      mainConversation: t('switcher.main'),
      skillActivated: skill => {
        const activated = t('detail.skillActivated', {
          source:
            skill.source === 'built-in' ? 'builtin' : (skill.source ?? 'other'),
        })
        return skill.untrusted
          ? t('detail.skillUntrusted', { activated, name: skill.name })
          : activated
      },
      scheduledRun: ({ taskId }) =>
        taskId
          ? t('detail.scheduledTask', { id: taskId })
          : t('detail.loopWakeup'),
    }),
    [t, tTranscript, format]
  )
}
