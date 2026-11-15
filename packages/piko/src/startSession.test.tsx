// @vitest-environment jsdom
import type { PermissionMode } from '@parallelworks/ui/ai/headless'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import type { PwCodeTranslator } from './messages'
import {
  startControls,
  startingMode,
  startMachines,
  useStartLocation,
  useStartModel,
  useStartPermissionMode,
  useStartSession,
} from './startSession'
import type { PwCodeImageRef } from './types'
import { sessionLabel } from './wording'

type Machine = Schemas['AgentMachine']
type Session = Schemas['AgentSession']

const machine = (over: Partial<Machine> = {}): Machine => ({
  id: 'm1',
  name: 'mac-studio',
  kind: 'local',
  owner: 'carol',
  status: 'connected',
  remoteStart: true,
  remoteMaxPermissionMode: 'accept-edits',
  claudeCodeAllowed: false,
  ...over,
})

const session = (over: Partial<Session> = {}): Session => ({
  machineId: 'm1',
  id: 'a',
  name: '',
  preview: '',
  createdAt: '2026-11-12T10:00:00Z',
  updatedAt: '2026-11-12T10:05:00Z',
  workspace: '/home/carol/core',
  model: 'sonnet',
  status: 'idle',
  messages: 1,
  ...over,
})

const ids = (machines: { id: string }[]) => machines.map(m => m.id)

function wrapper({ children }: { children: ReactNode }) {
  return (
    <SWRConfig
      value={{
        provider: () => new Map(),
        shouldRetryOnError: false,
        dedupingInterval: 0,
      }}
    >
      {children}
    </SWRConfig>
  )
}

describe('startMachines', () => {
  it('offers the machines that let a session start, computers first', () => {
    const { startable } = startMachines([
      machine({ id: 'cluster', kind: 'cloud' }),
      machine({ id: 'laptop' }),
      machine({ id: 'closed', remoteStart: false }),
      machine({ id: 'away', status: 'unreachable' }),
    ])
    expect(ids(startable)).toEqual(['laptop', 'cluster'])
  })

  // A resource with no agent on it is one the reader has not touched.
  it('lists the machines not answering, but not one never set up', () => {
    const { down } = startMachines([
      machine({ id: 'cluster', kind: 'cloud', status: 'unreachable' }),
      machine({ id: 'laptop', status: 'no_daemon' }),
      machine({ id: 'untouched', kind: 'cloud', status: 'no_agent' }),
      machine({ id: 'up' }),
    ])
    expect(ids(down)).toEqual(['laptop', 'cluster'])
  })
})

describe('startingMode', () => {
  const every = [
    'read-only',
    'accept-edits',
    'auto',
    'bypass-permissions',
  ] satisfies Machine['permissionModes']

  it('keeps a mode the machine allows', () => {
    expect(startingMode('read-only', machine({ permissionModes: every }))).toBe(
      'read-only'
    )
  })

  it("stops at the machine's ceiling", () => {
    expect(
      startingMode('bypass-permissions', machine({ permissionModes: every }))
    ).toBe('accept-edits')
  })

  it('never widens to bypass on a machine too old for auto', () => {
    expect(
      startingMode(
        'auto',
        machine({ remoteMaxPermissionMode: 'bypass-permissions' })
      )
    ).toBe('accept-edits')
  })
})

