// @vitest-environment jsdom
import { act, cleanup, renderHook, waitFor } from '@testing-library/react'
import { DateTime } from 'luxon'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { IntlProvider } from 'use-intl'
import agents from '../locales/en/agents.json'
import agentTranscript from '../locales/en/agentTranscript.json'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import type { ClaudeAccount } from './claudeAccounts'
import { createPwCodeApi } from './createPwCodeApi'
import {
  type AiConnection,
  aiConnections,
  useAiAccountChip,
  useAiConnectionLimits,
} from './aiAccounts'
import { useAiAccountsPanel } from './aiAccountsPanel'

const machine = '0123456789abcdef01234567'
const sessionId = 'sess-1'
const hostAccounts = `/api/code/machines/${machine}/claude-code/accounts`
const sessionAccounts = `/api/code/machines/${machine}/sessions/${sessionId}/claude-code/accounts`
const hostModels = `/api/code/machines/${machine}/claude-code/models`
const sessionModels = `/api/code/machines/${machine}/sessions/${sessionId}/models`
const settingsPath = (id: string) =>
  `/api/code/machines/${machine}/sessions/${id}/settings`
const usagePath = (name: string) =>
  `/api/organizations/lab/users/alice/ai-providers/${name}/usage`

function wrapperIn(timeZone = 'America/Chicago') {
  return ({ children }: { children: ReactNode }) => (
    <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
      <IntlProvider
        locale='en'
        timeZone={timeZone}
        messages={{ agents, agentTranscript }}
      >
        {children}
      </IntlProvider>
    </SWRConfig>
  )
}

afterEach(cleanup)

// A minute short, so each countdown rounds up to the whole unit.
const inHours = (hours: number) =>
  DateTime.now().plus({ hours, minutes: -1 }).toISO()

const codexUsage = {
  plan: 'plus',
  limits: [
    {
      id: 'primary',
      kind: 'rate_limit',
      usedPercent: 42,
      windowMinutes: 300,
      resetsAt: inHours(2),
    },
    {
      id: 'secondary',
      kind: 'rate_limit',
      usedPercent: 87.5,
      windowMinutes: 10_080,
      resetsAt: inHours(72),
    },
  ],
}

const claudeAccounts: ClaudeAccount[] = [
  { name: 'default', email: 'me@example.test', weeklyUsedPercent: 12 },
  {
    name: 'work',
    email: 'work@example.test',
    fiveHourUsedPercent: 100,
    fiveHourResetsAt: inHours(2),
    weeklyUsedPercent: 40,
    sessions: [sessionId, 'sess-2'],
  },
]

const claudeModels = [
  { id: 'claude-code/opus', name: 'Opus' },
  { id: 'claude-code/sonnet', name: 'Sonnet' },
]

/** A machine running Claude Code, and the platform reporting each connection's usage. */
function platform(
  usage: Record<string, unknown> = { home: codexUsage },
  accounts = claudeAccounts
) {
  const fake = fakeApi((call: Call): Reply => {
    if (call.path === hostAccounts || call.path === sessionAccounts) {
      return {
        body:
          call.query['namesOnly'] === 'true'
            ? accounts.map(({ name, displayName, sessions }) => ({
                name,
                displayName,
                sessions,
              }))
            : accounts,
      }
    }
    if (call.path === hostModels || call.path === sessionModels) {
      return { body: claudeModels }
    }
    for (const [name, body] of Object.entries(usage)) {
      if (call.path === usagePath(name)) {
        return { body }
      }
    }
    throw new Error(`unexpected ${call.method} ${call.path}`)
  })
  return { ...fake, api: createPwCodeApi(fake.client) }
}

const listed = (
  owner: string,
  connection: string,
  type: string,
  model: string,
  { provider = connection, usage = true } = {}
) => ({
  id: `${owner}:${connection}/${model}`,
  provider,
  provider_name: connection,
  provider_owner: owner,
  provider_type: type,
  supports_usage: usage,
})

