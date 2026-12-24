import type {
  ApprovalAnswerValue,
  ApprovalPart,
} from '@parallelworks/ui/ai/headless'
import { useCallback, useEffect, useRef } from 'react'
import { type PwCodeHandoffChat, chatHandoffPrompt } from './chatHandoff'
import {
  type PwCodePalette,
  type PwCodeSlashCommand,
  folderCommands,
  paletteOptions,
} from './command'
import type { PwCodeApi } from './createPwCodeApi'
import { folderCommand, folderPath, folderProblem } from './directories'
import { loadErrorMessage } from './loadError'
import {
  isComputer,
  isSandbox,
  isStarting,
  isWorkspace,
  type PwCodeMachine,
} from './machine'
import type { PwCodeTranslator } from './messages'
import type { runsClaude } from './models'
import { isActiveSession, type PwCodeSession } from './session'
import { RC_SETUP, setupGuideShown } from './setupGuide'
import type { PwCodeStartLocation, PwCodeStartMachine } from './startSession'
import { approvalToPart, type TranscriptWords } from './transcript'
import type { PwCodeApprovalRequest } from './types'
import { machineHint, sessionStateText } from './wording'

type Translate = PwCodeTranslator<'agents'>

/** As many sessions as a new chat offers starters, so the page fits. */
export const START_SHORTLIST = 4

/** The sessions a start page offers to pick back up: the live ones, then the
 *  idle ones, each newest first as `triageSessions` orders them. */
export function startShortlist<S>(
  triage: { active: readonly S[]; idle: readonly S[] },
  size = START_SHORTLIST
): S[] {
  return [...triage.active, ...triage.idle].slice(0, size)
}

/** A shortlisted session that is live shows a mark named by its state, which
 *  nothing else on its row spells out; one at rest shows none. */
export function shortlistMark(
  session: Parameters<typeof sessionStateText>[0],
  machine: Pick<PwCodeMachine, 'status'> | undefined,
  t: Translate
): { label: string } | null {
  return isActiveSession(session)
    ? { label: sessionStateText(session, machine, t) }
    : null
}

/** When a session began waiting on the reader: its first pending question,
 *  else its last change. */
export function waitingSince(
  s: Pick<PwCodeSession, 'updatedAt'> & {
    approvals?: readonly Pick<PwCodeApprovalRequest, 'createdAt'>[] | null
  }
): string | undefined {
  return s.approvals?.[0]?.createdAt ?? s.updatedAt
}

/** What a session waiting on the reader asks, answerable where it is listed,
 *  or, when the listing carries none of its questions, `inSession`: a line
 *  sending the reader into the session to answer. */
export function waitingQuestions(
  s: { approvals?: readonly PwCodeApprovalRequest[] | null },
  words: Pick<TranscriptWords, 'allowDirectory'>,
  t: Translate
): { questions: ApprovalPart[]; inSession: string | null } {
  const questions = (s.approvals ?? []).map(req => approvalToPart(req, words))
  return {
    questions,
    inSession: questions.length > 0 ? null : t('dash.answerInSession'),
  }
}

/** A start page around its composer, from the listing `api.useSessions` reads. */
export interface PwCodeStartScreen {
  /** The listing has yet to answer. */
  loading: boolean
  /** Shown in place of the page while the listing never loaded, since an
   *  empty one would read as having no sessions: why, or undefined for the
   *  host's own line. */
  failed: { message: string | undefined } | null
  /** Otherwise no machine lets a session start here and no sandbox is
   *  offered. A machine not answering keeps it: such a machine reports
   *  starting off, so the menu says why rather than sending the reader to
   *  that setting. */
  showComposer: boolean
  /** The host shows `machineSetupGuide` under the composer while no computer
   *  of the reader's lets a session start from here, until they hide it,
   *  which `hideable` offers. With no composer it can't be hidden. */
  setup: { hideable: boolean } | null
  /** Nothing is listed, so the host explains how sessions appear
   *  (`howSessionsAppear`); the setup guide says it instead while shown. */
  explainEmpty: boolean
  /** Answers a listed session's question, then reads the listing again;
   *  resolves to the refusal in `describeError`'s words, or null. */
  answer: (
    session: Pick<PwCodeSession, 'machineId' | 'id'>,
    approvalId: string,
    value: ApprovalAnswerValue
  ) => Promise<string | null>
}

