// @vitest-environment jsdom
import { parseSubagentNotice } from '@parallelworks/ui/ai/headless'
import { renderHook } from '@testing-library/react'
import { DateTime } from 'luxon'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import en from '../locales/en/agents.json'
import es from '../locales/es/agents.json'
import ja from '../locales/ja/agents.json'
import { useGoalNotice, useResumeClock, useTranscriptWords } from './notices'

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

  const monitor = (tail: string, body = '') => {
    const notice = parseSubagentNotice(
      `[Monitor monitor-1 (CI checks) ${tail}]${body}`
    )
    if (!notice) {
      throw new Error(`not a monitor notice: ${tail}`)
    }
    return notice
  }

  it('words a monitor’s event and each way it ends', () => {
    const { deliveryLine } = wordsIn('en')
    expect(deliveryLine(monitor('event', '\nbuild: fail\nlint: pass'))).toBe(
      'Monitor event: build: fail · CI checks'
    )
    expect(deliveryLine(monitor('exited with code 0'))).toBe(
      'Monitor "CI checks" stream ended'
    )
    expect(deliveryLine(monitor('exited with code 2'))).toBe(
      'Monitor "CI checks" script failed (exit 2)'
    )
    expect(
      deliveryLine(monitor('expired after 5m0s with 3 events delivered'))
    ).toBe('Monitor "CI checks" expired after 5m 0s with 3 events delivered')
    expect(
      deliveryLine(monitor('expired after 1s with 1 event delivered'))
    ).toBe('Monitor "CI checks" expired after 1s with 1 event delivered')
    expect(
      deliveryLine(monitor('expired after 30m0s with no events delivered'))
    ).toBe('Monitor "CI checks" expired after 30m 0s with no events delivered')
    expect(deliveryLine(monitor('stopped after 30s of too much output'))).toBe(
      'Monitor "CI checks" stopped after 30s of too much output'
    )
  })

  it('answers a skill’s /name with where it came from, and what waits for trust', () => {
    const { skillActivated } = wordsIn('en')
    const skill = { name: 'deploy', untrusted: false, line: '' }
    expect(skillActivated({ ...skill, source: 'user' })).toBe(
      'Activated user skill'
    )
    expect(skillActivated({ ...skill, source: 'built-in' })).toBe(
      'Activated built-in skill'
    )
    expect(skillActivated({ ...skill, source: null })).toBe('Activated skill')
    expect(
      skillActivated({ ...skill, source: 'project', untrusted: true })
    ).toBe(
      'Activated project skill · its shell commands and allowed tools stay off until you run /skills trust deploy'
    )
    expect(wordsIn('ja').skillActivated({ ...skill, source: 'user' })).toBe(
      'ユーザースキルを有効にしました'
    )
  })

  it('words a monitor in the reader’s language', () => {
    const { deliveryLine } = wordsIn('ja')
    expect(
      deliveryLine(monitor('expired after 5m0s with 3 events delivered'))
    ).toBe(
      'モニター「CI checks」は 5分0秒 後に期限切れになりました (3 件のイベントを配信)'
    )
    expect(deliveryLine(monitor('exited with code 0'))).toBe(
      'モニター「CI checks」のストリームが終了しました'
    )
  })
})

describe('useResumeClock', () => {
  const clock = () =>
    renderHook(() => useResumeClock(), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <IntlProvider
          locale='en'
          messages={{ agents: en }}
          timeZone={Intl.DateTimeFormat().resolvedOptions().timeZone}
        >
          {children}
        </IntlProvider>
      ),
    }).result.current

  it('names the time alone on the day the limit resets', () => {
    const at = DateTime.now().endOf('day').minus({ minutes: 20 }).toISO() ?? ''
    expect(clock()(at)).toMatch(/^\d{1,2}:\d{2}\s?[AP]M$/)
  })

  it('names the weekday of a reset later in the week, and the date beyond it', () => {
    const later = DateTime.now().plus({ days: 2 }).toISO() ?? ''
    expect(clock()(later)).toMatch(
      /^(Mon|Tue|Wed|Thu|Fri|Sat|Sun) \d{1,2}:\d{2}/
    )
    const far = DateTime.now().plus({ days: 9 }).toISO() ?? ''
    expect(clock()(far)).toMatch(/[A-Z][a-z]{2} \d{1,2}, /)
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

  it('says a check-in ran no check, and how long it waited', () => {
    expect(
      notice()({ condition: 'the tests pass', waitedMs: 90 * 60_000 + 20_000 })
    ).toBe('○ Goal check-in: background work still running (1h 30m)')
  })

  it('says when a usage limit lets the loop check the goal again', () => {
    expect(notice()({ resumeAt: '2026-10-12T15:42:00Z' })).toBe(
      'Usage limit reached. The goal is checked again at Oct 12, 2026, 3:42 PM.'
    )
  })

  it('names why a check failed and when an outage lets the loop check again', () => {
    expect(
      notice()({
        err: 'API Error: 529 Overloaded',
        resumeAt: '2026-10-12T15:42:00Z',
      })
    ).toBe(
      'Goal check failed: API Error: 529 Overloaded. The goal is checked again at Oct 12, 2026, 3:42 PM.'
    )
  })

  it('names why a check failed, even for a stopped loop', () => {
    expect(notice()({ err: 'model unavailable', outcome: 'stopped' })).toBe(
      'Goal check failed: model unavailable. The goal is still set and is checked again after the next turn.'
    )
  })
})