const usageOf = (name: string) =>
  `/api/organizations/lab/ai-providers/${name}/usage`

/** A connection the organization shares, which the platform lists without an owner. */
const orgListed = (connection: string, type: string, model: string) => {
  const { provider_owner: _owner, ...shared } = listed(
    'org',
    connection,
    type,
    model
  )
  return shared
}

const glm: AiConnection = {
  owner: null,
  name: 'glm',
  kind: 'zai',
  displayName: 'glm',
  title: 'Z.ai Coding Plan · glm',
  model: 'org:glm/glm-5.4',
  modelName: 'glm-5.4',
  selected: false,
  issue: undefined,
}

const models = [
  listed('org', 'openai', 'openai', 'gpt-5'),
  listed('alice', 'home', 'codex', 'gpt-5'),
  listed('alice', 'home', 'codex', 'gpt-5-codex'),
  listed('alice', 'work', 'github-copilot', 'gpt-4.1'),
  listed('alice', 'work', 'github-copilot', 'gpt-5'),
  listed('bob', 'shared', 'codex', 'gpt-5'),
  // Z.ai billed as it is used, which reports no limits.
  listed('alice', 'metered', 'zai', 'glm-5.2', { usage: false }),
]

const codex: AiConnection = {
  owner: 'alice',
  name: 'home',
  kind: 'codex',
  displayName: 'home',
  title: 'Codex · home',
  model: 'alice:home/gpt-5',
  modelName: 'gpt-5',
  selected: false,
  issue: undefined,
}

const copilot: AiConnection = {
  owner: 'alice',
  name: 'work',
  kind: 'github-copilot',
  displayName: 'work',
  title: 'GitHub Copilot · work',
  model: 'alice:work/gpt-5',
  modelName: 'gpt-5',
  selected: false,
  issue: undefined,
}

describe('aiConnections', () => {
  it("offers one connection for each of the reader's own connections that report usage, keeping the model's name", () => {
    expect(
      aiConnections(models, 'alice', 'org:openai/gpt-5', [
        {
          provider_name: 'work',
          provider_owner: 'alice',
          status: 'unauthorized',
        },
      ])
    ).toEqual([codex, { ...copilot, issue: 'unauthorized' }])
  })

  it("marks the connection a session runs on, and offers another's first model when none shares the name", () => {
    expect(aiConnections(models, 'alice', 'alice:home/gpt-5-codex')).toEqual([
      {
        ...codex,
        model: 'alice:home/gpt-5-codex',
        modelName: 'gpt-5-codex',
        selected: true,
      },
      { ...copilot, model: 'alice:work/gpt-4.1', modelName: 'gpt-4.1' },
    ])
    expect(aiConnections(models, '', 'org:openai/gpt-5')).toEqual([])
  })

  it("offers the organization's connections that report usage after the reader's own, even one of the same name", () => {
    const offered = aiConnections(
      [
        orgListed('glm', 'zai', 'glm-5.4'),
        orgListed('home', 'codex', 'gpt-5'),
        { ...orgListed('metered', 'openai', 'gpt-5'), supports_usage: false },
        listed('alice', 'home', 'codex', 'gpt-5'),
        listed('bob', 'shared', 'codex', 'gpt-5'),
      ],
      'alice',
      'org:glm/glm-5.4',
      [{ provider_name: 'home', status: 'unauthorized' }]
    )
    expect(offered).toEqual([
      codex,
      { ...glm, selected: true },
      {
        ...codex,
        owner: null,
        model: 'org:home/gpt-5',
        issue: 'unauthorized',
      },
    ])
  })

  it('offers any provider that reports usage, naming the product only where the connection does not', () => {
    const titles = aiConnections(
      [
        listed('alice', 'glm', 'zai', 'glm-5.2', { provider: 'GLM' }),
        listed('alice', 'mycodex', 'codex', 'gpt-5', { provider: 'My Codex' }),
        listed('alice', 'next', 'some-new-provider', 'm1', {
          provider: 'Next lab',
        }),
      ],
      'alice',
      null
    ).map(p => [p.title, p.displayName, p.modelName])
    expect(titles).toEqual([
      ['Z.ai Coding Plan · GLM', 'GLM', 'glm-5.2'],
      ['My Codex', 'My Codex', 'gpt-5'],
      ['Next lab', 'Next lab', 'm1'],
    ])
  })
})

