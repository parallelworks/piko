import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { IntlProvider } from 'use-intl'
import en from '../locales/en'
import type { PwCodeSwitcherAgent } from '../src/agentSwitcher'
import type { Schemas } from '../src/apiClient'
import { createPwCodeApi } from '../src/createPwCodeApi'
import { isSession } from '../src/session'
import type { PwCodeImageRef } from '../src/types'
import type { PwCodeStartAgain } from '../src/unreadStart'
import type { OnBranched } from '../src/useBranch'
import { usePwCodeComposer } from '../src/useComposer'
import {
  type PwCodeImageFile,
  useComposerImages,
} from '../src/useComposerImages'
import { usePwCodeConversation } from '../src/useConversation'
import { usePwCodeSubagent } from '../src/useSubagent'
import { type Call, fakeApi, type PagedHistory, type Reply } from './fakeApi'
import {
  FakeSocket,
  feedSockets,
  lastSocket,
  openFakeSocket,
} from './fakeSocket'

const shown = new Set<() => void>()

export type Session = Schemas['AgentSession']
export type SessionDetail = Schemas['AgentSessionDetail']
export type Machine = Schemas['AgentMachine']

export const machine = (over: Partial<Machine> = {}): Machine => ({
  id: 'm1',
  name: 'Workstation',
  kind: 'local',
  owner: 'carol',
  status: 'connected',
  claudeCodeAllowed: false,
  ...over,
})

export const session = (over: Partial<Session> = {}): Session => ({
  machineId: 'm1',
  id: 's1',
  name: 'Fix the tests',
  preview: 'p',
  createdAt: '2026-11-12T10:00:00Z',
  updatedAt: '2026-11-12T10:05:00Z',
  workspace: '/home/carol/core',
  model: 'sonnet',
  status: 'idle',
  messages: 0,
  ...over,
})

export const detail = (over: Partial<SessionDetail> = {}): SessionDetail => ({
  ...session(),
  history: [],
  lastSeq: 0,
  ...over,
})

export const subagentDetail = (
  over: Partial<Schemas['SubagentDetail']> = {}
): Schemas['SubagentDetail'] => ({
  id: 'task-1',
  description: 'Map ingress routes',
  agentType: 'explore',
  status: 'done',
  history: [{ kind: 'user', text: 'Map the routes', fromMain: true }],
  approvals: [],
  lastSeq: 5,
  ...over,
})

export const describeError = (error: unknown) =>
  `refused: ${(error as { code?: string } | null)?.code ?? String(error)}`

export function intlWrapper() {
  const cache = new Map()
  return ({ children }: { children: ReactNode }) => (
    <SWRConfig
      value={{
        provider: () => cache,
        shouldRetryOnError: false,
        dedupingInterval: 0,
      }}
    >
      <IntlProvider locale='en' timeZone='UTC' messages={en}>
        {children}
      </IntlProvider>
    </SWRConfig>
  )
}

type Route = Reply | ((call: Call) => Reply | Promise<Reply>)

/** A real API client answering each `METHOD /path` from `routes`, and the
 *  listing, session and palette reads from what the test set. */
