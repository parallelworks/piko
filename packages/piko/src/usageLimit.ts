import { usePwCodeTranslations } from './messages'
import { useResumeTime } from './notices'

export interface UsageLimitWait {
  /** That the turn waits for the limit to reset, and when once that is known. */
  waiting: string
  retryNow: string
  /** Opens the choice of personal plans or Claude Code accounts. */
  switchAccount: string
}

/** The running turn's line while it waits for a usage limit to reset. */
export function useUsageLimitWait(
  resumeAt: string | null | undefined
): UsageLimitWait {
  const t = usePwCodeTranslations('agents')
  const resumeTime = useResumeTime()
  return {
    waiting: resumeAt
      ? t('detail.waitingForUsageLimitUntil', { time: resumeTime(resumeAt) })
      : t('detail.waitingForUsageLimit'),
    retryNow: t('detail.retryNow'),
    switchAccount: t('plans.switch'),
  }
}