describe('useStartLocation', () => {
  const sessions = [
    session({ id: 'a', workspace: '/home/carol/core' }),
    session({
      id: 'b',
      workspace: '/home/carol/docs',
      updatedAt: '2026-11-12T09:00:00Z',
    }),
    session({ id: 'c', machineId: 'm2', workspace: '/srv/app' }),
  ]
  const m1 = machine()
  const m2 = machine({ id: 'm2', name: 'dev-box', kind: 'cloud' })

  const renderLocation = (machines: Machine[]) =>
    renderHook(
      ({ machines }: { machines: Machine[] }) =>
        useStartLocation(machines, sessions),
      { initialProps: { machines } }
    )

  it('starts on the only machine that allows it, in its newest directory', () => {
    const { result } = renderLocation([m1])
    expect(result.current.machine).toBe(m1)
    expect(result.current.directories.map(d => d.path)).toEqual([
      '/home/carol/core',
      '/home/carol/docs',
    ])
    expect(result.current.directory).toBe('/home/carol/core')
  })

  it('needs a machine picked when several allow it', () => {
    const { result } = renderLocation([m1, m2])
    expect(result.current.machine).toBeUndefined()
    expect(result.current.directory).toBe('')
    act(() => result.current.pickMachine('m2'))
    expect(result.current.machine).toBe(m2)
    expect(result.current.directory).toBe('/srv/app')
  })

  it('starts on the machine picked last time, and remembers a new pick', () => {
    const remember = vi.fn()
    const { result } = renderHook(() =>
      useStartLocation([m1, m2], sessions, { saved: 'm2', remember })
    )
    expect(result.current.machine).toBe(m2)
    expect(result.current.directory).toBe('/srv/app')
    act(() => result.current.pickMachine('m1'))
    expect(result.current.machine).toBe(m1)
    expect(remember).toHaveBeenCalledWith('m1')
  })

  it('needs a pick when the machine picked last time cannot start one', () => {
    const { result } = renderHook(() =>
      useStartLocation(
        [m1, m2, machine({ id: 'm3', remoteStart: false })],
        sessions,
        { saved: 'm3', remember: () => {} }
      )
    )
    expect(result.current.machine).toBeUndefined()
  })

  it('takes a recent directory picked', () => {
    const { result } = renderLocation([m1])
    act(() => result.current.pickDirectory('/home/carol/docs'))
    expect(result.current.directory).toBe('/home/carol/docs')
    expect(result.current.typing).toBe(false)
  })

  // Falling back to a recent directory would refill the field as it empties.
  it('keeps a typed directory even once it is emptied', () => {
    const { result } = renderLocation([m1])
    act(() => result.current.typeDirectory('/x'))
    expect(result.current.directory).toBe('/x')
    expect(result.current.typing).toBe(true)
    act(() => result.current.typeDirectory(''))
    expect(result.current.directory).toBe('')
  })

  it('starts typing empty, and keeps what was typed when asked again', () => {
    const { result } = renderLocation([m1])
    act(() => result.current.typeOtherDirectory())
    expect(result.current.directory).toBe('')
    act(() => result.current.typeDirectory('/home/carol/new'))
    act(() => result.current.typeOtherDirectory())
    expect(result.current.directory).toBe('/home/carol/new')
  })

  it('drops the directory when the machine changes without a pick', () => {
    const { result, rerender } = renderLocation([m1, m2])
    act(() => result.current.pickMachine('m2'))
    act(() => result.current.typeDirectory('/srv/other'))
    rerender({ machines: [m1, { ...m2, status: 'unreachable' }] })
    expect(result.current.machine?.id).toBe('m1')
    expect(result.current.directory).toBe('/home/carol/core')
    expect(ids(result.current.down)).toEqual(['m2'])
  })
})