describe('useAiConnectionLimits', () => {
  it("reads a connection the organization shares from the organization's own route", async () => {
    const fake = fakeApi(call => {
      if (call.path !== usageOf('glm')) {
        throw new Error(`unexpected ${call.method} ${call.path}`)
      }
      return { body: codexUsage }
    })
    const api = createPwCodeApi(fake.client)
    const { result } = renderHook(
      () => ({
        usage: useAiConnectionLimits(api, glm, 'lab'),
        refresh: api.useRefreshAiConnectionUsage(),
      }),
      { wrapper: wrapperIn() }
    )
    await waitFor(() => expect(result.current.usage.limits).toHaveLength(2))
    await act(() => result.current.refresh())
    expect(fake.calls).toHaveLength(2)
  })

  it("words a Codex connection's limits, and finds the one nearest running out", async () => {
    const { api } = platform()
    const { result } = renderHook(
      () => useAiConnectionLimits(api, codex, 'lab'),
      { wrapper: wrapperIn() }
    )
    expect(result.current.status).toBe('Loading usage…')
    await waitFor(() => expect(result.current.status).toBeNull())
    const weekly = {
      id: 'limit-secondary',
      label: 'Weekly limit',
      reading: '87.5%',
      used: 87.5,
      reset: 'in 3d',
      resetTitle: expect.stringMatching(/^resets /),
    }
    expect(result.current).toEqual({
      status: null,
      tier: 'plus',
      limits: [
        {
          id: 'limit-primary',
          label: '5-hour limit',
          reading: '42%',
          used: 42,
          reset: 'in 2h',
          resetTitle: expect.stringMatching(/^resets /),
        },
        weekly,
      ],
      highest: weekly,
    })
  })

  it('says the day a Copilot quota renews in UTC, as GitHub gives a day and not an instant', async () => {
    const renews = '2027-01-01T12:00:00Z'
    const { api } = platform({
      work: {
        plan: 'individual',
        limits: [
          {
            id: 'premium_interactions',
            kind: 'quota',
            usedPercent: 31,
            remaining: 207,
            limit: 300,
            resetsAt: renews,
          },
          { id: 'chat', kind: 'quota', usedPercent: 2, resetsAt: renews },
        ],
      },
    })
    const { result } = renderHook(
      () => useAiConnectionLimits(api, copilot, 'lab'),
      // Already Jan 2 there, at noon UTC.
      { wrapper: wrapperIn('Pacific/Kiritimati') }
    )
    await waitFor(() => expect(result.current.status).toBeNull())
    expect(result.current.limits).toEqual([
      {
        id: 'limit-premium_interactions',
        label: 'Premium interactions',
        reading: '31%',
        used: 31,
        reset: 'Jan 1',
        resetTitle: 'resets Jan 1',
      },
      {
        id: 'limit-chat',
        label: 'Chat',
        reading: '2%',
        used: 2,
        reset: 'Jan 1',
        resetTitle: 'resets Jan 1',
      },
    ])
  })

  it('says what each budget counts where the provider does, and leaves per-minute ones out of the nearest', async () => {
    const budget = (
      unit: string,
      windowMinutes: number,
      usedPercent: number
    ) => ({
      id: `${unit}-${windowMinutes}`,
      kind: 'quota',
      unit,
      windowMinutes,
      usedPercent,
      resetsAt: inHours(2),
    })
    const { api } = platform({
      budgeted: {
        observedAt: DateTime.now().toISO(),
        limits: [
          budget('credits', 1440, 75),
          budget('requests', 1, 100),
          budget('input-tokens', 1, 10),
        ],
      },
    })
    const budgeted: AiConnection = {
      ...codex,
      name: 'budgeted',
      kind: 'some-new-provider',
      title: 'Budgeted',
    }
    const { result } = renderHook(
      () => useAiConnectionLimits(api, budgeted, 'lab'),
      { wrapper: wrapperIn() }
    )
    await waitFor(() => expect(result.current.status).toBeNull())
    expect(result.current.limits.map(l => [l.label, l.reading])).toEqual([
      ['Credits · 1-day limit', '75%'],
      ['Requests · 1-minute limit', '100%'],
      ['Input tokens · 1-minute limit', '10%'],
    ])
    expect(result.current.highest?.label).toBe('Credits · 1-day limit')
  })

  it('words a Z.ai Coding Plan as its windows and its monthly tool quota', async () => {
    const { api } = platform({
      glm: {
        plan: 'pro',
        limits: [
          {
            id: 'token_quota',
            kind: 'rate_limit',
            usedPercent: 20,
            windowMinutes: 300,
          },
          {
            id: 'token_quota-2',
            kind: 'rate_limit',
            usedPercent: 55,
            windowMinutes: 10_080,
          },
          { id: 'monthly_tool_usage', kind: 'tool_usage', usedPercent: 5 },
        ],
      },
    })
    const { result } = renderHook(
      () =>
        useAiConnectionLimits(
          api,
          { ...codex, name: 'glm', kind: 'zai' },
          'lab'
        ),
      { wrapper: wrapperIn() }
    )
    await waitFor(() => expect(result.current.status).toBeNull())
    expect(result.current.limits.map(l => l.label)).toEqual([
      '5-hour limit',
      'Weekly limit',
      'Monthly tool usage',
    ])
    expect(result.current.highest?.reading).toBe('55%')
    expect(result.current.tier).toBe('pro')
  })

  it("says why a connection can't serve its models, without reading its usage", () => {
    const { api, calls } = platform()
    const { result } = renderHook(
      () =>
        useAiConnectionLimits(api, { ...codex, issue: 'unauthorized' }, 'lab'),
      { wrapper: wrapperIn() }
    )
    expect(result.current).toMatchObject({
      status: agentTranscript.providerIssue.keyRejected,
      limits: [],
      highest: null,
    })
    expect(calls).toEqual([])
  })
})

