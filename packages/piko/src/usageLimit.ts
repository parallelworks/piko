import { usePwCodeTranslations } from './messages'
import { useResumeTime } from './notices'

export interface UsageLimitWait {
  /** That the turn waits for the limit to reset, and when once that is known. */
  waiting: string
  retryNow: string
  /** What offers another Claude Code account, which takes the turn over at once. */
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
    switchAccount: t('detail.switchClaudeAccount'),
  }
}
