// @vitest-environment jsdom
import { renderHook } from '@testing-library/react'
import { DateTime } from 'luxon'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import en from '../../../../locales/en'
import ja from '../../../../locales/ja/agents.json'
import { useTranscriptWords } from './-transcriptNotices'

function wordsIn(locale: 'en' | 'ja') {
  const messages = { agents: locale === 'en' ? en.agents : ja }
  const wrapper = ({ children }: { children: ReactNode }) => (
    <IntlProvider
      locale={locale}
      messages={messages}
      timeZone={Intl.DateTimeFormat().resolvedOptions().timeZone}
    >
      {children}
    </IntlProvider>
  )
  return renderHook(() => useTranscriptWords(), { wrapper }).result.current
}

describe('useTranscriptWords', () => {
  it('ends a turn with the terminal’s line', () => {
    const { turnEnd } = wordsIn('en')
    const endedAt = DateTime.now().toISO()
    expect(turnEnd({ durationMs: 125_400, endedAt }, 'brewed', false)).toMatch(
      /^✻ Brewed for 2m 5s · done \d{1,2}:\d{2}\s?[AP]M$/
    )
    expect(turnEnd({ durationMs: 42_000, endedAt }, 'sauteed', false)).toMatch(
      /^✻ Sautéed for 42s · /
    )
    expect(
      turnEnd({ durationMs: 3_840_000, endedAt }, 'worked', false)
    ).toMatch(/^✻ Worked for 1h 4m · /)
    expect(
      turnEnd({ durationMs: 1000, endedAt, pendingAgents: 2 }, 'worked', true)
    ).toBe('✻ Waiting for 2 background agents to finish')
  })

  it('names the weekday of a turn that ended earlier this week', () => {
    const { turnEnd } = wordsIn('en')
    const endedAt = DateTime.now().minus({ days: 2 }).toISO()
    expect(turnEnd({ durationMs: 1000, endedAt }, 'worked', false)).toMatch(
      /· done (Monday|Tuesday|Wednesday|Thursday|Friday|Saturday|Sunday)/
    )
  })

  it('opens a goal step to its goal and why', () => {
    const { goalDetail } = wordsIn('en')
    expect(goalDetail({ condition: 'tests pass', reason: 'one fails' })).toBe(
      'Goal: tests pass\n\nReason: one fails'
    )
  })

  it('says it in the reader’s language', () => {
    const { turnEnd } = wordsIn('ja')
    const endedAt = DateTime.now().toISO()
    expect(turnEnd({ durationMs: 125_000, endedAt }, 'worked', false)).toMatch(
      /^✻ 2分5秒作業しました · /
    )
  })
})
