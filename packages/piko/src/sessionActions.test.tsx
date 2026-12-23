// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { IntlProvider } from 'use-intl'
import agents from '../locales/en/agents.json'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import { machinesById, type PwCodeMachine } from './machine'
import {
  nameToSave,
  type OpenSessionRef,
  type SessionActionsOptions,
  type SessionConfirmation,
  type SessionMenuItem,
  useSessionActions,
} from './sessionActions'

type Session = Schemas['AgentSession']
type Shown = Pick<SessionActionsOptions<string>, 'open' | 'renamePanel'>

const session = (over: Partial<Session> = {}): Session => ({
  machineId: 'm1',
  id: 's1',
  name: 'Fix the cookie drop',
  preview: '',
  createdAt: '2026-11-12T10:00:00Z',
  updatedAt: '2026-11-12T10:05:00Z',
  workspace: '/home/carol/core',
  model: 'sonnet',
  status: 'idle',
  messages: 1,
  ...over,
})

const machine = (over: Partial<PwCodeMachine> = {}): PwCodeMachine => ({
  id: 'm1',
  name: 'mac-studio',
  kind: 'local',
  status: 'connected',
  sessionGroups: true,
  ...over,
})

function setup({
  machines = [machine()],
  open = {},
  reply = () => ({}),
}: {
  machines?: PwCodeMachine[]
  open?: OpenSessionRef
  reply?: (call: Call) => Reply | Promise<Reply>
} = {}) {
  const api = fakeApi(call =>
    call.method === 'GET' ? { body: { machines, sessions: [] } } : reply(call)
  )
  const asked: SessionConfirmation<string>[] = []
  const host = {
    confirm: vi.fn((request: SessionConfirmation<string>) => {
      asked.push(request)
    }),
    onRefusal: vi.fn(),
    onWarning: vi.fn(),
    showStart: vi.fn(),
    showSession: vi.fn(),
  }
  const cache = new Map()
  let shown = true
  const wrapper = ({ children }: { children: ReactNode }) => (
    <SWRConfig
      value={{
        provider: () => cache,
        shouldRetryOnError: false,
        dedupingInterval: 0,
      }}
    >
      <IntlProvider locale='en' messages={{ agents }} timeZone='UTC'>
        {shown ? children : null}
      </IntlProvider>
    </SWRConfig>
  )
  const initialProps: Shown = { open }
  const { result, rerender } = renderHook(
    (props: Shown) =>
      useSessionActions<string>({
        api: createPwCodeApi(api.client),
        machineById: machinesById(machines),
        open: props.open,
        renamePanel: props.renamePanel,
        ...host,
      }),
    { wrapper, initialProps }
  )
  const view = (next: OpenSessionRef) => rerender({ open: next })
  const showRenamePanel = (renamePanel?: Shown['renamePanel']) =>
    rerender({ open, renamePanel })
  /** Closes the screen that asked as leaving it does, while the app around it, and its cache, stay. */
  const leave = () => {
    shown = false
    rerender({ open })
  }
  const sent = (method: string) =>
    api.calls.filter(
      c => c.method === method && c.path !== '/api/code/sessions'
    )
  return {
    result,
    host,
    asked,
    calls: api.calls,
    sent,
    answer: api.answer,
    view,
    showRenamePanel,
    leave,
  }
}

const actionsOf = (items: SessionMenuItem[]) =>
  items.map(item => (item === 'divider' ? item : item.action))

const entry = (items: SessionMenuItem[], action: string) => {
  const found = items.find(item => item !== 'divider' && item.action === action)
  if (!found || found === 'divider' || 'items' in found) {
    throw new Error(`no ${action} entry`)
  }
  return found
}

describe('nameToSave', () => {
  it('drops the spaces around a name, and a name of nothing else', () => {
    expect(nameToSave('  Cookie fix  ')).toBe('Cookie fix')
    expect(nameToSave('Cookie fix')).toBe('Cookie fix')
    expect(nameToSave('   ')).toBeUndefined()
    expect(nameToSave('')).toBeUndefined()
  })
})

