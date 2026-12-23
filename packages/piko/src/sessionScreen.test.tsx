// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { createTranslator } from 'use-intl'
import messages from '../locales/en'
import type { Reply } from '../test/fakeApi'
import { FakeSocket, feedSockets, lastSocket } from '../test/fakeSocket'
import {
  describeError,
  detail,
  frames,
  hostApi,
  intlWrapper,
  type Machine,
  machine,
  session as sessionRow,
} from '../test/sessionHost'
import { type PwCodePanel, usePanelHost } from './panels'
import { isSession } from './session'
import {
  claudeAccountChip,
  claudeOnMachine,
  goalLabel,
  newSessionDraftKey,
  sessionActivity,
  sessionBanner,
  sessionDraftKey,
  sessionModel,
  sessionSettingsOptions,
  usePwCodeSessionScreen,
  useStaleFor,
} from './sessionScreen'
import { initialTranscript } from './transcript'
import { usePwCodeComposer } from './useComposer'
import { usePwCodeConversation } from './useConversation'

const t = createTranslator({ locale: 'en', messages, namespace: 'agents' })
const tTranscript = createTranslator({
  locale: 'en',
  messages,
  namespace: 'agentTranscript',
})
const en = messages.agents

describe('sessionBanner', () => {
  const stands = {
    unreachable: false,
    liveElsewhere: false,
    machineName: 'Workstation',
    staleFor: '5m',
    liveHost: 'login-2',
  }

  it('says nothing while the session can be reached here', () => {
    expect(sessionBanner(stands, t)).toBeNull()
  })

  it('says for how long the machine has not answered, as a fault, and offers to check again', () => {
    expect(sessionBanner({ ...stands, unreachable: true }, t)).toEqual({
      kind: 'unreachable',
      tone: 'danger',
      title: 'No response from Workstation for 5m',
      body: en.detail.unreachableBody,
      action: en.detail.checkAgain,
    })
  })

  it('says where the session runs in piko, as news, and offers to read it again', () => {
    expect(sessionBanner({ ...stands, liveElsewhere: true }, t)).toEqual({
      kind: 'liveElsewhere',
      tone: 'info',
      title: 'Live on login-2',
      body: en.detail.liveElsewhereBody.replace('{host}', 'login-2'),
      action: en.detail.refresh,
    })
  })

  it('puts a machine that does not answer before a session live elsewhere', () => {
    expect(
      sessionBanner({ ...stands, unreachable: true, liveElsewhere: true }, t)
    ).toMatchObject({ kind: 'unreachable', tone: 'danger' })
  })
})

describe('goalLabel', () => {
  it.each([undefined, null, {}, { active: false, paused: false }])(
    'shows nothing for %j',
    goal => {
      expect(goalLabel(goal, t)).toBeNull()
    }
  )

  it('tells an active goal from a paused one, and pulses while it is checked', () => {
    expect(goalLabel({ active: true }, t)).toEqual({
      active: true,
      text: en.detail.goalActive,
      tone: 'info',
      off: false,
      pulse: false,
    })
    expect(goalLabel({ paused: true }, t)).toEqual({
      active: false,
      text: en.detail.goalPaused,
      tone: 'info',
      off: true,
      pulse: false,
    })
    expect(goalLabel({ active: true, checking: true }, t)).toMatchObject({
      off: false,
      pulse: true,
    })
  })
})

describe('claudeAccountChip', () => {
  it('names the account a Claude model runs as', () => {
    expect(claudeAccountChip('claude-code/sonnet', 'work@pw', t)).toEqual({
      account: 'work@pw',
      label: 'Claude Code · work@pw',
    })
  })

  it.each([undefined, null, ''])(
    'reads %j as piko’s default account',
    account => {
      expect(claudeAccountChip('claude-code/sonnet', account, t)).toEqual({
        account: 'default',
        label: 'Claude Code · default',
      })
    }
  )

  it.each([undefined, 'admin:openai/gpt-5'])(
    'shows no account for %j',
    model => {
      expect(claudeAccountChip(model, 'work@pw', t)).toBeNull()
    }
  )
})