describe('useAiAccountChip', () => {
  it('shows the Codex connection a session runs on, warning as a limit nears', async () => {
    const { api } = platform()
    const { result } = renderHook(
      () =>
        useAiAccountChip(api, {
          machine,
          model: codex.model,
          account: undefined,
          connections: [{ ...codex, selected: true }],
          organization: 'lab',
          claudeReady: true,
        }),
      { wrapper: wrapperIn() }
    )
    expect(result.current).toEqual({
      name: 'home',
      reading: null,
      tone: 'normal',
      label: 'Codex · home',
      available: true,
    })
    await waitFor(() => expect(result.current?.reading).toBe('87.5%'))
    expect(result.current).toEqual({
      name: 'home',
      reading: '87.5%',
      tone: 'warning',
      label: 'Codex · home: Weekly limit · 87.5% · in 3d',
      available: true,
    })
  })

  it("shows a connection the organization shares, with the usage the organization's route reports", async () => {
    const fake = fakeApi(call => {
      if (call.path !== usageOf('glm')) {
        throw new Error(`unexpected ${call.method} ${call.path}`)
      }
      return { body: codexUsage }
    })
    const api = createPwCodeApi(fake.client)
    const { result } = renderHook(
      () =>
        useAiAccountChip(api, {
          machine,
          model: glm.model,
          account: undefined,
          connections: [codex, { ...glm, selected: true }],
          organization: 'lab',
          claudeReady: true,
        }),
      { wrapper: wrapperIn() }
    )
    await waitFor(() => expect(result.current?.reading).toBe('87.5%'))
    expect(result.current?.name).toBe('glm')
  })

  it("shows a Claude Code account's usage from the machine's accounts, not the session's", async () => {
    const { api, calls } = platform()
    const { result } = renderHook(
      () =>
        useAiAccountChip(api, {
          machine,
          model: 'claude-code/sonnet',
          account: 'work',
          connections: [codex],
          organization: 'lab',
          claudeReady: true,
        }),
      { wrapper: wrapperIn() }
    )
    await waitFor(() => expect(result.current?.reading).toBe('100%'))
    expect(result.current).toEqual({
      name: 'work',
      reading: '100%',
      tone: 'danger',
      label: 'Claude Code · work: 5-hour limit · 100% · in 2h',
      available: true,
    })
    expect(new Set(calls.map(c => c.path))).toEqual(new Set([hostAccounts]))
  })

  it('names a renamed Claude Code account as the reader named it', async () => {
    const { api } = platform({}, [{ name: 'work', displayName: 'Lab account' }])
    const { result } = renderHook(
      () =>
        useAiAccountChip(api, {
          machine,
          model: 'claude-code/sonnet',
          account: 'work',
          connections: [],
          organization: 'lab',
          claudeReady: true,
        }),
      { wrapper: wrapperIn() }
    )
    await waitFor(() => expect(result.current?.name).toBe('Lab account'))
    expect(result.current?.label).toMatch(/^Claude Code · Lab account/)
  })

  it("shows nothing, reading nothing, on a model outside the reader's accounts", async () => {
    const { api, calls } = platform()
    const { result } = renderHook(
      () =>
        useAiAccountChip(api, {
          machine,
          model: 'org:openai/gpt-5',
          account: 'work',
          connections: [codex, copilot],
          organization: 'lab',
          claudeReady: true,
        }),
      { wrapper: wrapperIn() }
    )
    expect(result.current).toBeNull()
    await act(() => Promise.resolve())
    expect(calls).toEqual([])
  })

  it('opens without a machine for a Codex or Copilot connection, not for a Claude Code account', () => {
    const { api } = platform()
    const available = (model: string, connections: AiConnection[]) =>
      renderHook(
        () =>
          useAiAccountChip(api, {
            machine: '',
            model,
            account: undefined,
            connections,
            organization: 'lab',
            claudeReady: false,
          }),
        { wrapper: wrapperIn() }
      ).result.current?.available
    expect(available(codex.model, [{ ...codex, selected: true }])).toBe(true)
    expect(available('claude-code/sonnet', [])).toBe(false)
  })
})

