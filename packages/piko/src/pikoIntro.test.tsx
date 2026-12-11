// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { useState } from 'react'
import { IntlProvider } from 'use-intl'
import en from '../locales/en'
import { intlWrapper } from '../test/sessionHost'
import { loadPwCodeMessages, pwCodeLocales } from './messages'
import {
  PIKO_INTRO_LINES,
  PIKO_REPOSITORY,
  pikoIntroFrames,
  usePikoIntro,
} from './pikoIntro'
import { pikoIntroSeenPreference } from './preferences'

type Listing = Parameters<typeof usePikoIntro>[1]['listing']

const USED: Listing = { sessions: [{ id: 's1' }] }

// Every reader's listing holds their own workspace, used or not.
const NEVER_USED = { machines: [{ id: 'workspace' }], sessions: [] }

function renderIntro(
  options: {
    loaded?: boolean
    reducedMotion?: boolean
    seen?: boolean
    listing?: Listing
  } = {},
  wrapper = intlWrapper()
) {
  const saved: boolean[] = []
  const hook = renderHook(
    ({ loaded, reducedMotion, listing }) => {
      const [seen, setSeen] = useState(options.seen ?? false)
      return usePikoIntro(
        [
          seen,
          next => {
            saved.push(next as boolean)
            setSeen(next)
          },
        ],
        { loaded, reducedMotion, listing }
      )
    },
    {
      wrapper,
      initialProps: {
        loaded: options.loaded ?? true,
        reducedMotion: options.reducedMotion ?? false,
        listing: 'listing' in options ? options.listing : USED,
      },
    }
  )
  return { ...hook, saved }
}

afterEach(() => {
  vi.useRealTimers()
})

describe('piko introduces itself', () => {
  it('is remembered in the account under its own key', () => {
    expect(pikoIntroSeenPreference).toEqual({
      key: 'agents:pikoIntroSeen',
      fallback: false,
    })
  })

  it('types pw code, takes it back and types piko, then shows the message a line at a time, in about two seconds', () => {
    const headings = pikoIntroFrames
      .map(f => f.heading)
      .filter((h, i, all) => h !== all[i - 1])
    expect(headings).toEqual([
      '',
      'p',
      'pw',
      'pw ',
      'pw c',
      'pw co',
      'pw cod',
      'pw code',
      'pw cod',
      'pw co',
      'pw c',
      'pw ',
      'pw',
      'p',
      '',
      'p',
      'pi',
      'pik',
      'piko',
    ])
    const total = pikoIntroFrames.reduce((sum, f) => sum + f.ms, 0)
    expect(total).toBeGreaterThanOrEqual(1800)
    expect(total).toBeLessThanOrEqual(2300)
    expect(pikoIntroFrames.at(-1)).toEqual({
      heading: 'piko',
      cursor: false,
      revealed: PIKO_INTRO_LINES,
      ms: 0,
    })
  })

  it('waits for the account before it opens, so a reader who closed it elsewhere never sees it', () => {
    const { result, rerender } = renderIntro({ loaded: false })
    expect(result.current.open).toBe(false)
    rerender({ loaded: true, reducedMotion: false, listing: USED })
    expect(result.current.open).toBe(true)
    expect(renderIntro({ seen: true }).result.current.open).toBe(false)
  })

  it('waits for the listing, and opens for a reader with a session', () => {
    const { result, rerender, saved } = renderIntro({ listing: undefined })
    expect(result.current.open).toBe(false)
    rerender({
      loaded: true,
      reducedMotion: false,
      listing: { sessions: [{ id: 's1' }] },
    })
    expect(result.current.open).toBe(true)
    expect(saved).toEqual([])
  })

  it('is remembered as said, without showing, to a reader who never used pw code, whose own workspace is listed', () => {
    const { result, saved } = renderIntro({ listing: NEVER_USED })
    expect(result.current.open).toBe(false)
    expect(saved).toEqual([true])
  })

  it('stays open once shown, though the listing empties under it', () => {
    const { result, rerender, saved } = renderIntro()
    expect(result.current.open).toBe(true)
    rerender({
      loaded: true,
      reducedMotion: false,
      listing: { sessions: [] },
    })
    expect(result.current.open).toBe(true)
    expect(saved).toEqual([])
  })

  it('plays each frame in turn and settles', () => {
    vi.useFakeTimers()
    const { result } = renderIntro()
    expect(result.current).toMatchObject({
      heading: '',
      cursor: true,
      revealed: 0,
      settled: false,
    })
    act(() => vi.advanceTimersByTime(pikoIntroFrames[0]?.ms ?? 0))
    expect(result.current.heading).toBe('p')
    for (const frame of pikoIntroFrames.slice(1)) {
      act(() => vi.advanceTimersByTime(frame.ms))
    }
    expect(result.current).toMatchObject({
      heading: 'piko',
      cursor: false,
      revealed: PIKO_INTRO_LINES,
      settled: true,
    })
  })

  it('finishes the typing at the first press, and closes and is remembered at the next', () => {
    vi.useFakeTimers()
    const { result, saved } = renderIntro()
    act(() => vi.advanceTimersByTime(400))
    expect(result.current.settled).toBe(false)

    act(() => result.current.advance())
    expect(result.current).toMatchObject({
      open: true,
      settled: true,
      heading: 'piko',
      revealed: PIKO_INTRO_LINES,
    })
    expect(saved).toEqual([])
    act(() => vi.advanceTimersByTime(3000))
    expect(result.current.heading).toBe('piko')

    act(() => result.current.advance())
    expect(saved).toEqual([true])
    expect(result.current.open).toBe(false)
  })

  it('shows the final state at once for a reader who asked for less motion', () => {
    vi.useFakeTimers()
    const { result, saved } = renderIntro({ reducedMotion: true })
    expect(result.current).toMatchObject({
      open: true,
      settled: true,
      heading: 'piko',
      cursor: false,
      revealed: PIKO_INTRO_LINES,
    })
    expect(vi.getTimerCount()).toBe(0)
    act(() => result.current.advance())
    expect(saved).toEqual([true])
  })

  it('says what changed, where piko is published, and how to start it', () => {
    const { result } = renderIntro()
    expect(result.current).toMatchObject({
      title: 'piko',
      news: "pw code is now piko, and it's going open source.",
      repository: {
        href: PIKO_REPOSITORY,
        label: 'github.com/parallelworks/piko',
      },
      carryOver: 'Your sessions, settings and skills carry over.',
      done: 'Got it',
    })
    expect(result.current.start).toEqual([
      { text: 'Start it with ', command: false },
      { text: 'piko', command: true },
      { text: ' or ', command: false },
      { text: 'pw piko', command: true },
      { text: '; ', command: false },
      { text: 'pw code', command: true },
      { text: ' still works.', command: false },
    ])
  })

  it.each(pwCodeLocales.filter(l => l !== 'en'))(
    'keeps every command untranslated in %s',
    async locale => {
      const messages = await loadPwCodeMessages(locale)
      const wrapper = ({ children }: { children: ReactNode }) => (
        <IntlProvider locale={locale} messages={messages}>
          {children}
        </IntlProvider>
      )
      const { result } = renderIntro({}, wrapper)
      expect(
        result.current.start.filter(p => p.command).map(p => p.text)
      ).toEqual(['piko', 'pw piko', 'pw code'])
      expect(result.current.news).toContain('pw code')
      expect(result.current.news).toContain('piko')
      expect(result.current.done).not.toBe(en.agents.pikoIntro.done)
    }
  )
})
