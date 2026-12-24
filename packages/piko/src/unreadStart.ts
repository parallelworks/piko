import type { ChatMessage, PermissionMode } from '@parallelworks/ui/ai/headless'
import { useEffect, useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import { slashAction } from './command'
import type { PwCodeApi } from './createPwCodeApi'
import { startWireMode } from './permissions'
import { initialTranscript } from './transcript'
import type { PwCodeImage } from './types'
import type { PwCodeConversation } from './useConversation'
import type { PwCodeOpeningPrompt } from './useTranscript'

/** What a session was started with, for the start screen to open on again. The
 *  model, effort and account come back from the reader's saved preferences. */
export interface PwCodeStartDraft {
  /** As typed, before a command or its images made the first message of it. */
  prompt: string
  machine: string
  directory: string
  addDirs: string[]
  mode: PermissionMode
  group?: string | undefined
  /** The images that went with it, whole, each under the placeholder the prompt may name. */
  images: readonly { placeholder: string; preview: PwCodeImage }[]
}

/** How a host goes back to its start screen from a session nothing came of. */
export interface PwCodeStartAgain {
  /** Shows the start screen in place of the session, which opens on the API's `useStartDraft`. */
  show: () => void
  /** Whether the session's composer holds anything, images included, which
   *  leaving would lose. Read as the first message comes back. */
  drafting: () => boolean
}

/** A line the session filed itself, such as a hook's, is no message. */
function onlyNotices(messages: readonly ChatMessage[]): boolean {
  return messages.every(
    m =>
      m.role === 'assistant' &&
      (m.parts ?? []).every(p => p.kind === 'notice' || p.kind === 'warning')
  )
}

function unmarked(
  session: Pick<Schemas['AgentSession'], 'name' | 'pinnedAt' | 'archivedAt'>
): boolean {
  return !session.name && !session.pinnedAt && !session.archivedAt
}

/** Whether this window knows of nothing in the session. */
function looksUnused({
  session,
  goal,
  liveState,
  transcript,
  queued,
  sending,
  subagents,
  shells,
}: PwCodeConversation): boolean {
  return (
    !!session &&
    unmarked(session) &&
    !(liveState ?? session).worktree &&
    !goal &&
    !!transcript &&
    onlyNotices(transcript.messages) &&
    queued.length === 0 &&
    !sending &&
    subagents.length === 0 &&
    shells.length === 0
  )
}

/** Whether the session still has the mode and the folders it was started with:
 *  the start screen would undo a change to either. A typed `/plan` puts the
 *  session in plan mode itself, and a folder a settings file lists opens in
 *  the next session too. */
function asStarted(
  { liveState, detail, addDirs }: PwCodeConversation,
  start: PwCodeStartDraft,
  opened: readonly string[]
): boolean {
  const mode = (liveState ?? detail)?.permissionMode
  const planned = slashAction(start.prompt, {}).kind === 'plan'
  const open = addDirs ?? []
  return (
    (!mode ||
      mode === startWireMode(start.mode) ||
      (planned && mode === 'plan')) &&
    opened.every(path => open.some(dir => dir.path === path)) &&
    open.every(dir => !!dir.scopes?.length || opened.includes(dir.path))
  )
}

function startToReturnTo(
  conversation: PwCodeConversation,
  { start, addDirs = [] }: PwCodeOpeningPrompt
): PwCodeStartDraft | undefined {
  return start && asStarted(conversation, start, addDirs) ? start : undefined
}

/** Whether the machine has nothing in the session either. A message another
 *  window steered into the turn shows only here until the model is handed it.
 *  The machine can name `ended`, the turn stopped, for a moment past its end. */
function isUnused(read: Schemas['AgentSessionDetail'], ended: string): boolean {
  return (
    unmarked(read) &&
    !read.worktree &&
    !read.goal &&
    (!read.turnId || read.turnId === ended) &&
    !read.queued?.length &&
    !read.steered?.length &&
    !read.approvals?.length &&
    !read.historyStart &&
    onlyNotices(initialTranscript(read).messages)
  )
}

/** Shows the start screen again, as it was, once a stop asked for here hands
 *  back a session's first message and leaves the session empty, then deletes
 *  that session. True from the render that sees the message come back, which
 *  then must not go to the session's own composer. */
export function useUnreadStart({
  api,
  machine,
  sessionId,
  conversation,
  stopAsked,
  listsPending,
  startAgain,
}: {
  api: Pick<
    PwCodeApi,
    'holdStartDraft' | 'readSessionDetail' | 'useSessionMutations'
  >
  machine: string
  sessionId: string
  conversation: PwCodeConversation
  stopAsked: boolean
  /** Whether a read of the session lists the messages waiting in it. Without
   *  that, one another window sent can't be ruled out, so the session stays. */
  listsPending: boolean
  startAgain: PwCodeStartAgain | undefined
}): boolean {
  const { deleteSession } = api.useSessionMutations()
  const { unreadOpening, takeBackPending } = conversation
  const [stays, setStays] = useState(false)
  const left = useRef(false)
  const opening =
    startAgain && stopAsked && !stays && looksUnused(conversation)
      ? unreadOpening
      : undefined
  const start = opening && startToReturnTo(conversation, opening)
  const turnId = opening?.turnId
  const host = useRef(startAgain)
  host.current = startAgain
  useEffect(() => {
    if (!start || !turnId || !host.current || left.current) {
      return
    }
    if (host.current.drafting()) {
      setStays(true)
      return
    }
    left.current = true
    api.holdStartDraft(start)
    // The draft has it now, so a session that stays must not give it back too.
    void takeBackPending()
    host.current.show()
    if (!listsPending) {
      return
    }
    const deleteUnused = async () => {
      const read = await api.readSessionDetail(machine, sessionId)
      if (isUnused(read, turnId)) {
        await deleteSession({ machineId: machine, id: sessionId })
      }
    }
    // Nothing of the reader's is lost with a session that could not be read or deleted: it stays listed.
    void deleteUnused().catch(() => {})
  }, [
    api,
    deleteSession,
    listsPending,
    machine,
    sessionId,
    start,
    turnId,
    takeBackPending,
  ])
  return !!start
}