type PanelProps = {
  model: string
  account?: string
  connections?: AiConnection[]
  installed?: boolean
  waitingAtLimit?: boolean
  session?: string
  accountDisabled?: boolean
}

function renderPanel(props: PanelProps, machineApi = platform()) {
  const switchAccount = vi.fn()
  const remember = vi.fn()
  const onChange = vi.fn()
  const onClose = vi.fn()
  const onMovedOthers = vi.fn()
  const onMoveError = vi.fn()
  const hook = renderHook(
    ({
      model,
      account,
      connections = [codex, copilot],
      installed = true,
      waitingAtLimit,
      session,
      accountDisabled = false,
    }: PanelProps) =>
      useAiAccountsPanel(
        machineApi.api,
        {
          machine,
          machineName: 'My computer',
          sessionId: session,
          claudeInstalled: installed,
          claudeAllowed: true,
          claudeLogin: true,
          waitingAtLimit,
          account: { value: account, disabled: accountDisabled, onChange },
          onClose,
          onMovedOthers,
          onMoveError,
        },
        {
          connections,
          model,
          allocation: 'research',
          disabled: false,
          switchAccount,
          remember,
        }
      ),
    { wrapper: wrapperIn(), initialProps: props }
  )
  return {
    ...machineApi,
    ...hook,
    switchAccount,
    remember,
    onChange,
    onClose,
    onMovedOthers,
    onMoveError,
  }
}