it('keeps the draft with the session wherever its machine moves it', () => {
  expect(sessionDraftKey('s1', undefined)).toBe('agents:s1')
  expect(sessionDraftKey('s1', { id: 's1-copy' })).toBe('agents:s1-copy')
})

it("keeps a new session's draft per reader", () => {
  expect(newSessionDraftKey('carol')).toBe('agents:new:carol')
  expect(newSessionDraftKey('ana')).toBe('agents:new:ana')
})

it('runs the model a live session reports, else the one read of it', () => {
  const read = { model: 'admin:openai/gpt-5' }
  expect(sessionModel({ model: 'claude-code/sonnet' }, read)).toBe(
    'claude-code/sonnet'
  )
  expect(sessionModel(null, read)).toBe('admin:openai/gpt-5')
  expect(sessionModel({}, read)).toBe('admin:openai/gpt-5')
  expect(sessionModel(null, undefined)).toBeUndefined()
})

describe('sessionSettingsOptions', () => {
  const live = {
    model: 'claude-code/sonnet',
    allocation: 'alloc-live',
    claudeAccount: 'work',
    permissionMode: 'auto',
  }
  const read = detail({
    model: 'admin:openai/gpt-5',
    effort: 'high',
    allocation: 'alloc-1',
    claudeAccount: 'default',
  })
  const composer = {
    unreachable: false,
    archived: false,
    status: 'idle' as const,
  }

  it('starts from the fetch until a state frame says otherwise', () => {
    expect(
      sessionSettingsOptions('m1', { liveState: null, detail: read }, composer)
    ).toEqual({
      machine: 'm1',
      sessionId: 's1',
      model: 'admin:openai/gpt-5',
      effort: 'high',
      allocation: 'alloc-1',
      claudeAccount: 'default',
      locked: false,
      live: true,
    })
  })

  it('takes a state frame’s, whose missing effort is the machine’s own', () => {
    expect(
      sessionSettingsOptions('m1', { liveState: live, detail: read }, composer)
    ).toMatchObject({
      model: 'claude-code/sonnet',
      effort: undefined,
      allocation: 'alloc-live',
      claudeAccount: 'work',
    })
  })

  it.each([
    [{ unreachable: true }, { locked: true, live: true }],
    [{ archived: true }, { locked: true, live: true }],
    [{ status: 'live_elsewhere' as const }, { locked: false, live: false }],
  ])('with %j is %j', (over, expected) => {
    expect(
      sessionSettingsOptions(
        'm1',
        { liveState: null, detail: read },
        { ...composer, ...over }
      )
    ).toMatchObject(expected)
  })

  it('cannot change before the session is read', () => {
    expect(
      sessionSettingsOptions(
        'm1',
        { liveState: null, detail: undefined },
        composer
      )
    ).toMatchObject({ sessionId: '', live: false })
  })
})

