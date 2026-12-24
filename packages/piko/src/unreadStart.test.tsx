// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import {
  detail,
  frames,
  hostApi,
  machine,
  openSession,
  opened,
  type Session,
  type SessionDetail,
  session,
} from '../test/sessionHost'
import type { PwCodeStartDraft } from './unreadStart'

const prompt = 'fix the tests'
const start: PwCodeStartDraft = {
  prompt,
  machine: 'm1',
  directory: '/home/carol/core',
  addDirs: ['/shared'],
  mode: 'bypass-permissions',
  group: 'g-1',
  images: [],
}
const stopPath = '/api/code/machines/m1/sessions/s1/stop'
const sessionPath = '/api/code/machines/m1/sessions/s1'

const stopped = {
  seq: 5,
  type: 'done',
  turnId: 't1',
  interrupted: true,
}

/** The session as a start opens it: its first turn running, the prompt not read yet. */
async function openStarted({
  listed = {},
  read = {},
  drafting = () => false,
  handled = true,
  left = {},
  fromChat = false,
  listsPending = true,
  typed = prompt,
  startDirs = [],
}: {
  listed?: Partial<Session>
  read?: Partial<SessionDetail>
  drafting?: () => boolean
  handled?: boolean
  fromChat?: boolean
  listsPending?: boolean
  /** What the start screen was given, where a command made the message of it. */
  typed?: string
  /** The folders open as the machine made the session. */
  startDirs?: string[]
  /** What the machine has in the session once its turn stopped, past what this window was told. */
  left?: Partial<SessionDetail>
} = {}) {
  const host = hostApi()
  const running = { name: '', status: 'running' as const, ...listed }
  host.state.machine = machine({ branchMessages: listsPending })
  host.state.sessions = [session(running)]
  host.state.detail = detail({
    ...running,
    turnId: 't1',
    lastSeq: 1,
    history: [{ kind: 'user', text: prompt, turnId: 't1' }],
    ...read,
  })
  host.api.seedSessionDetail('m1', 's1', host.state.detail, {
    turnId: 't1',
    text: prompt,
    start: fromChat ? undefined : { ...start, prompt: typed },
    addDirs: startDirs,
  })
  const show = vi.fn()
  const handedBack: number[] = []
  const open = await opened(
    openSession(host, {
      onRender: view => handedBack.push(view.composer.handedBack),
      startAgain: handled ? { show, drafting } : undefined,
    })
  )
  frames({ seq: 1, type: 'user_message', turnId: 't1', content: prompt })
  // The turn's end is out a moment before the machine lets go of the turn.
  host.state.detail = detail({ ...running, turnId: 't1', lastSeq: 5, ...left })
  const reads = () =>
    host.calls.filter(c => c.method === 'GET' && c.path === sessionPath).length
  const stop = () => act(() => open.hook.result.current.composer.turn.stop())
  const deleted = () =>
    host.calls.filter(c => c.method === 'DELETE').map(c => c.path)
  const heldStart = () =>
    renderHook(() => host.api.useStartDraft()).result.current
  const composer = () => open.hook.result.current.composer
  const conversationNotice = () =>
    open.hook.result.current.conversation.notice?.text
  return {
    ...open,
    host,
    composer,
    conversationNotice,
    stop,
    deleted,
    heldStart,
    show,
    reads,
    handedBack,
  }
}