export function useStartScreen(
  api: Pick<PwCodeApi, 'useSessions' | 'answerApproval'>,
  {
    location,
    describeError,
    sandboxOffered = false,
    setupHidden = false,
  }: {
    location: {
      startable: readonly unknown[]
      down: readonly unknown[]
      /** The machine a start waits for, which can have left the listing. */
      pending?: unknown
    }
    /** Words a refusal or failure for the reader. */
    describeError: (error: unknown) => string
    /** A sandbox can be started, so the composer has somewhere to start one. */
    sandboxOffered?: boolean | undefined
    /** The reader hid the setup guide (`setupGuideHiddenPreference`). */
    setupHidden?: boolean | undefined
  }
): PwCodeStartScreen {
  const { data, error, mutate } = api.useSessions()
  const answer = useCallback<PwCodeStartScreen['answer']>(
    async (session, approvalId, value) => {
      const refusal = await api.answerApproval(
        session.machineId,
        session.id,
        approvalId,
        value
      )
      if (refusal) {
        return describeError(refusal)
      }
      void mutate()
      return null
    },
    [api, describeError, mutate]
  )
  const loading = data === undefined
  const showComposer =
    loading ||
    location.startable.length > 0 ||
    location.down.length > 0 ||
    !!location.pending ||
    sandboxOffered
  const setup =
    !loading &&
    setupGuideShown(data.machines ?? []) &&
    (!setupHidden || !showComposer)
      ? { hideable: showComposer }
      : null
  return {
    loading,
    failed:
      error && !data
        ? { message: loadErrorMessage(error, describeError) }
        : null,
    showComposer,
    setup,
    explainEmpty: !loading && !setup && (data.sessions ?? []).length === 0,
    answer,
  }
}

/** How a link to a session stands: still being looked for, or missing from
 *  the listing; null without one. */
export type PwCodeSessionLinkState = 'resolving' | 'missing' | null

/** Follows a link that names only a session, since the machine listed with
 *  it is not known where the link was printed: once the listing names the
 *  session, `open` takes it to the session. */
export function useSessionLink<S extends Pick<PwCodeSession, 'id'>>(
  session: string | undefined,
  listing: { sessions: readonly S[]; loading: boolean },
  open: (found: S) => void
): PwCodeSessionLinkState {
  const found = session
    ? listing.sessions.find(s => s.id === session)
    : undefined
  const latest = useRef(open)
  latest.current = open
  useEffect(() => {
    if (found) {
      latest.current(found)
    }
  }, [found])
  if (!session) {
    return null
  }
  return found || listing.loading ? 'resolving' : 'missing'
}

/** The card over the composer while a link to a session is followed: news
 *  while it is looked for, a warning once the listing lacks it. Null without
 *  a link. */
export function sessionLinkNotice(
  state: PwCodeSessionLinkState,
  session: string | undefined,
  t: Translate
): { text: string; tone: 'neutral' | 'warning' } | null {
  if (state === null) {
    return null
  }
  const missing = state === 'missing'
  const values = { id: session ?? '' }
  return {
    text: missing
      ? t('start.linkMissing', values)
      : t('start.linkResolving', values),
    tone: missing ? 'warning' : 'neutral',
  }
}

/** The directory's palette led by AI accounts. Archiving needs a session. */
export function startCommands(
  palette: PwCodePalette | null,
  _machine: Parameters<typeof runsClaude>[0],
  t: Translate,
  canAddDirectory?: boolean
): PwCodeSlashCommand[] {
  const commands = paletteOptions(palette, t('aiAccounts.command'))
  return folderCommands(commands, t('start.addFolderCommand'), canAddDirectory)
}