describe('useStartPermissionMode', () => {
  // As in pw code, the host keeps no bypass, so a later session never starts in it unasked.
  const preference = (saved: PermissionMode) => {
    const kept = { saved }
    return {
      kept,
      saved,
      remember: (mode: PermissionMode) => {
        if (mode !== 'bypass-permissions') {
          kept.saved = mode
        }
      },
    }
  }
  const open = machine({
    remoteMaxPermissionMode: 'bypass-permissions',
    permissionModes: [
      'read-only',
      'accept-edits',
      'auto',
      'bypass-permissions',
    ],
  })

  it('starts in the saved mode, within what the machine allows', () => {
    const { result, rerender } = renderHook(
      ({ on }: { on: Machine }) =>
        useStartPermissionMode(preference('auto'), on),
      { initialProps: { on: open } }
    )
    expect(result.current.mode).toBe('auto')
    rerender({ on: machine() })
    expect(result.current.mode).toBe('accept-edits')
  })

  it('holds a pick for this start even where the host does not save it', () => {
    const saved = preference('read-only')
    const { result } = renderHook(() => useStartPermissionMode(saved, open))
    act(() => result.current.pick('bypass-permissions'))
    expect(result.current.mode).toBe('bypass-permissions')
    expect(saved.kept.saved).toBe('read-only')
    act(() => result.current.pick('auto'))
    expect(saved.kept.saved).toBe('auto')
  })

  it("bounds the picker by the machine's ceiling and the modes its pw code takes", () => {
    const { result, rerender } = renderHook(
      ({ on }: { on: Machine | undefined }) =>
        useStartPermissionMode(preference('auto'), on),
      { initialProps: { on: open as Machine | undefined } }
    )
    expect(result.current).toMatchObject({
      ceiling: 'bypass-permissions',
      accepted: ['read-only', 'accept-edits', 'auto', 'bypass-permissions'],
    })
    rerender({ on: machine({ permissionModes: null }) })
    expect(result.current).toMatchObject({
      ceiling: 'accept-edits',
      accepted: undefined,
    })
    rerender({ on: undefined })
    expect(result.current).toMatchObject({
      ceiling: undefined,
      accepted: undefined,
    })
  })
})

describe('startControls', () => {
  it('locks the model, effort, allocation, account and images while the session starts', () => {
    expect(startControls(machine(), true)).toEqual({
      disabled: {
        model: true,
        effort: true,
        allocation: true,
        account: true,
        accountChip: false,
        images: true,
      },
      canStart: true,
    })
  })

  it('leaves them free once a machine is chosen', () => {
    expect(startControls(machine(), false)).toEqual({
      disabled: {
        model: false,
        effort: false,
        allocation: false,
        account: false,
        accountChip: false,
        images: false,
      },
      canStart: true,
    })
  })

  it('holds the model, effort and account chip until a machine is chosen', () => {
    expect(startControls(undefined, false)).toEqual({
      disabled: {
        model: true,
        effort: true,
        allocation: false,
        account: false,
        accountChip: true,
        images: false,
      },
      canStart: false,
    })
  })

  it('reads no Claude models ahead on a machine that cannot start one', () => {
    expect(startControls(machine({ remoteStart: false }), false).canStart).toBe(
      false
    )
    expect(
      startControls(machine({ status: 'unreachable' }), false).canStart
    ).toBe(false)
  })
})

const claude = machine({ claudeInstalled: true, claudeCodeAllowed: true })
const hostModels = '/api/code/machines/m1/claude-code/models'
const hostAccounts = '/api/code/machines/m1/claude-code/accounts'

