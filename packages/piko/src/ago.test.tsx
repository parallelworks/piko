// @vitest-environment jsdom
// biome-ignore lint/style/noRestrictedImports: proves UIProvider's strings reach a hook built on the headless entry
import { UIProvider } from '@parallelworks/ui'
import {
  type UIStringOverrides,
  UIStringsProvider,
} from '@parallelworks/ui/headless'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { useCompactAgo } from './ago'

const spanish: UIStringOverrides = {
  time: {
    now: 'ahora',
    minutes: n => `${n} min`,
    hours: n => `${n} h`,
    days: n => `${n} d`,
  },
}

function under(provider: 'strings' | 'ui', strings?: UIStringOverrides) {
  return renderHook(() => useCompactAgo(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      provider === 'ui' ? (
        <UIProvider strings={strings}>{children}</UIProvider>
      ) : (
        <UIStringsProvider strings={strings}>{children}</UIStringsProvider>
      ),
  })
}

const start = Date.parse('2026-11-13T12:00:00Z')
const minutesBefore = (minutes: number) =>
  new Date(start - minutes * 60_000).toISOString()

describe('useCompactAgo', () => {
  beforeEach(() => {
    vi.useFakeTimers({ now: start })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('reads a time in minutes, hours, then days', () => {
    const { compactMinutes } = under('strings').result.current
    expect(compactMinutes(0)).toBe('now')
    expect(compactMinutes(Number.NaN)).toBe('now')
    expect(compactMinutes(5)).toBe('5m')
    expect(compactMinutes(90)).toBe('1h')
    expect(compactMinutes(3 * 24 * 60)).toBe('3d')
  })

  // ui deprecated `time.years`, so a ui that drops it must not break an old session.
  it('counts days past a year, never reading years', () => {
    const { compactMinutes } = under('strings', {
      time: {
        years: () => {
          throw new Error('read years')
        },
      },
    }).result.current
    expect(compactMinutes(400 * 24 * 60)).toBe('400d')
  })

  it('reads nothing for a missing time', () => {
    expect(under('strings').result.current.compact(undefined)).toBe('')
  })

  it('says it in the strings UIStringsProvider sets', () => {
    const { compact } = under('strings', spanish).result.current
    expect(compact(minutesBefore(0))).toBe('ahora')
    expect(compact(minutesBefore(5))).toBe('5 min')
    expect(compact(minutesBefore(150))).toBe('2 h')
  })

  it('says it in the strings UIProvider sets', () => {
    const { compact } = under('ui', spanish).result.current
    expect(compact(minutesBefore(5))).toBe('5 min')
  })

  it('re-reads the time every 30 seconds, not every second', () => {
    const hook = under('strings', spanish)
    const at = minutesBefore(4.5)
    expect(hook.result.current.compact(at)).toBe('4 min')
    expect(hook.result.current.now).toBe(start)

    act(() => {
      vi.advanceTimersByTime(29_000)
    })
    expect(hook.result.current.compact(at)).toBe('4 min')
    expect(hook.result.current.now).toBe(start)

    act(() => {
      vi.advanceTimersByTime(1000)
    })
    expect(hook.result.current.compact(at)).toBe('5 min')
    expect(hook.result.current.now).toBe(start + 30_000)
  })
})