describe('sessionActivity', () => {
  const running = initialTranscript({
    status: 'running',
    history: [],
    turnId: 't0',
    turnStartedAt: '2026-11-13T12:00:00Z',
    lastSeq: 1,
  })
  const waiting = { ...running, waitingForUsageLimit: true }
  const state = { model: 'm', inputTokens: 1200, outputTokens: 300 }
  const busy = { reconnecting: false, working: true, checkingGoal: false }
  const activity = (
    composer: Partial<Parameters<typeof sessionActivity>[0]['composer']>,
    transcript = running,
    claudeModel = false
  ) =>
    sessionActivity(
      {
        composer: { ...busy, ...composer },
        transcript,
        liveState: state,
        claudeModel,
      },
      t,
      tTranscript
    )

  it('shows nothing between turns', () => {
    expect(activity({ working: false })).toBeNull()
  })

  it('says the feed is reconnecting before anything about the turn', () => {
    expect(activity({ reconnecting: true }, waiting)).toEqual({
      kind: 'reconnecting',
      text: en.detail.reconnecting,
    })
  })

  it('shows the turn at work, and its tokens', () => {
    expect(activity({})).toEqual({
      kind: 'working',
      startedAt: '2026-11-13T12:00:00Z',
      inputTokens: 1200,
      outputTokens: 300,
      word: undefined,
    })
  })

  it('says when the goal is being checked', () => {
    expect(activity({ checkingGoal: true })).toMatchObject({
      word: en.detail.checkingGoal,
    })
  })

  it('names the oldest command running between turns, timed from its start', () => {
    const compacting = {
      word: en.detail.compacting,
      startedAt: '2026-11-13T12:05:00Z',
    }
    const runningCommands = [
      compacting,
      { ...compacting, startedAt: '2026-11-13T12:06:00Z' },
    ]
    expect(activity({ working: false, runningCommands })).toEqual({
      kind: 'working',
      startedAt: '2026-11-13T12:05:00Z',
      inputTokens: undefined,
      outputTokens: undefined,
      word: en.detail.compacting,
    })
    expect(
      activity({ reconnecting: true, working: false, runningCommands })
    ).toMatchObject({ kind: 'reconnecting' })
  })

  it('says the turn waits for a usage limit and whether it can switch accounts', () => {
    expect(activity({}, waiting)).toEqual({
      kind: 'usageLimit',
      resumeAt: null,
      offersAccounts: false,
    })
    expect(activity({}, waiting, true)).toMatchObject({ offersAccounts: true })
  })
})

describe('claudeOnMachine', () => {
  it('runs Claude Code only where it is installed and allowed', () => {
    expect(
      claudeOnMachine(
        machine({ claudeInstalled: true, claudeCodeAllowed: false })
      )
    ).toMatchObject({ available: false, installed: true, allowed: false })
    expect(
      claudeOnMachine(
        machine({ claudeInstalled: true, claudeCodeAllowed: true })
      )
    ).toMatchObject({ available: true })
    expect(claudeOnMachine(undefined)).toEqual({
      available: false,
      installed: false,
      allowed: false,
      login: false,
      accountRemove: false,
      accountRename: false,
    })
  })

  it('removes accounts only on a machine that starts sessions from here', () => {
    expect(
      claudeOnMachine(machine({ claudeAccountRemove: true })).accountRemove
    ).toBe(false)
    expect(
      claudeOnMachine(machine({ claudeAccountRemove: true, remoteStart: true }))
        .accountRemove
    ).toBe(true)
  })

  it('renames accounts only when advertised by a remote-start machine', () => {
    expect(claudeOnMachine(machine({ remoteStart: true })).accountRename).toBe(
      false
    )
    expect(
      claudeOnMachine(machine({ claudeAccountRename: true })).accountRename
    ).toBe(false)
    expect(
      claudeOnMachine(machine({ claudeAccountRename: true, remoteStart: true }))
        .accountRename
    ).toBe(true)
  })
})

const sessionPanels: readonly PwCodePanel[] = ['models', 'claude', 'changes']