/** Undefined leaves the prompt to the session starter; false keeps it in the composer. */
export function startFolderCommand(
  prompt: string,
  location: PwCodeStartLocation<PwCodeStartMachine> | undefined,
  t: Translate,
  warn: (problem: string) => void
): boolean | undefined {
  const folder = folderCommand(prompt)
  if (!folder) {
    return undefined
  }
  if (!location?.canAddDirectory) {
    warn(t('start.addFolderUnavailable'))
    return false
  }
  const path = folderPath(folder.path, location.directory)
  const problem = folderProblem(
    path,
    [location.directory, ...location.addDirs],
    t
  )
  if (problem) {
    warn(problem)
    return false
  }
  location.addDirectory(path)
  return true
}

/** A machine as the start page's menu offers it. */
export interface PwCodeMachineChoice {
  id: string
  label: string
  /** A computer or a resource, or for one not answering, why. */
  description: string | undefined
  checked: boolean
  disabled: boolean
}

/** The machines a session can start on, then the ones not answering, each
 *  saying why, so a missing machine can be traced. With both, the ones not
 *  answering go under `downLabel`; with one kind only, it stands alone.
 *  `closed` are the computers that answer but don't let a session start
 *  from here, each saying how to let it. */
export interface PwCodeMachineMenu {
  startable: PwCodeMachineChoice[]
  down: PwCodeMachineChoice[]
  closed: PwCodeMachineChoice[]
  downLabel: string | undefined
  /** Picks a machine; the one picked already stays as it is, and the start stays on it. */
  pick: (id: string) => void
}

export function machineMenu<M extends PwCodeStartMachine>(
  location: Pick<
    PwCodeStartLocation<M>,
    'startable' | 'down' | 'machine' | 'pickMachine'
  > &
    Partial<Pick<PwCodeStartLocation<M>, 'pending' | 'closed' | 'stay'>>,
  t: Translate
): PwCodeMachineMenu {
  const { pending } = location
  // The machine a start waits for is the choice already made, saying why it waits.
  const picked = location.machine?.id ?? pending?.id
  const startable = [...(pending ? [pending] : []), ...location.startable].map(
    m => ({
      id: m.id,
      label: m.name,
      description:
        m === pending ? machineHint(m, t)?.text : machineDescription(m, t),
      checked: m.id === picked,
      disabled: false,
    })
  )
  const down = location.down
    .filter(m => m !== pending)
    .map(m => ({
      id: m.id,
      label: m.name,
      description: machineHint(m, t)?.text,
      checked: false,
      disabled: true,
    }))
  return {
    startable,
    down,
    closed: (location.closed ?? []).map(m => ({
      id: m.id,
      label: m.name,
      description: t('machine.startOffHint', { command: RC_SETUP }),
      checked: false,
      disabled: true,
    })),
    downLabel:
      startable.length > 0 && down.length > 0
        ? t('start.notAnswering', { count: down.length })
        : undefined,
    pick: id => {
      if (id === picked) {
        location.stay?.()
      } else {
        location.pickMachine(id)
      }
    },
  }
}

/** What a machine is, and the pw it runs when its daemon said. */
function machineDescription(
  m: Pick<PwCodeStartMachine, 'kind' | 'pwVersion' | 'pwUpdate'>,
  t: Translate
): string {
  const kind = isWorkspace(m)
    ? t('machine.workspace')
    : isComputer(m)
      ? t('machine.computer')
      : isSandbox(m)
        ? t('machine.sandbox')
        : t('machine.resource')
  if (m.pwUpdate) {
    return t('machine.withUpdate', { kind })
  }
  return m.pwVersion
    ? t('machine.withVersion', { kind, version: m.pwVersion })
    : kind
}

/** The chip naming the machine a session starts on, which opens the
 *  `machineMenu`: the machine's name after a dot in the `success` tone, since
 *  only a machine that answers can be chosen, or, until one is, a call to
 *  choose one and no dot. While the machines are still being listed
 *  (`finding`), it says so and opens nothing; while a start waits for a
 *  machine (`pending`), it says for which and still opens the menu; `true`
 *  is the workspace starting. `label` names the chip's action. */
