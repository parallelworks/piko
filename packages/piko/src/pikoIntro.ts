import { useCallback, useEffect, useMemo, useState } from 'react'
import { usePwCodeTranslations } from './messages'
import type { PwCodePreferenceState } from './preferences'

/** Where piko's source is published. */
export const PIKO_REPOSITORY = 'https://github.com/parallelworks/piko'

const WAS = 'pw code'
const NOW = 'piko'

/** The message's lines, in the order they appear: the news, the repository,
 *  how to start piko, and what carries over to it. */
export const PIKO_INTRO_LINES = 4

/** A step of the introduction: the heading as typed so far, and how many of
 *  the message's lines show under it. */
export interface PwCodePikoIntroFrame {
  heading: string
  cursor: boolean
  revealed: number
  /** How long it shows before the next step; the last one stays. */
  ms: number
}

const SETTLED: PwCodePikoIntroFrame = {
  heading: NOW,
  cursor: false,
  revealed: PIKO_INTRO_LINES,
  ms: 0,
}

function introFrames(): PwCodePikoIntroFrame[] {
  const frames: PwCodePikoIntroFrame[] = []
  const typed = (heading: string, ms: number) =>
    frames.push({ heading, cursor: true, revealed: 0, ms })
  typed('', 120)
  for (let i = 1; i <= WAS.length; i++) {
    typed(WAS.slice(0, i), i === WAS.length ? 320 : 60)
  }
  for (let i = WAS.length - 1; i >= 0; i--) {
    const heading = WAS.slice(0, i)
    typed(heading, heading === 'pw ' ? 200 : heading === '' ? 120 : 40)
  }
  for (let i = 1; i <= NOW.length; i++) {
    typed(NOW.slice(0, i), i === NOW.length ? 200 : 70)
  }
  for (let revealed = 1; revealed < PIKO_INTRO_LINES; revealed++) {
    frames.push({ heading: NOW, cursor: false, revealed, ms: 70 })
  }
  frames.push(SETTLED)
  return frames
}

/** The heading typed as pw code, taken back a letter at a time and typed as
 *  piko, then the message a line at a time: about two seconds in all, as pw
 *  code's terminal plays it. */
export const pikoIntroFrames: readonly PwCodePikoIntroFrame[] = introFrames()

const LAST = pikoIntroFrames.length - 1

/** A sentence in parts, each command its own part, which a host shows as code. */
export type PwCodeTextWithCommands = readonly {
  text: string
  command: boolean
}[]

const START_COMMANDS = {
  piko: 'piko',
  pwPiko: 'pw piko',
  pwCode: 'pw code',
} as const

type StartCommand = keyof typeof START_COMMANDS

const START_NAMES = Object.keys(START_COMMANDS) as StartCommand[]

// Private-use characters no message uses mark where each command goes, so one message keeps the sentence whole.
const MARK = 0xe000

function withCommands(
  message: (marks: Record<StartCommand, string>) => string
): PwCodeTextWithCommands {
  const marks = Object.fromEntries(
    START_NAMES.map((name, i) => [name, String.fromCharCode(MARK + i)])
  ) as Record<StartCommand, string>
  const parts: { text: string; command: boolean }[] = []
  let text = ''
  for (const char of message(marks)) {
    const name = START_NAMES[char.charCodeAt(0) - MARK]
    if (!name) {
      text += char
      continue
    }
    if (text) {
      parts.push({ text, command: false })
      text = ''
    }
    parts.push({ text: START_COMMANDS[name], command: true })
  }
  if (text) {
    parts.push({ text, command: false })
  }
  return parts
}

/** The introduction that says pw code is now piko, which the host shows over
 *  pw code's pages until the reader closes it. */
export interface PwCodePikoIntro {
  open: boolean
  /** The heading as typed so far, which changes too often to read aloud:
   *  `title` names the introduction instead. */
  heading: string
  /** A block cursor follows the heading while it is typed. */
  cursor: boolean
  /** How many of the message's lines show, of `PIKO_INTRO_LINES`. */
  revealed: number
  /** Typing is over: the introduction shows as it stays. */
  settled: boolean
  title: string
  news: string
  repository: { href: string; label: string }
  start: PwCodeTextWithCommands
  carryOver: string
  /** Names the button that closes it. */
  done: string
  /** The button, Escape or the backdrop: finishes the typing, and closes the
   *  introduction once it is finished, which it remembers. */
  advance: () => void
}

/** Introduces piko once per reader who used pw code before, which a session
 *  in `listing` shows: open while `seen` is false, but only once `loaded`
 *  says it is the account's own answer and not the fallback, so a reader who
 *  closed it elsewhere never sees it flash. A machine alone shows nothing, as
 *  every listing holds the reader's own workspace. A reader with no session
 *  listed never knew pw code, so it is remembered as said without showing.
 *  Once open it stays until closed, whatever the listing does meanwhile.
 *  With `reducedMotion` it opens as it stays, with nothing typed. */
export function usePikoIntro(
  [seen, setSeen]: PwCodePreferenceState<boolean>,
  {
    loaded,
    listing,
    reducedMotion,
  }: {
    loaded: boolean
    /** The reader's sessions; undefined until they load. */
    listing: { sessions?: readonly unknown[] | null | undefined } | undefined
    reducedMotion: boolean
  }
): PwCodePikoIntro {
  const t = usePwCodeTranslations('agents')
  const used = listing && (listing.sessions?.length ?? 0) > 0
  const due = loaded && !seen && used === true
  const [shown, setShown] = useState(false)
  if (due && !shown) {
    setShown(true)
  }
  const open = !seen && (due || shown)
  const unknown = loaded && !seen && !shown && used === false
  useEffect(() => {
    if (unknown) {
      setSeen(true)
    }
  }, [unknown, setSeen])
  const [step, setStep] = useState(0)
  const settled = reducedMotion || step >= LAST
  const frame = settled ? SETTLED : (pikoIntroFrames[step] ?? SETTLED)
  useEffect(() => {
    if (!open || settled) {
      return
    }
    const timer = setTimeout(() => setStep(next => next + 1), frame.ms)
    return () => clearTimeout(timer)
  }, [open, settled, frame])
  const advance = useCallback(() => {
    if (settled) {
      setSeen(true)
    } else {
      setStep(LAST)
    }
  }, [settled, setSeen])
  const words = useMemo(
    () => ({
      title: NOW,
      news: t('pikoIntro.news'),
      repository: {
        href: PIKO_REPOSITORY,
        label: PIKO_REPOSITORY.replace('https://', ''),
      },
      start: withCommands(marks => t('pikoIntro.start', marks)),
      carryOver: t('pikoIntro.carryOver'),
      done: t('pikoIntro.done'),
    }),
    [t]
  )
  return {
    open,
    heading: frame.heading,
    cursor: frame.cursor,
    revealed: frame.revealed,
    settled,
    ...words,
    advance,
  }
}