describe('useStartModel', () => {
  const gpt = { id: 'org:openai/gpt-5', name: 'GPT 5' }
  const glm = { id: 'zai/glm-5', name: 'GLM 5' }

  function renderModel(
    props: Partial<Parameters<typeof useStartModel>[1]> & {
      claudeModels?: { id: string }[]
      accounts?: { name: string }[] | null
    } = {}
  ) {
    const { claudeModels, accounts, ...rest } = props
    const remember = vi.fn()
    const fake = fakeApi(call => {
      if (call.path === hostModels) {
        return claudeModels ? { body: claudeModels } : new Promise(() => {})
      }
      if (call.path === hostAccounts) {
        return accounts ? { body: accounts } : new Promise(() => {})
      }
      return { status: 404 }
    })
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(
      (over: Partial<Parameters<typeof useStartModel>[1]>) =>
        useStartModel(api, {
          machine: machine(),
          platform: { models: [gpt, glm], model: glm.id, allocation: null },
          last: {},
          account: { saved: undefined, remember },
          handedOff: false,
          ...rest,
          ...over,
        }),
      { wrapper, initialProps: {} }
    )
    return { ...fake, ...hook, remember }
  }

  it("starts on the host's selected model without a model picked before", () => {
    const { result } = renderModel({
      platform: { models: [gpt], model: gpt.id, allocation: 'research' },
    })
    expect(result.current.model).toBe(gpt.id)
    expect(result.current.allocation).toBe('research')
  })

  // An org model cannot start without the allocation that bills it.
  it('brings back the model last picked and the allocation it billed', () => {
    const { result } = renderModel({
      last: { model: gpt.id, allocation: 'research' },
    })
    expect(result.current.model).toBe(gpt.id)
    expect(result.current.allocation).toBe('research')
  })

  it('gives way when the platform no longer offers it', () => {
    const { result } = renderModel({
      last: { model: 'org:gone/model', allocation: 'research' },
    })
    expect(result.current.model).toBe(glm.id)
    expect(result.current.allocation).toBeNull()
  })

  it("keeps it while the platform's list loads", () => {
    const { result } = renderModel({
      last: { model: 'org:gone/model' },
      platform: { models: undefined, model: glm.id, allocation: null },
    })
    expect(result.current.model).toBe('org:gone/model')
  })

  it('leaves a chat handed off on the model it was talking to', () => {
    const { result } = renderModel({
      last: { model: gpt.id, allocation: 'research' },
      handedOff: true,
    })
    expect(result.current.model).toBe(glm.id)
  })

  describe('a Claude model', () => {
    const last = { model: 'claude-code/sonnet' }

    it('applies while the machine lists it, on the account saved there', async () => {
      const { result, calls } = renderModel({
        machine: claude,
        last,
        claudeModels: [{ id: 'claude-code/sonnet' }],
        accounts: [{ name: 'default' }, { name: 'work' }],
        account: { saved: 'work', remember: vi.fn() },
      })
      expect(result.current.model).toBe('claude-code/sonnet')
      await waitFor(() =>
        expect(calls.map(c => [c.path, c.query])).toEqual([
          [hostAccounts, { namesOnly: 'true' }],
          [hostModels, { account: 'work', refresh: 'false' }],
        ])
      )
      expect(result.current.model).toBe('claude-code/sonnet')
      expect(result.current.account).toBe('work')
    })

    it('gives way once the machine lists it no more', async () => {
      const { result } = renderModel({
        machine: claude,
        last,
        claudeModels: [{ id: 'claude-code/opus' }],
      })
      await waitFor(() => expect(result.current.model).toBe(glm.id))
    })

    it('gives way where Claude Code cannot run', () => {
      const { result, calls } = renderModel({ last })
      expect(result.current.model).toBe(glm.id)
      expect(calls).toEqual([])
    })
  })

  describe('the Claude Code account', () => {
    it('is the one saved for the machine while its list loads', () => {
      const { result } = renderModel({
        machine: claude,
        account: { saved: 'work', remember: vi.fn() },
      })
      expect(result.current.account).toBe('work')
    })

    // Starting on an account the machine no longer has would be refused.
    it('is dropped once the list lacks it, which is asked for again once', async () => {
      const { result, calls } = renderModel({
        machine: claude,
        accounts: [{ name: 'default' }],
        account: { saved: 'work', remember: vi.fn() },
      })
      await waitFor(() => expect(result.current.account).toBeUndefined())
      await waitFor(() => expect(calls).toHaveLength(2))
      expect(calls.every(c => c.path === hostAccounts)).toBe(true)
    })

    it('waits where Claude Code cannot run', () => {
      const { result, calls } = renderModel({
        account: { saved: 'work', remember: vi.fn() },
      })
      expect(result.current.account).toBeUndefined()
      expect(calls).toEqual([])
    })
  })

  it('holds picks for the machine they were made on', () => {
    const { result, rerender, remember } = renderModel({
      machine: claude,
      accounts: [{ name: 'default' }, { name: 'work' }],
    })
    act(() => result.current.pickModel(gpt.id))
    act(() => result.current.pickAllocation('research'))
    act(() => result.current.pickAccount('work'))
    expect(result.current).toMatchObject({
      model: gpt.id,
      allocation: 'research',
      account: 'work',
      pickedAccount: 'work',
    })
    expect(remember).toHaveBeenCalledWith('work')
    rerender({ machine: machine({ id: 'm2' }) })
    expect(result.current).toMatchObject({
      model: glm.id,
      allocation: null,
      account: undefined,
      pickedAccount: undefined,
    })
  })
})

