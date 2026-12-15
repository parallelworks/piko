import type { useFormatter } from 'use-intl'
import { isMachineDown, type PwCodeMachine } from './machine'
import { nameToEmoji } from './emojiShortcodes'
import type { PwCodeTranslator } from './messages'
import {
  type PwCodePendingApprovals,
  type PwCodeSession,
  sessionKey,
  waitsOnAnswer,
  waitsOnUsageLimit,
} from './session'
import type { PwCodeSessionStatus } from './types'

type Translate = PwCodeTranslator<'agents'>

/** A token count, compact, marked when it is an estimate. */
export function tokenCount(
  { t, format }: { t: Translate; format: ReturnType<typeof useFormatter> },
  count: number,
  estimated = false
): string {
  const value = format.number(count, {
    notation: 'compact',
    maximumFractionDigits: 1,
  })
  return estimated ? t('statusPanel.approx', { value }) : value
}

/** How a prompt refers to an image sent with it: `[Image #1]`. */
export const IMAGE_PLACEHOLDER = /\[Image #(\d+)\]/g

// The machine lists a first prompt only once the model has answered it, so a
// session started here shows what was sent until then.
const sentPreviews = new Map<string, string>()
const PREVIEW_MAX = 80

/** Mirrors the machine's preview of a first prompt, so the label does not
 *  change when the listed one arrives. */
export function rememberSentPrompt(machine: string, id: string, text: string) {
  const words = (text.replace(IMAGE_PLACEHOLDER, '').trim() || text)
    .split(/\s+/)
    .filter(Boolean)
    .join(' ')
  if (words) {
    sentPreviews.set(
      sessionKey({ machineId: machine, id }),
      words.length > PREVIEW_MAX ? `${words.slice(0, PREVIEW_MAX)}...` : words
    )
  }
}

/** The id is never a label: it is a timestamp the reader did not choose. */
export function sessionLabel(
  s: Pick<PwCodeSession, 'machineId' | 'id' | 'name' | 'autoName' | 'preview'>,
  t: Translate
): string {
  const label =
    s.name ||
    s.autoName ||
    s.preview ||
    sentPreviews.get(sessionKey(s)) ||
    t('sidebar.untitled')
  return label.replace(/:([\w+-]+):/g, (match, name: string) => {
    const key = name.toLowerCase()
    return Object.hasOwn(nameToEmoji, key) ? (nameToEmoji[key] ?? match) : match
  })
}

/** `resumeClock` writes when a usage limit resets, which is left out without it. */
export function sessionStatusText(
  s: {
    status: PwCodeSessionStatus
    liveHost?: string | undefined
    approvals?: PwCodePendingApprovals
    waitingForUsageLimit?: boolean | undefined
    usageLimitResumeAt?: string | undefined
  },
  t: Translate,
  resumeClock?: (at: string) => string
): string {
  if (s.status === 'awaiting_approval' && waitsOnAnswer(s.approvals)) {
    return t('status.awaiting_answer')
  }
  if (waitsOnUsageLimit(s)) {
    return s.usageLimitResumeAt && resumeClock
      ? t('status.usage_limit_until', {
          time: resumeClock(s.usageLimitResumeAt),
        })
      : t('status.usage_limit')
  }
  return t(`status.${s.status}`, { host: s.liveHost ?? '' })
}

const DOWN_STATUSES = [
  'no_daemon',
  'no_agent',
  'unreachable',
  'unsupported_agent',
  'starting',
  'stopped',
  'failed',
] as const

function isDownStatus(
  status: string
): status is (typeof DOWN_STATUSES)[number] {
  return (DOWN_STATUSES as readonly string[]).includes(status)
}

/** A dropped machine outranks the session's own state. */
export function sessionStateText(
  s: Parameters<typeof sessionStatusText>[0],
  machine: Pick<PwCodeMachine, 'status'> | undefined,
  t: Translate,
  resumeClock?: (at: string) => string
): string {
  if (!isMachineDown(machine)) {
    return sessionStatusText(s, t, resumeClock)
  }
  // A status newer than this package reads as the machine not answering.
  return t(
    `machine.${isDownStatus(machine.status) ? machine.status : 'unreachable'}`
  )
}

/** Why a machine's pw is too old to read sessions from. A computer's own pw
 *  dials in, with no pw agent between. */
function tooOldHint(
  machine: Pick<PwCodeMachine, 'agentVersion'> &
    Partial<Pick<PwCodeMachine, 'kind'>>,
  t: Translate
): string {
  const version = machine.agentVersion
  if (machine.kind === 'local') {
    return version
      ? t('machine.unsupportedComputerHintVersion', { version })
      : t('machine.unsupportedComputerHint')
  }
  return version
    ? t('machine.unsupportedHintVersion', { version })
    : t('machine.unsupportedHint')
}

export function machineHint(
  machine: Pick<PwCodeMachine, 'status' | 'error' | 'agentVersion'> &
    Partial<Pick<PwCodeMachine, 'kind'>>,
  t: Translate
): { text: string; detail?: string } | null {
  const detail = machine.error ? { detail: machine.error } : {}
  // A workspace whose pw could not start its daemon is running, and says why.
  if (
    machine.kind === 'workspace' &&
    machine.status !== 'connected' &&
    machine.status !== 'no_daemon'
  ) {
    return {
      text: t(
        machine.status === 'unsupported_agent'
          ? 'machine.workspaceOutdatedHint'
          : machine.status === 'starting'
            ? 'machine.workspaceStartingHint'
            : 'machine.workspaceDownHint'
      ),
      ...detail,
    }
  }
  switch (machine.status) {
    case 'connected':
      return null
    case 'no_daemon':
      return { text: t('machine.noDaemonHint'), ...detail }
    case 'no_agent':
      return { text: t('machine.noAgentHint'), ...detail }
    case 'unsupported_agent':
      return { text: tooOldHint(machine, t), ...detail }
    // A sandbox's own state says it all; the platform's words for it are English only.
    case 'starting':
      return { text: t('machine.startingHint') }
    case 'stopped':
      return { text: t('machine.stoppedHint') }
    case 'failed':
      return { text: t('machine.failedHint'), ...detail }
    case 'reconnecting':
      return { text: t('machine.reconnectingHint') }
    default:
      return { text: t('machine.unreachableHint'), ...detail }
  }
}

export function composerState(args: {
  unreachable: boolean
  /** Sending to an archived session restores it, as in the terminal. */
  archived: boolean
  machineName: string
  /** How long ago the transcript was last read, already abbreviated. */
  staleFor: string
  status: PwCodeSessionStatus | null
  liveHost: string | undefined
  /** What the session is waiting on while it awaits approval. */
  approvals?: PwCodePendingApprovals
  /** The `!` command this client is running on the machine, if any. */
  shellRun?: string | undefined
  t: Translate
}): { placeholder: string; hint: string; locked: boolean } {
  const {
    unreachable,
    archived,
    machineName,
    staleFor,
    status,
    liveHost,
    approvals,
    shellRun,
    t,
  } = args
  if (unreachable) {
    return {
      placeholder: t('detail.composerUnreachable', { machine: machineName }),
      hint: t('detail.footerUnreachable', { when: staleFor }),
      locked: true,
    }
  }
  if (status === 'live_elsewhere') {
    return {
      placeholder: t('detail.composerLiveElsewhere', { host: liveHost ?? '' }),
      hint: t('detail.footerLiveElsewhere'),
      locked: true,
    }
  }
  if (status === 'awaiting_approval') {
    const answer = waitsOnAnswer(approvals)
    return {
      placeholder: answer
        ? t('detail.composerAwaitingAnswer')
        : t('detail.composerAwaiting'),
      hint: answer
        ? t('detail.footerAwaitingAnswer')
        : t('detail.footerAwaiting'),
      locked: true,
    }
  }
  // The machine would refuse a second command while this one runs.
  if (shellRun) {
    return {
      placeholder: t('detail.composerShellRunning'),
      hint: t('detail.footerShellRunning', { command: shellRun }),
      locked: true,
    }
  }
  // The one caption on a composer that works: what it sends does more than send.
  if (archived) {
    return {
      placeholder: t('detail.composerArchived'),
      hint: t('detail.footerArchived'),
      locked: false,
    }
  }
  return {
    placeholder: t('detail.composerPlaceholder'),
    hint: '',
    locked: false,
  }
}
