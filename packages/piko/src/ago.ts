import { useClock } from '@parallelworks/ui/headless'
import { DateTime } from 'luxon'
import { useCallback, useMemo } from 'react'
import { usePwCodeTranslations } from './messages'
import { isoMillis } from './session'

/** "5m" since a time, counting days where a compact RelativeTime shows a date.
 *  While `running` is false it leaves the clock, so nothing draws for it. */
export function useCompactAgo(running = true) {
  const t = usePwCodeTranslations('agents')
  const tick = useClock(current => Math.floor(current / 30_000), running)
  // biome-ignore lint/correctness/useExhaustiveDependencies: re-read the time on each tick, and as the clock starts again
  const now = useMemo(() => DateTime.now().toMillis(), [tick, running])
  const compactMinutes = useCallback(
    (minutes: number) => {
      if (!Number.isFinite(minutes) || minutes < 1) {
        return t('ago.now')
      }
      if (minutes < 60) {
        return t('ago.minutes', { n: minutes })
      }
      const hours = Math.floor(minutes / 60)
      if (hours < 24) {
        return t('ago.hours', { n: hours })
      }
      return t('ago.days', { n: Math.floor(hours / 24) })
    },
    [t]
  )
  const compact = useCallback(
    (iso: string | undefined) =>
      iso ? compactMinutes(Math.floor((now - isoMillis(iso)) / 60_000)) : '',
    [now, compactMinutes]
  )
  return { now, compact, compactMinutes }
}