/** A session waiting at the limit of `work`, which runs `sessions` when they are read for the move, on a machine that lets no session start from here. */
async function atWorkLimit(
  sessions: string[],
  settle: (id: string) => Reply = () => ({ body: {} }),
  props: Partial<PanelProps> = {}
) {
  const machineApi = platform({ home: codexUsage }, [
    claudeAccounts[0]!,
    { ...claudeAccounts[1]!, sessions: [sessionId, 'sess-2', 'sess-3'] },
  ])
  const panel = renderPanel(
    {
      model: 'claude-code/sonnet',
      account: 'work',
      waitingAtLimit: true,
      session: sessionId,
      ...props,
    },
    machineApi
  )
  await waitFor(() => expect(panel.result.current.accounts.others).toBe(2))
  machineApi.answer(call => {
    if (call.method === 'PATCH') {
      return settle(call.path.split('/').at(-2)!)
    }
    if (call.path === hostAccounts) {
      return { status: 403, body: { code: 'agents_remote_start_off' } }
    }
    if (call.path === sessionAccounts) {
      return { body: [{ name: 'default' }, { name: 'work', sessions }] }
    }
    throw new Error(`unexpected ${call.method} ${call.path}`)
  })
  const before = machineApi.calls.length
  const since = () => machineApi.calls.slice(before)
  const patches = () => since().filter(c => c.method === 'PATCH')
  return { ...panel, since, patches }
}