export function hostApi({
  paged,
  ...options
}: {
  transcriptEndFirst?: boolean
  subagentEndFirst?: boolean
  paged?: PagedHistory
} = {}) {
  const state = {
    machine: machine(),
    /** Listed beside the session's machine. */
    others: [] as Machine[],
    sessions: [session()] as Session[],
    detail: detail(),
    subagent: subagentDetail(),
    routes: {} as Record<string, Route>,
  }
  const fake = fakeApi(call => {
    const route = state.routes[`${call.method} ${call.path}`]
    if (route) {
      return typeof route === 'function' ? route(call) : route
    }
    switch (`${call.method} ${call.path}`) {
      case 'GET /api/code/sessions':
        return {
          body: {
            machines: [state.machine, ...state.others],
            sessions: state.sessions,
          },
        }
      case 'GET /api/code/machines/m1/sessions/s1':
        return { body: state.detail }
      case 'GET /api/code/machines/m1/sessions/s1/subagents':
        return { body: { subagents: [] } }
      case 'GET /api/code/machines/m1/sessions/s1/subagents/task-1':
        return { body: state.subagent }
      case 'GET /api/code/machines/m1/sessions/s1/palette':
        return {
          body: {
            commands: [{ name: 'status' }, { name: 'clear' }],
            mcpPrompts: [],
            prompts: [],
          },
        }
      default:
        return { body: {} }
    }
  }, paged)
  const api = createPwCodeApi(fake.client, {
    openSocket: openFakeSocket,
    hidden: () => true,
    whenShown: show => {
      shown.add(show)
      return () => shown.delete(show)
    },
    ...options,
  })
  const posts = (path: string) =>
    fake.calls.filter(c => c.method === 'POST' && c.path === path)
  return { ...fake, api, state, posts }
}

/** A stand-in for an image a reader picked: the host's file is anything with a type and size. */
export interface TestImage extends PwCodeImageFile {
  name: string
}

export const png = (name = 'shot.png'): TestImage => ({
  name,
  type: 'image/png',
  size: 3,
})

type Api = ReturnType<typeof hostApi>['api']

function hostCallbacks() {
  return {
    notify: vi.fn<(text: string) => void>(),
    onCleared: vi.fn<(id: string) => void>(),
    onArchived: vi.fn<() => void>(),
    onMoved: vi.fn<(copy: Session) => void>(),
    onSent: vi.fn<() => void>(),
  }
}

const testEncode = async (file: TestImage, mime: PwCodeImageRef['mime']) => ({
  data: btoa(file.name),
  mime,
})
const testPreview = (file: TestImage) => `preview:${file.name}`

/** A session's view as a host lays it out: its reads, the conversation, the
 *  feed, the composer's images and the composer. */
function useHostSession(
  api: Api,
  callbacks: ReturnType<typeof hostCallbacks>,
  handleLocally: ((typed: string) => boolean) | undefined,
  numbering?: { current: number },
  replyApart?: boolean,
  onBranched?: OnBranched,
  showsUnsent?: boolean,
  startAgain?: PwCodeStartAgain
) {
  const { notify, onCleared, onArchived, onMoved } = callbacks
  const sessions = api.useSessions()
  const listed = sessions.data?.sessions?.find(s => isSession(s, 'm1', 's1'))
  const read = api.useSessionDetail('m1', 's1', listed)
  const { machine: machineInfo } = api.useMachine('m1')
  const conversation = usePwCodeConversation({
    api,
    machine: 'm1',
    sessionId: 's1',
    sessions,
    detail: read,
    describeError,
    notify,
    onCleared,
    onMoved,
    replyApart,
  })
  const feed = api.useSessionEvents(
    'm1',
    's1',
    read.fresh ? conversation.cursor : undefined,
    conversation.onEvent
  )
  const images = useComposerImages<TestImage>({
    api,
    machine: 'm1',
    sessionId: 's1',
    messages: conversation.transcript?.messages,
    after: conversation.imageSeq,
    numbering,
    onError: conversation.warn,
    describeError,
    encode: testEncode,
    preview: testPreview,
  })
  const composer = usePwCodeComposer({
    api,
    machine: 'm1',
    sessionId: 's1',
    conversation,
    machineInfo,
    feed,
    staleFor: '5m',
    images,
    handleLocally,
    notify,
    onCleared,
    onArchived,
    onBranched,
    showsUnsent,
    startAgain,
  })
  return { conversation, composer, images, feed }
}

