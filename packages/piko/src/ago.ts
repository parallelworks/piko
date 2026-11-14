import { useClock, useStrings } from '@parallelworks/ui/headless'
import { DateTime } from 'luxon'
import { useCallback, useMemo } from 'react'

/** "5m" since a time, in `@parallelworks/ui`'s `time` strings as a compact
 *  RelativeTime reads, for labels built into sentences and passed as strings.
 *  It re-reads every 30 seconds. */
export function useCompactAgo() {
  const t = useStrings().time
  const tick = useClock(current => Math.floor(current / 30_000))
  // biome-ignore lint/correctness/useExhaustiveDependencies: re-read the time on each tick
  const now = useMemo(() => DateTime.now().toMillis(), [tick])
  const compactMinutes = useCallback(
    (minutes: number) => {
      if (!Number.isFinite(minutes) || minutes < 1) {
        return t.now
      }
      if (minutes < 60) {
        return t.minutes(minutes)
      }
      const hours = Math.floor(minutes / 60)
      if (hours < 24) {
        return t.hours(hours)
      }
      const days = Math.floor(hours / 24)
      return days < 365 ? t.days(days) : t.years(Math.floor(days / 365))
    },
    [t]
  )
  const compact = useCallback(
    (iso: string | undefined) =>
      iso
        ? compactMinutes(
            Math.floor((now - DateTime.fromISO(iso).toMillis()) / 60_000)
          )
        : '',
    [now, compactMinutes]
  )
  return { now, compact, compactMinutes }
}
