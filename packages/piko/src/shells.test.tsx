// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import en from './locales/en'
import ja from './locales/ja'
import { usePwCodeBackgroundShells, useShellsNote } from './shells'

const checks = {
  id: 'bash-4',
  command: 'gh pr checks 25180 --watch',
  started: '2026-12-11T19:38:23Z',
}
const errors = {
  id: 'monitor-5',
  command: 'tail -F server.log | grep --line-buffered ERROR',
  started: '2026-12-11T19:40:00Z',
}

function wrapperIn(locale: 'en' | 'ja') {
  return ({ children }: { children: ReactNode }) => (
    <IntlProvider
      locale={locale}
      timeZone='UTC'
      messages={locale === 'en' ? en : ja}
    >
      {children}
    </IntlProvider>
  )
}

describe('usePwCodeBackgroundShells', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
    vi.setSystemTime(new Date('2026-12-11T19:40:23Z'))
  })
  afterEach(() => vi.useRealTimers())

  it('counts them as the terminal does, by what kind of command each is', () => {
    const label = (shells: (typeof checks)[]) =>
      renderHook(() => usePwCodeBackgroundShells({ shells, open: false }), {
        wrapper: wrapperIn('en'),
      }).result.current?.label
    expect(label([checks])).toBe('1 shell')
    expect(label([errors])).toBe('1 monitor')
    expect(label([checks, errors])).toBe('2 background tasks')
    expect(label([])).toBeUndefined()
  })

  it('lists each with how long it has run, ticking while the list is open', () => {
    const { result } = renderHook(
      () => usePwCodeBackgroundShells({ shells: [checks], open: true }),
      { wrapper: wrapperIn('en') }
    )
    expect(result.current?.rows).toEqual([
      {
        id: 'bash-4',
        command: 'gh pr checks 25180 --watch',
        elapsed: '2m 0s',
        stopLabel: 'Stop gh pr checks 25180 --watch',
      },
    ])
    act(() => vi.advanceTimersByTime(5000))
    expect(result.current?.rows[0]?.elapsed).toBe('2m 5s')
  })

  it('shows a command the model wrote with hidden characters on one safe line', () => {
    const escape = String.fromCharCode(0x1b)
    const override = String.fromCharCode(0x202e)
    const { result } = renderHook(
      () =>
        usePwCodeBackgroundShells({
          shells: [{ ...checks, command: `make test${escape}[2J${override}` }],
          open: false,
        }),
      { wrapper: wrapperIn('en') }
    )
    const shown = result.current?.rows[0]?.command ?? ''
    expect(shown).toContain('make test')
    expect(shown).not.toContain(escape)
    expect(shown).not.toContain(override)
  })
})

describe('useShellsNote', () => {
  it('adds what still runs to a turn’s line in the reader’s language, and nothing while none does', () => {
    const note = (locale: 'en' | 'ja', shells: (typeof checks)[]) =>
      renderHook(() => useShellsNote(shells), { wrapper: wrapperIn(locale) })
        .result.current
    expect(note('en', [checks])?.('✻ Brewed for 18s · done 7:38 PM')).toBe(
      '✻ Brewed for 18s · done 7:38 PM · 1 shell still running'
    )
    expect(note('ja', [checks, errors])?.('✻ line')).toBe(
      '✻ line · 2 個のバックグラウンドタスクが実行中'
    )
    expect(note('en', [])).toBeNull()
  })
})