export function openSession(
  host: ReturnType<typeof hostApi>,
  options: {
    handleLocally?: (typed: string) => boolean
    /** Handed the view on every render, for what must hold between two states. */
    onRender?: (view: ReturnType<typeof useHostSession>) => void
    replyApart?: boolean
    onBranched?: OnBranched
    showsUnsent?: boolean
    startAgain?: PwCodeStartAgain | undefined
  } = {}
) {
  FakeSocket.all = []
  const callbacks = hostCallbacks()
  let shown = true
  const Provided = intlWrapper()
  const hook = renderHook(
    () => {
      const view = useHostSession(
        host.api,
        callbacks,
        options.handleLocally,
        undefined,
        options.replyApart,
        options.onBranched,
        options.showsUnsent,
        options.startAgain
      )
      options.onRender?.(view)
      return view
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <Provided>{shown ? children : null}</Provided>
      ),
    }
  )
  /** Closes the session's screen as leaving it does, while the app around it, and its cache, stay. */
  const leave = () => {
    shown = false
    hook.rerender()
  }
  return { hook, leave, ...callbacks }
}

/** The session's view with subagent task-1's conversation shown in place of the main one. */
export function openSubagent(
  host: ReturnType<typeof hostApi>,
  listed?: PwCodeSwitcherAgent,
  options: {
    /** Counts each render of the session's view and the subagent's together. */
    onRender?: () => void
    /** Draws the reply apart in both conversations, as the session page does. */
    replyApart?: boolean
    showsUnsent?: boolean
  } = {}
) {
  FakeSocket.all = []
  let shown = true
  const Provided = intlWrapper()
  const callbacks = hostCallbacks()
  const { api } = host
  // One counter for both composers, as the session page shares it.
  const numbering = { current: 0 }
  const hook = renderHook(
    () => {
      options.onRender?.()
      const main = useHostSession(
        api,
        callbacks,
        undefined,
        numbering,
        options.replyApart
      )
      const read = api.useSubagentDetail('m1', 's1', 'task-1')
      const subagentImages = useComposerImages<TestImage>({
        api,
        machine: 'm1',
        sessionId: 's1',
        messages: read.data?.history?.map(item => ({ content: item.text })),
        numbering,
        onError: callbacks.notify,
        describeError,
        encode: testEncode,
        preview: testPreview,
      })
      const subagent = usePwCodeSubagent({
        api,
        machine: 'm1',
        sessionId: 's1',
        subId: 'task-1',
        subagent: read,
        listed,
        usage: main.conversation.liveState?.subagentUsage?.['task-1'],
        subscribe: main.conversation.subscribe,
        subagentCursor: main.conversation.subagentCursor,
        loadPalette: main.composer.loadPalette,
        describeError,
        sessionLock: main.composer.sessionLock,
        modelNames: main.conversation.liveState?.modelNames,
        images: subagentImages,
        onSent: callbacks.onSent,
        replyApart: options.replyApart,
        showsUnsent: options.showsUnsent,
      })
      return { ...main, subagent, subagentImages }
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <Provided>{shown ? children : null}</Provided>
      ),
    }
  )
  /** Closes the subagent's view, and the session's with it. */
  const leave = () => {
    shown = false
    hook.rerender()
  }
  return { hook, leave, wrapper: Provided, ...callbacks }
}

/** Waits for the session's transcript, then opens its feed. */
export async function opened<
  O extends Pick<ReturnType<typeof openSession>, 'hook'>,
>(open: O): Promise<O> {
  await waitFor(() =>
    expect(open.hook.result.current.conversation.transcript).not.toBeNull()
  )
  await waitFor(() => expect(feedSockets().length).toBeGreaterThan(0))
  act(() => lastSocket().open())
  return open
}

/** Hands frames to the session's feed, then brings the host into sight so a
 *  reply it streamed is drawn at once. */
export function frames(...events: Record<string, unknown>[]) {
  act(() => {
    for (const ev of events) {
      lastSocket().message(JSON.stringify(ev))
    }
    for (const show of shown) {
      show()
    }
  })
}