describe('useStartSession', () => {
  const created = '/api/code/machines/m1/sessions'
  const messages = '/api/code/machines/m1/sessions/new-id/messages'
  const t = ((key: string) => key) as unknown as PwCodeTranslator<'agents'>

  function renderStart(
    props: Partial<Parameters<typeof useStartSession>[1]> = {},
    answer: (call: Call) => Reply = () => ({})
  ) {
    const onStarted = vi.fn()
    const fake = fakeApi(call => {
      if (call.method === 'GET' && call.path === '/api/code/sessions') {
        return { body: { machines: [], sessions: [] } }
      }
      const answered = answer(call)
      if (answered.status || answered.body) {
        return answered
      }
      if (call.path === created) {
        return { body: { id: 'new-id' } }
      }
      return { body: { queued: false, turnId: 't1' } }
    })
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(
      (over: Partial<Parameters<typeof useStartSession>[1]>) =>
        useStartSession(api, {
          machine: machine(),
          directory: '/home/carol/core',
          mode: 'accept-edits',
          model: undefined,
          effort: '',
          allocation: undefined,
          account: undefined,
          onStarted,
          ...props,
          ...over,
        }),
      { wrapper, initialProps: {} }
    )
    const posts = () => fake.calls.filter(c => c.method === 'POST')
    const listings = () =>
      fake.calls.filter(c => c.path === '/api/code/sessions').length
    return { ...fake, ...hook, onStarted, posts, listings }
  }

  it('creates the session with what was chosen and hands it to the host', async () => {
    const { result, posts, listings, onStarted } = renderStart({
      model: 'org:openai/gpt-5',
      effort: 'max',
      allocation: 'research',
      account: 'work',
    })
    await waitFor(() => expect(listings()).toBe(1))
    let started = false
    await act(async () => {
      started = await result.current.start('run the tests')
    })
    expect(started).toBe(true)
    expect(posts().map(c => [c.path, c.body])).toEqual([
      [
        created,
        {
          workspace: '/home/carol/core',
          model: 'org:openai/gpt-5',
          effort: 'max',
          allocation: 'research',
          permissionMode: 'accept-edits',
          prompt: 'run the tests',
        },
      ],
    ])
    expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    // The listing is read again so the new session shows at once.
    await waitFor(() => expect(listings()).toBe(2))
  })

  it('bills no allocation to a Claude model, and names the account only where Claude Code is allowed', async () => {
    const { result, posts } = renderStart({
      machine: claude,
      model: 'claude-code/sonnet',
      allocation: 'research',
      account: 'work',
    })
    await act(() => result.current.start(''))
    expect(posts()[0]?.body).toEqual({
      workspace: '/home/carol/core',
      model: 'claude-code/sonnet',
      claudeAccount: 'work',
      permissionMode: 'accept-edits',
    })
  })

  it('labels the new session with what was sent until its machine lists it', async () => {
    const { result } = renderStart()
    await act(() => result.current.start('Fix the\nflaky build'))
    expect(sessionLabel({ machineId: 'm1', id: 'new-id' }, t)).toBe(
      'Fix the flaky build'
    )
  })

  it('sends the first prompt the host makes of what was typed', async () => {
    const { result, posts } = renderStart({
      firstPrompt: typed => `${typed}\n\nthe chat so far`,
    })
    await act(() => result.current.start('apply it'))
    expect(posts()[0]?.body).toMatchObject({
      prompt: 'apply it\n\nthe chat so far',
    })
  })

  it.each([
    ['without a machine', { machine: undefined }],
    // A relative path would root the agent wherever the daemon was started.
    ['on a relative path', { directory: 'core' }],
    ['while the first prompt waits on something', { waiting: true }],
  ])('cannot start %s', async (_, over) => {
    const { result, posts } = renderStart(over)
    expect(result.current.ready).toBe(false)
    await act(async () => {
      expect(await result.current.start('go')).toBe(false)
    })
    expect(posts()).toEqual([])
  })

  it('hands the prompt back with the refusal', async () => {
    const { result, onStarted } = renderStart({}, call =>
      call.path === created
        ? {
            status: 403,
            body: { error: true, code: 'forbidden', message: 'no' },
          }
        : {}
    )
    await act(async () => {
      expect(await result.current.start('go')).toBe(false)
    })
    expect(result.current.error).toMatchObject({ code: 'forbidden' })
    expect(result.current.starting).toBe(false)
    expect(onStarted).not.toHaveBeenCalled()
  })

  describe('with images', () => {
    const ref = (n: number): PwCodeImageRef => ({
      placeholder: `[Image #${n}]`,
      path: `/cache/new-id/image-${n}.png`,
      mime: 'image/png',
    })

    it('creates the session, saves them with it, then sends the prompt naming them', async () => {
      const saveTo = vi.fn(async () => [ref(1), ref(2)])
      const { result, posts, onStarted } = renderStart({
        images: { count: 2, saveTo },
      })
      await act(() => result.current.start('Compare [Image #2] with this'))
      expect(saveTo).toHaveBeenCalledWith('m1', 'new-id')
      expect(posts().map(c => [c.path, c.body])).toEqual([
        [
          created,
          { workspace: '/home/carol/core', permissionMode: 'accept-edits' },
        ],
        [
          messages,
          {
            text: 'Compare [Image #2] with this [Image #1]',
            images: [ref(1), ref(2)],
          },
        ],
      ])
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    })

    it('retries in the session it created while nothing it starts with changed', async () => {
      const saveTo = vi
        .fn<() => Promise<PwCodeImageRef[] | null>>()
        .mockResolvedValueOnce(null)
        .mockResolvedValue([ref(1)])
      const { result, posts, onStarted } = renderStart({
        images: { count: 1, saveTo },
      })
      await act(async () => {
        expect(await result.current.start('look')).toBe(false)
      })
      expect(onStarted).not.toHaveBeenCalled()
      await act(async () => {
        expect(await result.current.start('look again')).toBe(true)
      })
      expect(posts().map(c => c.path)).toEqual([created, messages])
      expect(posts()[1]?.body).toMatchObject({ text: 'look again [Image #1]' })
    })

    it('sends the prompt alone in that session once the images are gone', async () => {
      const saveTo = vi.fn(async () => null)
      const { result, posts, rerender, onStarted } = renderStart({
        images: { count: 1, saveTo },
      })
      await act(() => result.current.start('look'))
      rerender({ images: undefined })
      await act(async () => {
        expect(await result.current.start('look again')).toBe(true)
      })
      expect(posts().map(c => [c.path, c.body])).toEqual([
        [
          created,
          { workspace: '/home/carol/core', permissionMode: 'accept-edits' },
        ],
        [messages, { text: 'look again', images: [] }],
      ])
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    })

    it('starts another session once what it starts with changed', async () => {
      const saveTo = vi
        .fn<() => Promise<PwCodeImageRef[] | null>>()
        .mockResolvedValueOnce(null)
        .mockResolvedValue([ref(1)])
      const { result, posts, rerender } = renderStart({
        images: { count: 1, saveTo },
      })
      await act(() => result.current.start('look'))
      rerender({ directory: '/home/carol/docs' })
      await act(() => result.current.start('look'))
      expect(posts().map(c => c.path)).toEqual([created, created, messages])
    })
  })
})
