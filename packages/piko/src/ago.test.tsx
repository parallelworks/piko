// @vitest-environment jsdom
import { UIStringsProvider } from '@parallelworks/ui/headless'
import { act, renderHook } from '@testing-library/react'
import { DateTime } from 'luxon'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import en from './locales/en'
import es from './locales/es'
import ja from './locales/ja'
import { useCompactAgo } from './ago'

const catalogs = { en, es, ja }

function under(locale: keyof typeof catalogs) {
  return renderHook(() => useCompactAgo(), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <IntlProvider locale={locale} messages={catalogs[locale]}>
        {children}
      </IntlProvider>
    ),
  })
}

const start = DateTime.fromISO('2026-11-13T12:00:00Z').toMillis()
const minutesBefore = (minutes: number) =>
  DateTime.fromMillis(start).minus({ minutes }).toUTC().toISO() ?? ''

describe('useCompactAgo', () => {
  beforeEach(() => {
    vi.useFakeTimers({ now: start })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('reads a time in minutes, hours, then days', () => {
    const { compactMinutes } = under('en').result.current
    expect(compactMinutes(0)).toBe('now')
    expect(compactMinutes(Number.NaN)).toBe('now')
    expect(compactMinutes(5)).toBe('5m')
    expect(compactMinutes(90)).toBe('1h')
    expect(compactMinutes(3 * 24 * 60)).toBe('3d')
  })

  it('counts days past a year, never reading years', () => {
    expect(under('en').result.current.compactMinutes(400 * 24 * 60)).toBe(
      '400d'
    )
    expect(under('ja').result.current.compactMinutes(400 * 24 * 60)).toBe(
      '400日'
    )
  })

  it('reads nothing for a missing time', () => {
    expect(under('en').result.current.compact(undefined)).toBe('')
  })

  it("says it in the reader's language", () => {
    const { compact } = under('es').result.current
    expect(compact(minutesBefore(0))).toBe('ahora')
    expect(compact(minutesBefore(5))).toBe('5 min')
    expect(compact(minutesBefore(150))).toBe('2 h')
    expect(compact(minutesBefore(3 * 24 * 60))).toBe('3 d')
  })

  it("keeps pw code's words whatever time strings the UI is given", () => {
    const { result } = renderHook(() => useCompactAgo(), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <IntlProvider locale='es' messages={es}>
          <UIStringsProvider strings={{ time: { minutes: n => `${n}m` } }}>
            {children}
          </UIStringsProvider>
        </IntlProvider>
      ),
    })
    expect(result.current.compactMinutes(5)).toBe('5 min')
  })

  it('reads each time once, however often it is shown', () => {
    const { compact } = under('en').result.current
    const at = '2026-11-13T11:17:30.125Z'
    const read = vi.spyOn(DateTime, 'fromISO')
    try {
      expect(compact(at)).toBe('42m')
      expect(compact(at)).toBe('42m')
      expect(read).toHaveBeenCalledTimes(1)
    } finally {
      read.mockRestore()
    }
  })

  it('re-reads the time every 30 seconds, not every second', () => {
    const hook = under('es')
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