export function machineChip(
  machine: Pick<PwCodeStartMachine, 'name'> | undefined,
  t: Translate,
  finding = false,
  pending:
    | boolean
    | Pick<PwCodeStartMachine, 'name' | 'kind' | 'status'>
    | undefined = false
): { text: string; label: string; dot: 'success' | null; waiting: boolean } {
  if (finding) {
    const text = t('start.findingMachines')
    return { text, label: text, dot: null, waiting: true }
  }
  const choose = t('start.chooseMachine')
  if (machine) {
    return { text: machine.name, label: choose, dot: 'success', waiting: false }
  }
  if (pending) {
    return {
      text:
        pending === true || (isWorkspace(pending) && isStarting(pending))
          ? t('start.workspaceStarting')
          : t('start.waitingFor', { machine: pending.name }),
      label: choose,
      dot: null,
      waiting: true,
    }
  }
  return { text: choose, label: choose, dot: null, waiting: false }
}

/** Name the destination so the reader knows where the held prompt will go. */
export function heldCard(
  location: {
    machine?: Pick<PwCodeStartMachine, 'name' | 'kind'> | undefined
    pending?: Pick<PwCodeStartMachine, 'name' | 'kind'> | undefined
  },
  t: Translate
): string {
  const on = location.machine ?? location.pending
  return on && !isWorkspace(on)
    ? t('start.heldCardMachine', { machine: on.name })
    : t('start.heldCard')
}

/** Why nothing can be sent while the machine a start waits for is down, and
 *  that the start is kept for it; null while a prompt can be sent or held. */
export function startAwayNotice(
  location: Pick<
    PwCodeStartLocation<PwCodeStartMachine>,
    'pending' | 'holdsFor'
  >,
  t: Translate
): string | null {
  const { pending, holdsFor } = location
  if (!pending || holdsFor) {
    return null
  }
  return isWorkspace(pending)
    ? (machineHint(pending, t)?.text ?? null)
    : t('start.awayCard', { machine: pending.name })
}

/** A chat handed to a new session, while it loads or once it failed to. */
export interface PwCodeStartHandoff {
  conversation: PwCodeHandoffChat | undefined
  error: unknown
}

/** How a start carries a chat handed to it: it waits until the chat has
 *  arrived, since starting sooner would quietly leave it behind, then sends
 *  the chat after what was typed. A chat that failed to load holds nothing
 *  back. */
export function chatHandoffStart(
  handoff: PwCodeStartHandoff | undefined,
  t: Translate,
  /** Words a failure for the reader. */
  describeError: (error: unknown) => string
): {
  waiting: boolean
  firstPrompt: ((typed: string) => string) | undefined
  /** The composer's placeholder; once the chat has arrived, it asks what to do with it. */
  placeholder: string
  /** The card above the composer naming the chat, or saying it is loading
   *  or why it failed to, which is a warning; null without a chat. */
  notice: {
    text: string
    failed: boolean
    tone: 'neutral' | 'warning'
  } | null
} {
  const conversation = handoff?.conversation
  return {
    waiting: !!handoff && !conversation && !handoff.error,
    firstPrompt: conversation
      ? typed => chatHandoffPrompt(conversation, typed, t)
      : undefined,
    placeholder: conversation
      ? t('start.handoffPlaceholder')
      : t('start.composerPlaceholder'),
    notice: handoff ? handoffNotice(handoff, t, describeError) : null,
  }
}

function handoffNotice(
  { conversation, error }: PwCodeStartHandoff,
  t: Translate,
  describeError: (error: unknown) => string
): { text: string; failed: boolean; tone: 'neutral' | 'warning' } {
  if (error) {
    return { text: describeError(error), failed: true, tone: 'warning' }
  }
  return {
    text: conversation
      ? t('start.handoffCard', {
          title: conversation.title || t('start.handoffUntitled'),
        })
      : t('start.handoffLoading'),
    failed: false,
    tone: 'neutral',
  }
}