describe('useSessionActions menu', () => {
  it('offers what piko offers on a session at rest', () => {
    const { result } = setup()
    const items = result.current.menu(session())
    expect(actionsOf(items)).toEqual([
      'rename',
      'pin',
      'fork',
      'archive',
      'divider',
      'delete',
    ])
    for (const item of items) {
      if (item !== 'divider') {
        expect(item.disabledReason).toBeUndefined()
      }
    }
    expect(entry(items, 'pin').label).toBe('Pin')
    expect(entry(items, 'delete')).toMatchObject({
      label: 'Delete',
      destructive: true,
    })
  })

  it('offers stop and fork mid-turn, and says why leaving the worktree waits', () => {
    const { result } = setup({ machines: [machine({ forkMidTurn: true })] })
    const items = result.current.menu(
      session({ status: 'running' }),
      undefined,
      {
        root: '/wt',
        refresh: () => {},
      }
    )
    expect(actionsOf(items)).toContain('stop')
    expect(entry(items, 'fork').disabledReason).toBeUndefined()
    expect(entry(items, 'leaveWorktree').disabledReason).toBe(
      'Available once the turn ends'
    )
  })

  it('says why fork waits mid-turn on a machine whose pw refuses it', () => {
    const { result } = setup()
    const items = result.current.menu(session({ status: 'running' }))
    expect(entry(items, 'fork').disabledReason).toBe(
      'Available once the turn ends'
    )
  })

  it('offers restore in place of the live actions on an archived session', () => {
    const { result } = setup()
    const items = result.current.menu(
      session({ archivedAt: '2026-11-12T11:00:00Z', pinnedAt: 'x' })
    )
    expect(actionsOf(items)).toEqual(['restore', 'rename', 'divider', 'delete'])
  })

  it('names the keys a row takes only when given the row', () => {
    const { result } = setup()
    const onRow = result.current.menu(session(), 'row')
    expect(entry(onRow, 'delete').shortcut).toBe('Backspace')
    expect(entry(onRow, 'archive').shortcut).toBe('A')
    const inHeader = result.current.menu(session())
    expect(entry(inHeader, 'delete').shortcut).toBeUndefined()
    expect(entry(inHeader, 'archive').shortcut).toBeUndefined()
  })

  it('offers to leave the worktree it is given, after fork', () => {
    const { result } = setup()
    const items = result.current.menu(session(), undefined, {
      root: '/wt',
      refresh: () => {},
    })
    expect(actionsOf(items).slice(0, 4)).toEqual([
      'rename',
      'pin',
      'fork',
      'leaveWorktree',
    ])
  })

  it('blocks archive and fork but not pin for a session live elsewhere', () => {
    const { result } = setup()
    const items = result.current.menu(
      session({ status: 'live_elsewhere', liveHost: 'login1' })
    )
    expect(entry(items, 'archive').disabledReason).toBe('live on login1')
    expect(entry(items, 'fork').disabledReason).toBe('live on login1')
    expect(entry(items, 'pin').disabledReason).toBeUndefined()
  })

  it('blocks every action on a machine that cannot be reached', () => {
    const { result } = setup({
      machines: [machine({ status: 'unreachable' })],
    })
    const items = result.current.menu(session({ status: 'running' }))
    for (const action of [
      'rename',
      'pin',
      'fork',
      'stop',
      'archive',
      'delete',
    ]) {
      expect(entry(items, action).disabledReason).toBeTruthy()
    }
    expect(result.current.shortcuts(session())).toEqual([])
  })

  it('takes Backspace and Delete on a row, and A unless it is archived', () => {
    const { result } = setup()
    expect(result.current.shortcuts(session()).map(k => k.keys)).toEqual([
      ['Backspace', 'Delete'],
      'A',
    ])
    expect(
      result.current
        .shortcuts(session({ archivedAt: '2026-11-12T11:00:00Z' }))
        .map(k => k.keys)
    ).toEqual([['Backspace', 'Delete']])
  })

  it('says why a machine whose pw predates groups cannot keep one', () => {
    const { result } = setup({
      machines: [machine({ sessionGroups: false })],
    })
    expect(result.current.groupBlocked(session())).toBe(
      'Update pw on mac-studio to keep its sessions in groups'
    )
  })
})