describe('stopping a new session before the model reads its first message', () => {
  it('shows the start screen with what it was started with, and deletes the session', async () => {
    const view = await openStarted()
    await view.stop()
    expect(view.host.posts(stopPath)).toHaveLength(1)
    expect(view.show).not.toHaveBeenCalled()
    frames(stopped)
    expect(view.show).toHaveBeenCalledOnce()
    await waitFor(() => expect(view.deleted()).toEqual([sessionPath]))
    expect(new Set(view.handedBack)).toEqual(new Set([0]))
    expect(view.composer().recall.available).toBe(false)
    expect(view.heldStart()).toEqual(start)
    // Left empty-handed, so a view of the session closing keeps no second copy.
    expect(view.hook.result.current.conversation.handedBack).toBe(0)
  })

  const pending = { text: 'and the docs', noteId: 'n1' }
  it.each<[string, Partial<SessionDetail>]>([
    ['steered a message into the turn', { steered: [pending] }],
    ['queued a message', { queued: [{ text: 'next', turnId: 't2' }] }],
    ['started a turn', { turnId: 't2' }],
    ['had a message read', { history: [{ kind: 'user', text: 'next' }] }],
    ['named it', { name: 'Fix the tests' }],
  ])(
    'keeps the session where another window %s, unseen here',
    async (_case, left) => {
      const view = await openStarted({ left })
      await view.stop()
      const before = view.reads()
      frames(stopped)
      expect(view.show).toHaveBeenCalledOnce()
      expect(view.heldStart()).toEqual(start)
      await waitFor(() => expect(view.reads()).toBe(before + 1))
      await act(async () => {})
      expect(view.deleted()).toEqual([])
    }
  )

  it('keeps the session on a machine that does not list what waits in one', async () => {
    const view = await openStarted({ listsPending: false })
    await view.stop()
    frames(stopped)
    expect(view.show).toHaveBeenCalledOnce()
    expect(view.heldStart()).toEqual(start)
    await act(async () => {})
    expect(view.deleted()).toEqual([])
  })

  it('keeps the session when it cannot be read again', async () => {
    const view = await openStarted()
    await view.stop()
    const before = view.reads()
    view.host.state.routes[`GET ${sessionPath}`] = {
      status: 502,
      body: { code: 'agents_unreachable' },
    }
    frames(stopped)
    await waitFor(() => expect(view.reads()).toBe(before + 1))
    await act(async () => {})
    expect(view.show).toHaveBeenCalledOnce()
    expect(view.deleted()).toEqual([])
  })

  it('stays while a command typed meanwhile is still resolving', async () => {
    const view = await openStarted()
    let answer: () => void = () => {}
    view.host.state.routes['GET /api/code/machines/m1/sessions/s1/palette'] =
      () =>
        new Promise(resolve => {
          answer = () => resolve({ body: { commands: [], prompts: [] } })
        })
    act(() => {
      void view.composer().send('/deploy staging')
    })
    await view.stop()
    frames(stopped)
    await keeps(view, 1)
    await act(async () => answer())
  })

  it('does so when the turn ends before the machine answers the stop', async () => {
    const view = await openStarted()
    let answer: () => void = () => {}
    view.host.state.routes[`POST ${stopPath}`] = () =>
      new Promise(resolve => {
        answer = () => resolve({ body: {} })
      })
    act(() => {
      void view.composer().turn.stop()
    })
    await waitFor(() => expect(view.host.posts(stopPath)).toHaveLength(1))
    frames(stopped)
    expect(view.show).toHaveBeenCalledOnce()
    await act(async () => answer())
    expect(view.show).toHaveBeenCalledOnce()
    expect(view.conversationNotice()).toBeUndefined()
  })

  it('takes a line the session filed itself for no message', async () => {
    const view = await openStarted()
    frames({ seq: 2, type: 'notice', content: 'SessionStart hook ran' })
    await view.stop()
    frames(stopped)
    expect(view.show).toHaveBeenCalledOnce()
  })

  it('says nothing when the machine refuses to delete it', async () => {
    const view = await openStarted()
    view.host.state.routes[`DELETE ${sessionPath}`] = {
      status: 403,
      body: { code: 'forbidden' },
    }
    await view.stop()
    frames(stopped)
    await waitFor(() => expect(view.deleted()).toHaveLength(1))
    expect(view.show).toHaveBeenCalledOnce()
    expect(view.conversationNotice()).toBeUndefined()
  })

  async function keeps(
    view: Awaited<ReturnType<typeof openStarted>>,
    handedBack: number
  ) {
    await act(async () => {})
    expect(view.show).not.toHaveBeenCalled()
    expect(view.deleted()).toEqual([])
    expect(view.heldStart()).toBeUndefined()
    expect(view.composer().handedBack).toBe(handedBack)
  }

  it('stays once the model read it', async () => {
    const view = await openStarted()
    frames({ seq: 2, type: 'prompt_read', turnId: 't1' })
    await view.stop()
    frames(stopped)
    await keeps(view, 0)
  })

  it('stays when the turn failed, which leaves the message where it was sent', async () => {
    const view = await openStarted()
    await view.stop()
    frames({ seq: 5, type: 'error', turnId: 't1', content: 'no such model' })
    await keeps(view, 1)
  })

  it('gives the message to the composer when someone else stopped it', async () => {
    const view = await openStarted()
    frames(stopped)
    await keeps(view, 1)
  })

  it('gives the message to the composer when the stop was refused', async () => {
    const view = await openStarted()
    view.host.state.routes[`POST ${stopPath}`] = {
      status: 403,
      body: { code: 'forbidden' },
    }
    await view.stop()
    frames(stopped)
    await keeps(view, 1)
  })

  it('gives the message to a composer that holds something', async () => {
    const view = await openStarted({ drafting: () => true })
    await view.stop()
    frames(stopped)
    await keeps(view, 1)
  })

  it('gives the message to the composer of a host with no start screen to show', async () => {
    const view = await openStarted({ handled: false })
    await view.stop()
    frames(stopped)
    await keeps(view, 1)
  })

  it.each<[string, Parameters<typeof openStarted>[0]]>([
    ['was named', { listed: { name: 'Fix the tests' } }],
    ['was pinned', { listed: { pinnedAt: '2026-11-12T10:05:00Z' } }],
    ['works in a worktree', { listed: { worktree: '/w/fix' } }],
    [
      'has a goal',
      {
        read: {
          goal: { condition: 'the tests pass', active: true },
        } as Partial<SessionDetail>,
      },
    ],
  ])('stays in a session that %s', async (_case, options) => {
    const view = await openStarted(options)
    await view.stop()
    frames(stopped)
    await keeps(view, 1)
  })

  const folder = (path: string, ...scopes: string[]) => ({ path, scopes })
  const startDirs = ['/shared', '/docs']
  const same = [folder('/shared'), folder('/docs')]
  const state = (over: Record<string, unknown>) => ({
    seq: 2,
    type: 'state',
    state: { model: 'sonnet', permissionMode: 'bypass-permissions', ...over },
  })

  it.each([
    ['as they were', same],
    ['with one from a settings file', [...same, folder('/data', 'user')]],
    ['one of them in a settings file', [folder('/shared', 'user'), same[1]]],
  ])(
    'goes back while its mode is the same and its folders are %s',
    async (_case, addDirs) => {
      const view = await openStarted({ startDirs })
      frames(state({ addDirs }))
      await view.stop()
      frames(stopped)
      expect(view.show).toHaveBeenCalledOnce()
    }
  )

  it('goes back from a session that a typed /plan put in plan mode', async () => {
    const view = await openStarted({
      read: { permissionMode: 'plan' },
      typed: '/plan fix the tests',
    })
    await view.stop()
    frames(stopped)
    expect(view.show).toHaveBeenCalledOnce()
  })

  it.each<[string, Record<string, unknown>]>([
    ['its mode was lowered', { permissionMode: 'read-only', addDirs: same }],
    ['its mode was changed to plan', { permissionMode: 'plan', addDirs: same }],
    ['a folder was added', { addDirs: [...same, folder('/data')] }],
    ['a folder was removed', { addDirs: [folder('/shared')] }],
    ['every folder was removed', {}],
    [
      'a folder was swapped for another',
      { addDirs: [folder('/shared'), folder('/data')] },
    ],
  ])('stays once %s, which going back would undo', async (_case, change) => {
    const view = await openStarted({ startDirs })
    frames(state(change))
    await view.stop()
    frames(stopped)
    await keeps(view, 1)
  })

  it('stays while a folder is still being added', async () => {
    const view = await openStarted()
    let answer: () => void = () => {}
    const commands = '/api/code/machines/m1/sessions/s1/commands'
    view.host.state.routes[`POST ${commands}`] = () =>
      new Promise(resolve => {
        answer = () => resolve({ body: {} })
      })
    act(() => {
      void view.composer().runAddDir('/data')
    })
    await waitFor(() => expect(view.host.posts(commands)).toHaveLength(1))
    await view.stop()
    frames(stopped)
    await keeps(view, 1)
    await act(async () => answer())
  })

  it('stays when another window sent a message that shows here', async () => {
    const view = await openStarted()
    await view.stop()
    frames(stopped, {
      seq: 6,
      type: 'user_message',
      turnId: 't2',
      content: 'run them again',
    })
    await keeps(view, 1)
  })

  it('stays in a session started from a chat, which the start screen would lose', async () => {
    const view = await openStarted({ fromChat: true })
    await view.stop()
    frames(stopped)
    await keeps(view, 1)
  })
})