describe('useAiAccountsPanel', () => {
  it("lists the reader's connections, then the machine's Claude Code accounts, and switches to a connection at once", async () => {
    const { result, switchAccount, remember, onChange, onClose } = renderPanel({
      model: 'claude-code/sonnet',
      account: 'work',
    })
    await waitFor(() => expect(result.current.choices).toHaveLength(4))
    expect(result.current.choices).toEqual([
      { kind: 'connection', connection: codex },
      { kind: 'connection', connection: copilot },
      { kind: 'claude', account: expect.objectContaining({ name: 'default' }) },
      { kind: 'claude', account: expect.objectContaining({ name: 'work' }) },
    ])
    expect(result.current.selectedIndex).toBe(3)
    expect(result.current.title).toBe('AI accounts')
    expect(result.current.accountsLabel).toBe('Claude Code on My computer')
    expect(result.current.addLabel).toBe('Add Claude Code account')
    const [home] = result.current.choices
    act(() => result.current.choose(home!))
    expect(switchAccount).toHaveBeenCalledExactlyOnceWith(codex.model)
    expect(remember).toHaveBeenCalledExactlyOnceWith(codex.model, null)
    expect(onClose).toHaveBeenCalledOnce()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('switches a Claude Code account alone while a Claude Code model runs', async () => {
    const { result, switchAccount, onChange, onClose } = renderPanel({
      model: 'claude-code/sonnet',
      account: 'work',
    })
    await waitFor(() => expect(result.current.choices).toHaveLength(4))
    act(() => result.current.choose(result.current.choices[2]!))
    expect(onChange).toHaveBeenCalledExactlyOnceWith('default')
    expect(onClose).toHaveBeenCalledOnce()
    expect(switchAccount).not.toHaveBeenCalled()
  })

  it("picks one of a Claude Code account's models when switching to it from another provider", async () => {
    const { result, calls, switchAccount, remember, onChange, onClose } =
      renderPanel({
        model: codex.model,
        connections: [{ ...codex, selected: true }],
      })
    await waitFor(() => expect(result.current.choices).toHaveLength(3))
    expect(result.current.selectedIndex).toBe(0)
    act(() => result.current.choose(result.current.choices[2]!))
    expect(result.current.notice).toBe('Loading Claude models…')
    expect(result.current.isDisabled(result.current.choices[0]!)).toBe(true)
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
    expect(switchAccount).toHaveBeenCalledExactlyOnceWith(
      'claude-code/opus',
      'work'
    )
    expect(remember).toHaveBeenCalledExactlyOnceWith('claude-code/opus', null)
    expect(onChange).not.toHaveBeenCalled()
    expect(calls).toContainEqual(
      expect.objectContaining({
        path: hostModels,
        query: expect.objectContaining({ account: 'work' }),
      })
    )
  })

  it("offers only the reader's connections where Claude Code doesn't run, and says when there are none", async () => {
    const { result, rerender, calls } = renderPanel({
      model: 'org:openai/gpt-5',
      installed: false,
    })
    expect(result.current.showsClaude).toBe(false)
    expect(result.current.choices.map(c => c.kind)).toEqual([
      'connection',
      'connection',
    ])
    expect(result.current.empty).toBe(false)
    rerender({ model: 'org:openai/gpt-5', installed: false, connections: [] })
    expect(result.current.empty).toBe(true)
    await act(() => Promise.resolve())
    expect(calls).toEqual([])
  })

  it('offers to switch connections at a limit, taking Claude Code sessions along only from a Claude Code account', async () => {
    const claude = renderPanel({
      model: 'claude-code/sonnet',
      account: 'work',
      waitingAtLimit: true,
      session: sessionId,
    })
    await waitFor(() =>
      expect(claude.result.current.accounts.moveOthersLabel).toBe(
        'Also move 1 other session on work'
      )
    )
    expect(claude.result.current.title).toBe('Switch account')
    cleanup()
    const codexAtLimit = renderPanel({
      model: codex.model,
      account: 'work',
      connections: [{ ...codex, selected: true }],
      waitingAtLimit: true,
      session: sessionId,
    })
    await waitFor(() =>
      expect(codexAtLimit.result.current.choices).toHaveLength(3)
    )
    expect(codexAtLimit.result.current.title).toBe('Switch account')
    expect(codexAtLimit.result.current.accounts.moveOthersLabel).toBeNull()
  })

  it('takes the other sessions at the limit along to a connection', async () => {
    const panel = await atWorkLimit([sessionId, 'sess-2', 'sess-3'])
    act(() => panel.result.current.choose(panel.result.current.choices[0]!))
    expect(panel.switchAccount).toHaveBeenCalledExactlyOnceWith(codex.model)
    expect(panel.onClose).toHaveBeenCalledOnce()
    await waitFor(() =>
      expect(panel.onMovedOthers).toHaveBeenCalledExactlyOnceWith(
        'Moved 2 other sessions to home',
        2,
        'home'
      )
    )
    const body = { model: codex.model, allocation: '' }
    expect(panel.patches()).toMatchObject([
      { path: settingsPath('sess-2'), body },
      { path: settingsPath('sess-3'), body },
    ])
    expect(panel.onMoveError).not.toHaveBeenCalled()
  })

  it('leaves the other sessions on their subscription when the connection bills an allocation, and says so', async () => {
    const panel = await atWorkLimit(
      [sessionId, 'sess-2', 'sess-3'],
      undefined,
      {
        connections: [glm],
      }
    )
    act(() => panel.result.current.choose(panel.result.current.choices[0]!))
    expect(panel.switchAccount).toHaveBeenCalledExactlyOnceWith(glm.model)
    expect(panel.remember).toHaveBeenCalledExactlyOnceWith(
      glm.model,
      'research'
    )
    await waitFor(() =>
      expect(panel.onMovedOthers).toHaveBeenCalledExactlyOnceWith(
        'No other session moved to glm',
        0,
        'glm'
      )
    )
    expect(panel.patches()).toEqual([])
  })

  it('leaves the other sessions where they are once the reader unticks them, or while the account cannot change', async () => {
    const unticked = await atWorkLimit([sessionId, 'sess-2', 'sess-3'])
    act(() => unticked.result.current.accounts.setMoveOthers(false))
    act(() =>
      unticked.result.current.choose(unticked.result.current.choices[0]!)
    )
    expect(unticked.switchAccount).toHaveBeenCalledOnce()
    cleanup()
    const fixed = await atWorkLimit(
      [sessionId, 'sess-2', 'sess-3'],
      undefined,
      { accountDisabled: true }
    )
    expect(fixed.result.current.accounts.moveOthersLabel).toBeNull()
    act(() => fixed.result.current.choose(fixed.result.current.choices[0]!))
    expect(fixed.switchAccount).toHaveBeenCalledOnce()
    await act(() => new Promise(resolve => setTimeout(resolve)))
    for (const panel of [unticked, fixed]) {
      expect(panel.since()).toEqual([])
      expect(panel.onMovedOthers).not.toHaveBeenCalled()
    }
  })

  it('moves only the sessions still on the account, and says how many the machine let move', async () => {
    const left = await atWorkLimit([sessionId, 'sess-3'])
    act(() => left.result.current.choose(left.result.current.choices[0]!))
    await waitFor(() =>
      expect(left.onMovedOthers).toHaveBeenCalledWith(
        'Moved 1 other session to home',
        1,
        'home'
      )
    )
    expect(left.patches().map(c => c.path)).toEqual([settingsPath('sess-3')])
    cleanup()
    const refusal = { status: 409, body: { code: 'agents_session_busy' } }
    const partly = await atWorkLimit([sessionId, 'sess-2', 'sess-3'], id =>
      id === 'sess-2' ? refusal : { body: {} }
    )
    act(() => partly.result.current.choose(partly.result.current.choices[0]!))
    await waitFor(() =>
      expect(partly.onMovedOthers).toHaveBeenCalledWith(
        'Moved 1 other session to home',
        1,
        'home'
      )
    )
    expect(partly.onMoveError).not.toHaveBeenCalled()
    cleanup()
    const refused = await atWorkLimit(
      [sessionId, 'sess-2', 'sess-3'],
      () => refusal
    )
    act(() => refused.result.current.choose(refused.result.current.choices[0]!))
    await waitFor(() =>
      expect(refused.onMoveError).toHaveBeenCalledExactlyOnceWith(
        expect.objectContaining({ code: 'agents_session_busy' })
      )
    )
    expect(refused.onMovedOthers).not.toHaveBeenCalled()
  })

  it('reports a move the machine never answered, rather than counting it', async () => {
    const lost = await atWorkLimit([sessionId, 'sess-2'], () => ({
      status: 502,
    }))
    act(() => lost.result.current.choose(lost.result.current.choices[0]!))
    await waitFor(() =>
      expect(lost.onMoveError).toHaveBeenCalledExactlyOnceWith(
        new Error('HTTP 502')
      )
    )
    expect(lost.onMovedOthers).not.toHaveBeenCalled()
  })

  it("shows Refresh working until each connection's usage has answered, where Claude Code doesn't run", async () => {
    const machineApi = platform()
    const { result } = renderHook(
      () => ({
        usage: useAiConnectionLimits(machineApi.api, codex, 'lab'),
        panel: useAiAccountsPanel(
          machineApi.api,
          {
            machine,
            machineName: 'My computer',
            claudeInstalled: false,
            claudeAllowed: true,
            account: { value: undefined, onChange: vi.fn() },
            onClose: vi.fn(),
          },
          {
            connections: [codex],
            model: codex.model,
            allocation: undefined,
            disabled: false,
            switchAccount: vi.fn(),
            remember: vi.fn(),
          }
        ),
      }),
      { wrapper: wrapperIn() }
    )
    await waitFor(() => expect(result.current.usage.status).toBeNull())
    expect(result.current.panel.refreshing).toBe(false)
    const { held, answer, release } = heldAnswers()
    machineApi.answer(answer)
    act(() => result.current.panel.refresh())
    expect(result.current.panel.refreshing).toBe(true)
    await waitFor(() => expect(held).toHaveLength(1))
    expect(result.current.panel.refreshing).toBe(true)
    expect(machineApi.calls.map(c => c.path)).toEqual([
      usagePath('home'),
      usagePath('home'),
    ])
    expect(result.current.usage.highest?.reading).toBe('87.5%')
    await act(async () => release({ status: 502, body: {} }))
    await waitFor(() => expect(result.current.panel.refreshing).toBe(false))
  })
})