describe('useSessionActions flows', () => {
  it('asks before deleting, then removes the worktree the reader chose and shows the start', async () => {
    const { result, asked, sent, host } = setup({
      open: { machine: 'm1', sessionId: 's1' },
    })
    result.current.shortcuts(session())[0]?.run('row')
    expect(asked[0]).toMatchObject({
      action: 'delete',
      title: 'Delete session',
      confirmLabel: 'Delete',
      destructive: true,
      offersWorktreeRemoval: true,
      removeWorktreeLabel: 'Delete and remove worktree',
      removes: 'row',
      fromKey: true,
    })
    await act(() => asked[0]?.onConfirm('/wt/fix'))
    expect(sent('DELETE')[0]).toMatchObject({
      path: '/api/code/machines/m1/sessions/s1',
      query: { worktree: 'remove', worktreeRoot: '/wt/fix' },
    })
    expect(host.showStart).toHaveBeenCalled()
  })

  it('keeps asking with the refusal when a delete is refused, and stays put', async () => {
    const { result, asked, host } = setup({
      open: { machine: 'm1', sessionId: 's1' },
      reply: () => ({
        status: 409,
        body: { code: 'agents_session_busy', message: 'busy' },
      }),
    })
    result.current.requestDelete(session())
    await expect(asked[0]?.onConfirm()).rejects.toMatchObject({
      code: 'agents_session_busy',
    })
    expect(host.showStart).not.toHaveBeenCalled()
  })

  it('archives once confirmed, leaving another session open where it is', async () => {
    const { result, asked, sent, host } = setup({
      open: { machine: 'm1', sessionId: 'other' },
    })
    act(() => entry(result.current.menu(session()), 'archive').run())
    expect(asked[0]).toMatchObject({
      action: 'archive',
      title: 'Archive “Fix the cookie drop”?',
      destructive: false,
    })
    await act(() => asked[0]?.onConfirm())
    expect(sent('POST')[0]?.path).toBe(
      '/api/code/machines/m1/sessions/s1/archive'
    )
    expect(host.showStart).not.toHaveBeenCalled()
  })

  const requests = ['requestDelete', 'requestArchive'] as const

  it.each(requests)(
    '%s leaves the reader on another session they opened before it was answered',
    async request => {
      const held = heldAnswers()
      const { result, asked, host, view } = setup({
        open: { machine: 'm1', sessionId: 's1' },
        reply: held.answer,
      })
      result.current[request](session())
      const confirmed = asked[0]?.onConfirm()
      await waitFor(() => expect(held.held).toHaveLength(1))
      view({ machine: 'm1', sessionId: 's2' })
      await act(async () => {
        held.release({})
        await confirmed
      })
      expect(host.showStart).not.toHaveBeenCalled()
    }
  )

  it.each(requests)(
    '%s still shows the start when the reader stays on the session until it is answered',
    async request => {
      const held = heldAnswers()
      const { result, asked, host, view } = setup({
        open: { machine: 'm1', sessionId: 's1' },
        reply: held.answer,
      })
      result.current[request](session())
      const confirmed = asked[0]?.onConfirm()
      await waitFor(() => expect(held.held).toHaveLength(1))
      view({ machine: 'm1', sessionId: 's1' })
      await act(async () => {
        held.release({})
        await confirmed
      })
      expect(host.showStart).toHaveBeenCalledTimes(1)
    }
  )

  it.each(requests)(
    '%s leaves the reader where they went once the screen that asked has closed',
    async request => {
      const held = heldAnswers()
      const { result, asked, host, leave } = setup({
        open: { machine: 'm1', sessionId: 's1' },
        reply: held.answer,
      })
      result.current[request](session())
      const confirmed = asked[0]?.onConfirm()
      await waitFor(() => expect(held.held).toHaveLength(1))
      leave()
      await act(async () => {
        held.release({})
        await confirmed
      })
      expect(host.showStart).not.toHaveBeenCalled()
    }
  )

  it('opens the copy once a session is forked', async () => {
    const { result, host } = setup({
      reply: () => ({ body: { machineId: 'm1', id: 's2' } }),
    })
    act(() => result.current.fork(session()))
    await waitFor(() =>
      expect(host.showSession).toHaveBeenCalledWith({
        machineId: 'm1',
        id: 's2',
      })
    )
    expect(host.onRefusal).not.toHaveBeenCalled()
  })

  const forkAnswered = () =>
    act(() => new Promise<void>(resolve => setTimeout(resolve)))
  const copy = { body: { machineId: 'm1', id: 's2' } }

  it.each([
    [
      'another session',
      { machine: 'm1', sessionId: 's1' },
      { machine: 'm1', sessionId: 's3' },
    ],
    ['the start', { machine: 'm1', sessionId: 's1' }, {}],
    ['a session, from the start', {}, { machine: 'm1', sessionId: 's3' }],
  ])(
    'leaves the reader where they went before a fork was answered: %s',
    async (_, from: OpenSessionRef, to: OpenSessionRef) => {
      const held = heldAnswers()
      const { result, host, view } = setup({ open: from, reply: held.answer })
      act(() => result.current.fork(session()))
      await waitFor(() => expect(held.held).toHaveLength(1))
      view(to)
      await act(async () => held.release(copy))
      await forkAnswered()
      expect(host.showSession).not.toHaveBeenCalled()
      expect(host.onRefusal).not.toHaveBeenCalled()
    }
  )

  it('opens the copy once when the reader stays where they forked another session', async () => {
    const held = heldAnswers()
    const { result, host, view } = setup({
      open: { machine: 'm1', sessionId: 's9' },
      reply: held.answer,
    })
    act(() => result.current.fork(session()))
    await waitFor(() => expect(held.held).toHaveLength(1))
    view({ machine: 'm1', sessionId: 's9' })
    await act(async () => held.release(copy))
    await waitFor(() =>
      expect(host.showSession).toHaveBeenCalledWith({
        machineId: 'm1',
        id: 's2',
      })
    )
    await forkAnswered()
    expect(host.showSession).toHaveBeenCalledTimes(1)
  })

  it('leaves the reader where they went once the screen that forked has closed', async () => {
    const held = heldAnswers()
    const { result, host, leave } = setup({ reply: held.answer })
    act(() => result.current.fork(session()))
    await waitFor(() => expect(held.held).toHaveLength(1))
    leave()
    await act(async () => held.release(copy))
    await forkAnswered()
    expect(host.showSession).not.toHaveBeenCalled()
  })

  it('reports a request that never reaches the server', async () => {
    const { result, host, answer } = setup()
    const offline = new TypeError('offline')
    answer(() => {
      throw offline
    })
    act(() => result.current.togglePin(session()))
    await waitFor(() => expect(host.onRefusal).toHaveBeenCalledWith(offline))
  })

  it('unpins a pinned session and takes one out of its group', async () => {
    const { result, sent } = setup()
    act(() => {
      result.current.togglePin(session({ pinnedAt: '2026-11-12T10:00:00Z' }))
      result.current.moveToGroup(session({ group: 'core' }), null)
    })
    await waitFor(() =>
      expect(sent('DELETE').map(c => c.path)).toEqual([
        '/api/code/machines/m1/sessions/s1/pin',
        '/api/code/machines/m1/sessions/s1/group',
      ])
    )
  })

  it('renames to the trimmed name and closes, or stays open on a refusal', async () => {
    const { result, sent, host, answer } = setup()
    act(() => result.current.requestRename(session({ name: '' })))
    expect(result.current.rename.session?.id).toBe('s1')
    expect(result.current.rename.name).toBe('')
    act(() => result.current.rename.setName('  Cookie fix  '))
    await act(() => result.current.rename.confirm())
    expect(sent('POST')[0]).toMatchObject({
      path: '/api/code/machines/m1/sessions/s1/rename',
      body: { name: 'Cookie fix' },
    })
    expect(result.current.rename.session).toBeNull()

    answer(call =>
      call.method === 'GET'
        ? { body: { machines: [], sessions: [] } }
        : { status: 409, body: { code: 'agents_live_elsewhere', message: 'x' } }
    )
    act(() => result.current.requestRename(session()))
    expect(result.current.rename.name).toBe('Fix the cookie drop')
    await act(() => result.current.rename.confirm())
    expect(host.onRefusal).toHaveBeenCalledWith(
      expect.objectContaining({ code: 'agents_live_elsewhere' })
    )
    expect(result.current.rename.session?.id).toBe('s1')
  })

  it('asks for the name of the session whose rename panel is open, and closes the panel once saved', async () => {
    const { result, sent, showRenamePanel } = setup()
    const close = vi.fn(() => showRenamePanel())
    expect(result.current.rename.session).toBeNull()
    showRenamePanel({
      session: session({ name: '', autoName: 'Cookies' }),
      close,
    })
    expect(result.current.rename.session?.id).toBe('s1')
    expect(result.current.rename.name).toBe('Cookies')
    act(() => result.current.rename.setName('Cookie fix'))
    await act(() => result.current.rename.confirm())
    expect(sent('POST')[0]).toMatchObject({
      path: '/api/code/machines/m1/sessions/s1/rename',
      body: { name: 'Cookie fix' },
    })
    expect(close).toHaveBeenCalledTimes(1)
    expect(result.current.rename.session).toBeNull()
  })

  it('forgets a name typed in the rename panel once it is dismissed', () => {
    const { result, sent, showRenamePanel } = setup()
    const panel = { session: session(), close: () => showRenamePanel() }
    showRenamePanel(panel)
    act(() => result.current.rename.setName('Half a na'))
    act(() => result.current.rename.close())
    expect(result.current.rename.session).toBeNull()
    showRenamePanel(panel)
    expect(result.current.rename.name).toBe('Fix the cookie drop')
    expect(sent('POST')).toEqual([])
  })

  it('keeps the rename panel open on a refusal', async () => {
    const { result, host, showRenamePanel } = setup({
      reply: () => ({
        status: 409,
        body: { code: 'agents_live_elsewhere', message: 'x' },
      }),
    })
    const close = vi.fn()
    showRenamePanel({ session: session(), close })
    await act(() => result.current.rename.confirm())
    expect(host.onRefusal).toHaveBeenCalledWith(
      expect.objectContaining({ code: 'agents_live_elsewhere' })
    )
    expect(close).not.toHaveBeenCalled()
    expect(result.current.rename.session?.id).toBe('s1')
  })

  it('words the prompt for a session’s name', () => {
    const { result } = setup()
    act(() => result.current.requestRename(session()))
    expect(result.current.rename).toMatchObject({
      title: 'Rename session',
      label: 'Session name',
      placeholder: 'Enter a new name',
      confirmLabel: 'Rename',
    })
  })

  it('saves nothing for a name of spaces, and stays open', async () => {
    const { result, sent } = setup()
    act(() => result.current.requestRename(session()))
    act(() => result.current.rename.setName('   '))
    await act(() => result.current.rename.confirm())
    expect(sent('POST')).toEqual([])
    expect(result.current.rename.session?.id).toBe('s1')
  })

  it('reports a rename that never reaches the server, and stays open', async () => {
    const { result, host, answer } = setup()
    act(() => result.current.requestRename(session()))
    const offline = new TypeError('offline')
    answer(() => {
      throw offline
    })
    await act(() => result.current.rename.confirm())
    expect(host.onRefusal).toHaveBeenCalledWith(offline)
    expect(result.current.rename.session?.id).toBe('s1')
  })

  it('reads the worktree again after leaving it, and warns when it stays', async () => {
    const { result, asked, host } = setup({
      reply: () => ({ body: { outcome: 'remove_failed' } }),
    })
    const refresh = vi.fn()
    act(() =>
      entry(
        result.current.menu(session(), undefined, { root: '/wt', refresh }),
        'leaveWorktree'
      ).run()
    )
    expect(asked[0]).toMatchObject({
      action: 'leaveWorktree',
      description:
        'The session goes back to working in /home/carol/core. Its conversation stays as it is.',
      offersWorktreeRemoval: true,
      removeWorktreeLabel: 'Leave and remove worktree',
    })
    await act(() => asked[0]?.onConfirm('/wt'))
    expect(refresh).toHaveBeenCalled()
    expect(host.onWarning).toHaveBeenCalledWith(
      agents.sidebar.leaveWorktreeKept
    )
  })
})