/** An open session's screen as a host lays it out, over a real API client. */
function openScreen(
  host: ReturnType<typeof hostApi>,
  model?: string,
  resume?: () => Promise<unknown>,
  hasAiConnections?: boolean,
  renamePrompt?: boolean
) {
  FakeSocket.all = []
  const { api } = host
  return renderHook(
    () => {
      const sessions = api.useSessions()
      const listed = sessions.data?.sessions?.find(s =>
        isSession(s, 'm1', 's1')
      )
      const read = api.useSessionDetail('m1', 's1', listed)
      const machineRead = api.useMachine('m1')
      const conversation = usePwCodeConversation({
        api,
        machine: 'm1',
        sessionId: 's1',
        sessions,
        detail: read,
        describeError,
        notify: () => {},
        onCleared: () => {},
        onMoved: () => {},
      })
      const feed = api.useSessionEvents(
        'm1',
        's1',
        read.fresh ? conversation.cursor : undefined,
        conversation.onEvent
      )
      const staleFor = useStaleFor(read.data, feed.connected)
      const panels = usePanelHost(sessionPanels)
      const composer = usePwCodeComposer({
        api,
        machine: 'm1',
        sessionId: 's1',
        conversation,
        machineInfo: machineRead.machine,
        feed,
        staleFor,
        handleLocally: panels.handleLocally,
        notify: () => {},
        onCleared: () => {},
        onArchived: () => {},
      })
      const settings = api.useSessionSettings({
        ...sessionSettingsOptions('m1', conversation, composer),
        onPatched: () => {},
        onError: () => {},
      })
      const screen = usePwCodeSessionScreen({
        conversation,
        composer,
        read,
        machine: { ...machineRead, resume },
        staleFor,
        settings: model
          ? { ...settings, model: { ...settings.model, value: model } }
          : settings,
        images: [],
        describeError,
        hasAiConnections,
        ...(renamePrompt === undefined ? {} : { renamePrompt }),
      })
      return {
        ...screen,
        panel: panels.current,
        openPalette: composer.openPalette,
        notice: conversation.notice,
        detail: conversation.detail,
        // As the listing's poll or socket reads the machines again.
        relist: machineRead.recheck,
      }
    },
    { wrapper: intlWrapper() }
  ).result
}

const reads = (host: ReturnType<typeof hostApi>, path: string) =>
  host.calls.filter(c => c.method === 'GET' && c.path === path).length

