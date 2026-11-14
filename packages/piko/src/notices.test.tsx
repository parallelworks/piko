// @vitest-environment jsdom
import { renderHook } from '@testing-library/react'
import { DateTime } from 'luxon'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import en from '../locales/en/agents.json'
import es from '../locales/es/agents.json'
import ja from '../locales/ja/agents.json'
import { useGoalNotice, useTranscriptWords } from './notices'

function wordsIn(locale: 'en' | 'ja') {
  const messages = { agents: locale === 'en' ? en : ja }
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

describe('useGoalNotice', () => {
  const notice = (locale: 'en' | 'es' = 'en') =>
    renderHook(() => useGoalNotice(), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <IntlProvider
          locale={locale}
          timeZone='UTC'
          messages={{ agents: locale === 'en' ? en : es }}
        >
          {children}
        </IntlProvider>
      ),
    }).result.current

  it('reads an achieved step with its time, turns and tokens', () => {
    expect(
      notice()({
        outcome: 'achieved',
        turns: 1,
        elapsedMs: 6557,
        tokens: 28190,
      })
    ).toBe('✓ Goal achieved (6s · 1 turn · 28.2K tokens)')
    expect(
      notice()({
        outcome: 'achieved',
        turns: 2,
        elapsedMs: 90_000,
        tokens: 512,
      })
    ).toBe('✓ Goal achieved (1m 30s · 2 turns · 512 tokens)')
  })

  it('says how long a step took in the reader’s language', () => {
    expect(
      notice('es')({
        outcome: 'achieved',
        turns: 2,
        elapsedMs: 90_000,
        tokens: 512,
      })
    ).toBe('✓ Objetivo cumplido (1min y 30s · 2 turnos · 512 tokens)')
  })

  it('reads a step that has not met the goal yet', () => {
    expect(notice()({ turns: 1, reason: 'not yet' })).toBe(
      '○ Goal not yet met… continuing'
    )
  })

  it('says when a usage limit lets the loop check the goal again', () => {
    expect(notice()({ resumeAt: '2026-10-12T15:42:00Z' })).toBe(
      'Usage limit reached. The goal is checked again at Oct 12, 2026, 3:42 PM.'
    )
  })

  it('names why a check failed, even for a stopped loop', () => {
    expect(notice()({ err: 'model unavailable', outcome: 'stopped' })).toBe(
      'Goal check failed: model unavailable. The goal is still set and is checked again after the next turn.'
    )
  })
})