describe('usePwCodeSessionScreen', () => {
  const listing = '/api/code/sessions'
  const session = '/api/code/machines/m1/sessions/s1'

  it('shows a session that can be reached as it stands', async () => {
    const host = hostApi()
    host.state.detail = detail({
      goal: { active: true },
      permissionMode: 'accept-edits',
      workspaceUntrusted: true,
    })
    host.state.machine = machine({
      remoteMaxPermissionMode: 'auto',
      permissionModes: ['read-only', 'plan', 'accept-edits', 'auto'],
      remoteStart: true,
    })
    const screen = openScreen(host)
    await waitFor(() => expect(screen.current.canStart).toBe(true))
    expect(screen.current).toMatchObject({
      statusText: en.status.idle,
      banner: null,
      loading: false,
      failed: null,
      untrusted: t('detail.untrusted', {
        workspace: '/home/carol/core',
        machine: 'Workstation',
      }),
      activity: null,
      goal: { active: true, text: en.detail.goalActive },
      showAuthor: false,
      allowEmpty: false,
      permission: {
        loading: false,
        mode: 'accept-edits',
        ceiling: 'auto',
        ceilingKnown: true,
        accepted: ['read-only', 'accept-edits', 'auto'],
        disabled: false,
      },
    })
  })

  it('names no permission mode until the session is read, and takes the listed one before its own read answers', async () => {
    const host = hostApi()
    const listed = Promise.withResolvers<Reply>()
    const read = Promise.withResolvers<Reply>()
    host.state.routes[`GET ${listing}`] = () => listed.promise
    host.state.routes[`GET ${session}`] = () => read.promise
    const screen = openScreen(host)
    expect(screen.current.permission).toMatchObject({
      loading: true,
      mode: undefined,
    })

    listed.resolve({
      body: {
        machines: [machine()],
        sessions: [sessionRow({ permissionMode: 'auto' })],
      },
    })
    await waitFor(() =>
      expect(screen.current.permission).toMatchObject({
        loading: false,
        mode: 'auto',
      })
    )

    read.resolve({ body: detail({ permissionMode: 'read-only' }) })
    await waitFor(() =>
      expect(screen.current.permission.mode).toBe('read-only')
    )
  })

  it('takes the mode from the end of a transcript while the rest of it arrives', async () => {
    const host = hostApi({ transcriptEndFirst: true })
    const listed = Promise.withResolvers<Reply>()
    const rest = Promise.withResolvers<void>()
    host.state.routes[`GET ${listing}`] = () => listed.promise
    host.state.detail = detail({
      permissionMode: 'read-only',
      history: Array.from({ length: 204 }, (_, i) => ({
        kind: 'user' as const,
        text: `ask ${i}`,
      })),
    })
    host.state.routes[`GET ${session}`] = () => ({
      body: host.state.detail,
      rest: rest.promise,
    })
    const screen = openScreen(host)
    await waitFor(() =>
      expect(screen.current.permission).toMatchObject({
        loading: false,
        mode: 'read-only',
      })
    )
    rest.resolve()
    listed.resolve({ body: { machines: [machine()], sessions: [] } })
  })

  it('offers AI accounts before archive and opens them locally even without Claude Code', async () => {
    const host = hostApi()
    const screen = openScreen(host)
    await waitFor(() => expect(screen.current.statusText).not.toBe(''))
    expect(screen.current.claude.available).toBe(false)
    expect(screen.current.commands[0]).toEqual({
      name: 'accounts',
      description: en.aiAccounts.command,
    })
    act(() => screen.current.openPalette())
    await waitFor(() =>
      expect(screen.current.commands.map(c => c.name)).toEqual([
        'accounts',
        'archive',
        'status',
        'clear',
      ])
    )
    await act(async () => {
      await screen.current.send('/accounts')
    })
    expect(screen.current.panel).toBe('claude')
  })

  it.each([
    [undefined, 'Rename it; with no name, one is generated'],
    [true, en.sidebar.renameTitle],
  ])(
    'says what a bare /rename does where renamePrompt is %s',
    async (renamePrompt, description) => {
      const host = hostApi()
      host.state.routes[`GET ${session}/palette`] = () => ({
        body: {
          commands: [
            {
              name: 'rename',
              usage: '/rename [name]',
              description: 'Rename it; with no name, one is generated',
            },
          ],
        },
      })
      const screen = openScreen(
        host,
        undefined,
        undefined,
        undefined,
        renamePrompt
      )
      await waitFor(() => expect(screen.current.statusText).not.toBe(''))
      act(() => screen.current.openPalette())
      await waitFor(() =>
        expect(screen.current.commands).toContainEqual({
          name: 'rename',
          usage: '/rename [name]',
          argumentHint: '[name]',
          description,
        })
      )
    }
  )

  // Both would attach the session, which restores an archived one before anything is sent.
  it('keeps the permission mode and the session’s commands while it is archived', async () => {
    const host = hostApi()
    host.state.sessions = [sessionRow({ archivedAt: '2026-11-12T11:00:00Z' })]
    const screen = openScreen(host)
    await waitFor(() => expect(screen.current.statusText).not.toBe(''))
    await waitFor(() => expect(screen.current.permission.disabled).toBe(true))
    await act(async () => screen.current.openPalette())
    expect(reads(host, '/api/code/machines/m1/sessions/s1/palette')).toBe(0)
    expect(screen.current.commands.map(c => c.name)).toEqual([
      'accounts',
      'archive',
    ])
  })

  it('checks for a machine that does not answer, and reads the session again', async () => {
    const host = hostApi()
    host.state.machine = machine({ status: 'unreachable' })
    const screen = openScreen(host)
    await waitFor(() =>
      expect(screen.current.banner).toMatchObject({
        kind: 'unreachable',
        title: 'No response from Workstation for now',
      })
    )
    const [listed, read] = [reads(host, listing), reads(host, session)]
    act(() => screen.current.banner?.act())
    await waitFor(() => expect(reads(host, listing)).toBe(listed + 1))
    await waitFor(() => expect(reads(host, session)).toBe(read + 1))
  })

  it('reads the session again as soon as the listing finds its machine back, unasked', async () => {
    const host = hostApi()
    host.state.machine = machine({ status: 'unreachable' })
    host.state.routes[`GET ${session}`] = {
      status: 502,
      body: { status: 502, code: 'agents_unreachable', message: '' },
    }
    const screen = openScreen(host)
    await waitFor(() => expect(screen.current.banner?.kind).toBe('unreachable'))
    await waitFor(() => expect(screen.current.failed).not.toBeNull())

    host.state.machine = machine()
    delete host.state.routes[`GET ${session}`]
    const read = reads(host, session)
    act(() => screen.current.relist())
    await waitFor(() => expect(screen.current.banner).toBeNull())
    await waitFor(() => expect(reads(host, session)).toBe(read + 1))
    await waitFor(() => expect(screen.current.detail?.id).toBe('s1'))
    expect(screen.current.failed).toBeNull()
  })

  it('reads the session again once a computer reconnecting is back', async () => {
    const host = hostApi()
    host.state.machine = machine({ status: 'reconnecting' })
    host.state.routes[`GET ${session}`] = {
      status: 502,
      body: { status: 502, code: 'agents_unreachable', message: '' },
    }
    const screen = openScreen(host)
    await waitFor(() => expect(screen.current.failed).not.toBeNull())
    expect(screen.current.banner).toBeNull()

    host.state.machine = machine()
    delete host.state.routes[`GET ${session}`]
    const read = reads(host, session)
    act(() => screen.current.relist())
    await waitFor(() => expect(reads(host, session)).toBe(read + 1))
    await waitFor(() => expect(screen.current.detail?.id).toBe('s1'))
    expect(screen.current.failed).toBeNull()
  })

  it('reads the session again once a computer gone from the listing is back', async () => {
    const host = hostApi()
    host.state.machine = machine({ status: 'unreachable' })
    host.state.routes[`GET ${session}`] = {
      status: 502,
      body: { status: 502, code: 'agents_unreachable', message: '' },
    }
    const screen = openScreen(host)
    await waitFor(() => expect(screen.current.banner?.kind).toBe('unreachable'))
    await waitFor(() => expect(screen.current.failed).not.toBeNull())

    host.state.routes[`GET ${listing}`] = {
      body: { machines: [], sessions: host.state.sessions },
    }
    const read = reads(host, session)
    act(() => screen.current.relist())
    await waitFor(() => expect(screen.current.banner).toBeNull())
    await act(() => new Promise(resolve => setTimeout(resolve, 50)))
    expect(reads(host, session)).toBe(read)

    host.state.machine = machine()
    delete host.state.routes[`GET ${listing}`]
    delete host.state.routes[`GET ${session}`]
    act(() => screen.current.relist())
    await waitFor(() => expect(reads(host, session)).toBe(read + 1))
    await waitFor(() => expect(screen.current.detail?.id).toBe('s1'))
    expect(screen.current.failed).toBeNull()
  })

  it('leaves a session it has read to its feed once its machine is back', async () => {
    const host = hostApi()
    const screen = openScreen(host)
    await waitFor(() => expect(feedSockets().length).toBeGreaterThan(0))
    act(() => lastSocket().open())

    host.state.machine = machine({ status: 'unreachable' })
    act(() => lastSocket().close())
    act(() => screen.current.relist())
    await waitFor(() => expect(screen.current.banner?.kind).toBe('unreachable'))

    host.state.machine = machine()
    const read = reads(host, session)
    act(() => screen.current.relist())
    await waitFor(() => expect(screen.current.banner).toBeNull())
    await act(() => new Promise(resolve => setTimeout(resolve, 50)))
    expect(reads(host, session)).toBe(read)
  })

  it('reads a session live elsewhere again, without asking for its machine', async () => {
    const host = hostApi()
    host.state.detail = detail({
      status: 'live_elsewhere',
      liveHost: 'login-2',
    })
    const screen = openScreen(host)
    await waitFor(() =>
      expect(screen.current.banner).toMatchObject({
        kind: 'liveElsewhere',
        title: 'Live on login-2',
      })
    )
    const [listed, read] = [reads(host, listing), reads(host, session)]
    act(() => screen.current.banner?.act())
    await waitFor(() => expect(reads(host, session)).toBe(read + 1))
    expect(reads(host, listing)).toBe(listed)
  })

  describe('a session in a sandbox', () => {
    const sandbox = (
      state: NonNullable<Machine['sandbox']>['state'],
      status: Machine['status']
    ) =>
      machine({
        kind: 'pod',
        status,
        sandbox: {
          cluster: 'kind-dev',
          namespace: 'team-a',
          size: 'small',
          state,
          sources: [],
        },
      })
    const refused = {
      status: 409,
      body: { status: 409, code: 'agents_sandbox_stopped', message: '' },
    }
    function held() {
      let settle: (value: unknown) => void = () => {}
      const promise = new Promise(resolve => {
        settle = resolve
      })
      return { promise, settle }
    }

    it('starts a stopped sandbox again once, and reads the session once it runs', async () => {
      const host = hostApi()
      host.state.machine = sandbox('stopped', 'stopped')
      host.state.routes[`GET ${session}`] = refused
      const resumed = held()
      const resume = vi.fn(() => resumed.promise)
      const screen = openScreen(host, undefined, resume)
      await waitFor(() =>
        expect(screen.current.banner).toMatchObject({
          kind: 'sandboxStopped',
          action: en.detail.startAgain,
          busy: false,
        })
      )
      expect(screen.current.failed).toBeNull()
      act(() => screen.current.banner?.act())
      expect(screen.current.banner?.busy).toBe(true)
      act(() => screen.current.banner?.act())
      expect(resume).toHaveBeenCalledOnce()

      host.state.machine = sandbox('running', 'connected')
      delete host.state.routes[`GET ${session}`]
      const read = reads(host, session)
      await act(async () => resumed.settle(undefined))
      await waitFor(() => expect(screen.current.banner).toBeNull())
      await waitFor(() => expect(reads(host, session)).toBe(read + 1))
      await waitFor(() => expect(screen.current.detail?.id).toBe('s1'))
      expect(screen.current.failed).toBeNull()
    })

    it('says why starting it again threw', async () => {
      const host = hostApi()
      host.state.machine = sandbox('failed', 'failed')
      host.state.routes[`GET ${session}`] = refused
      const screen = openScreen(host, undefined, () =>
        Promise.reject(new TypeError('Failed to fetch'))
      )
      await waitFor(() =>
        expect(screen.current.banner?.kind).toBe('sandboxStopped')
      )
      act(() => screen.current.banner?.act())
      await waitFor(() =>
        expect(screen.current.notice?.text).toBe(
          'refused: TypeError: Failed to fetch'
        )
      )
      expect(screen.current.banner?.busy).toBe(false)
    })

    it('checks again, rather than offering to start it, where the host cannot', async () => {
      const host = hostApi()
      host.state.machine = sandbox('stopped', 'stopped')
      host.state.routes[`GET ${session}`] = refused
      const screen = openScreen(host)
      await waitFor(() =>
        expect(screen.current.banner).toMatchObject({
          kind: 'sandboxStopped',
          action: en.detail.checkAgain,
        })
      )
      const [listed, read] = [reads(host, listing), reads(host, session)]
      act(() => screen.current.banner?.act())
      await waitFor(() => expect(reads(host, listing)).toBe(listed + 1))
      await waitFor(() => expect(reads(host, session)).toBe(read + 1))
    })
  })

  it('says why a transcript never loaded by its code alone', async () => {
    const host = hostApi()
    host.state.routes[`GET ${session}`] = {
      status: 404,
      body: {
        status: 404,
        code: 'agents_session_not_found',
        message: 'session 20261113 not in the store',
      },
    }
    const screen = openScreen(host)
    await waitFor(() =>
      expect(screen.current.failed).toEqual({
        message: 'refused: agents_session_not_found',
      })
    )
    expect(screen.current.loading).toBe(false)

    const read = reads(host, session)
    act(() => screen.current.retry())
    await waitFor(() => expect(reads(host, session)).toBe(read + 1))
  })

  it('leaves a transcript that failed with nothing known to the host’s own line', async () => {
    const host = hostApi()
    host.state.routes[`GET ${session}`] = {
      status: 500,
      body: 'upstream went away',
    }
    const screen = openScreen(host)
    await waitFor(() =>
      expect(screen.current.failed).toEqual({ message: undefined })
    )
  })

  it('says how the running turn stands', async () => {
    const host = hostApi()
    const screen = openScreen(host)
    await waitFor(() => expect(feedSockets().length).toBeGreaterThan(0))
    act(() => lastSocket().open())

    frames(
      { seq: 1, type: 'turn_start', turnId: 't0' },
      { seq: 2, type: 'tool_start', name: 'Bash', args: '{}', callId: 'c1' },
      {
        seq: 3,
        type: 'decision',
        decision: {
          callId: 'c1',
          by: 'auto-reviewer',
          status: 'reviewing',
          at: '2026-11-13T12:00:00Z',
        },
      }
    )
    expect(screen.current.activity).toMatchObject({
      kind: 'working',
      word: 'Auto-reviewing an action',
    })
    expect(screen.current.statusText).toBe(en.status.running)

    act(() => lastSocket().close())
    expect(screen.current.activity).toEqual({
      kind: 'reconnecting',
      text: en.detail.reconnecting,
    })
  })

  it.each([
    ['claude-code/sonnet', undefined, true],
    ['gpt-5', true, true],
    ['gpt-5', undefined, false],
  ] as const)(
    'offers switching at a usage limit for %s with hasAiConnections=%s: %s',
    async (model, hasAiConnections, offersAccounts) => {
      const screen = openScreen(hostApi(), model, undefined, hasAiConnections)
      await waitFor(() => expect(feedSockets().length).toBeGreaterThan(0))
      act(() => lastSocket().open())
      frames(
        { seq: 1, type: 'turn_start', turnId: 't0' },
        {
          seq: 2,
          type: 'usage_limit_wait',
          turnId: 't0',
          content: 'Waiting for usage limit reset',
          resumeAt: '2026-11-13T21:30:00Z',
        }
      )
      expect(screen.current.activity).toEqual({
        kind: 'usageLimit',
        resumeAt: '2026-11-13T21:30:00Z',
        offersAccounts,
      })
      expect(screen.current.waitingAtLimit).toBe(true)
    }
  )

  it('stops saying the turn waits at its limit while the feed reconnects', async () => {
    const host = hostApi()
    const screen = openScreen(host, 'claude-code/sonnet')
    await waitFor(() => expect(FakeSocket.all.length).toBeGreaterThan(0))
    act(() => lastSocket().open())
    expect(screen.current.waitingAtLimit).toBe(false)
    frames(
      { seq: 1, type: 'turn_start', turnId: 't0' },
      {
        seq: 2,
        type: 'usage_limit_wait',
        turnId: 't0',
        content: 'Waiting for usage limit reset',
        resumeAt: '2026-11-13T21:30:00Z',
      }
    )
    expect(screen.current.waitingAtLimit).toBe(true)

    act(() => lastSocket().close())
    expect(screen.current.activity?.kind).toBe('reconnecting')
    expect(screen.current.waitingAtLimit).toBe(false)
  })
})
