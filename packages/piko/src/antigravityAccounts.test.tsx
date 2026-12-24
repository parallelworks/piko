// @vitest-environment jsdom
import { act, cleanup, renderHook, waitFor } from '@testing-library/react'
import { DateTime } from 'luxon'
import { type ReactNode, useState } from 'react'
import { SWRConfig } from 'swr'
import { IntlProvider } from 'use-intl'
import agents from '../locales/en/agents.json'
import agentTranscript from '../locales/en/agentTranscript.json'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import { useAiAccountChip, useAntigravityAccountLimits } from './aiAccounts'
import { useAiAccountsPanel } from './aiAccountsPanel'
import { type AntigravityAccount, antigravityRoutes } from './antigravityApi'
import type { paths } from './api'
import type { ClaudeRoutes } from './claudeApi'
import { createPwCodeApi } from './createPwCodeApi'
import { antigravityOnMachine } from './models'

const machine = '0123456789abcdef01234567'
const sessionId = 'sess-1'
const host = `/api/code/machines/${machine}`
const session = (id: string) => `${host}/sessions/${id}`
const NEON = 'acp/antigravity/gemini-4-neon'

function wrapper({ children }: { children: ReactNode }) {
  return (
    <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
      <IntlProvider
        locale='en'
        timeZone='America/Chicago'
        messages={{ agents, agentTranscript }}
      >
        {children}
      </IntlProvider>
    </SWRConfig>
  )
}

afterEach(cleanup)

const inHours = (hours: number) =>
  DateTime.now().plus({ hours, minutes: -1 }).toISO()

const accounts: AntigravityAccount[] = [
  {
    name: 'default',
    email: 'me@example.test',
    plan: 'Google AI Ultra',
    limits: [
      {
        id: 'gemini-weekly',
        models: 'Gemini Models',
        windowMinutes: 10_080,
        usedPercent: 25,
        resetsAt: inHours(48),
      },
      {
        id: 'gemini-5h',
        models: 'Gemini Models',
        windowMinutes: 300,
        usedPercent: 5,
        resetsAt: inHours(3),
      },
      {
        id: '3p-weekly',
        models: 'Claude and GPT models',
        windowMinutes: 10_080,
        usedPercent: 90,
      },
    ],
  },
  { name: 'work', email: 'work@example.test', sessions: ['sess-9'] },
]

const claudeAccounts = [
  { name: 'default' },
  { name: 'work', sessions: [sessionId, 'sess-2'] },
]

let closePanel = () => {}

/** Keeps the page's cache once the panel in it has closed, as the app does. */
function PageThatCloses({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(true)
  closePanel = () => setOpen(false)
  return wrapper({ children: open && children })
}

function daemon(
  overrides: (call: Call) => Reply | undefined = () => undefined
) {
  const fake = fakeApi((call: Call): Reply => {
    const special = overrides(call)
    if (special) {
      return special
    }
    if (call.method === 'PATCH') {
      return { body: {} }
    }
    if (call.path.endsWith('/antigravity/accounts')) {
      return { body: accounts }
    }
    if (call.path.endsWith('/claude-code/accounts')) {
      return { body: claudeAccounts }
    }
    if (call.path.endsWith('/antigravity/models')) {
      return { body: [{ id: NEON, name: 'Gemini Neon' }] }
    }
    if (call.path.endsWith('/models')) {
      return { body: [{ id: 'claude-code/opus', name: 'Opus' }] }
    }
    if (call.path.endsWith('/antigravity/accounts/work')) {
      return {}
    }
    throw new Error(`unexpected ${call.method} ${call.path}`)
  })
  return { ...fake, api: createPwCodeApi(fake.client) }
}

const allowed = antigravityOnMachine({
  antigravityAllowed: true,
  antigravityInstalled: true,
  antigravityAccounts: true,
  antigravityLogin: true,
  remoteStart: true,
})

interface PanelProps {
  model: string
  disabled?: boolean
  account?: string
  available?: boolean
  waitingAtLimit?: boolean
  session?: string
}

function renderPanel(props: PanelProps, fake = daemon(), inside = wrapper) {
  const spies = {
    switchAccount: vi.fn(),
    remember: vi.fn(),
    pickClaude: vi.fn(),
    pickAntigravity: vi.fn(),
    onClose: vi.fn(),
    onMovedOthers: vi.fn(),
  }
  const hook = renderHook(
    ({
      model,
      disabled = false,
      account,
      available = true,
      waitingAtLimit,
      session,
    }: PanelProps) =>
      useAiAccountsPanel(
        fake.api,
        {
          machine,
          machineName: 'My computer',
          sessionId: session,
          claudeInstalled: true,
          claudeAllowed: true,
          claudeLogin: true,
          waitingAtLimit,
          account: { value: 'work', onChange: spies.pickClaude },
          onClose: spies.onClose,
          onMovedOthers: spies.onMovedOthers,
        },
        {
          connections: [],
          model,
          allocation: undefined,
          disabled,
          switchAccount: spies.switchAccount,
          remember: spies.remember,
          antigravity: {
            ...(available ? allowed : antigravityOnMachine(undefined)),
            account: { value: account, onChange: spies.pickAntigravity },
          },
        }
      ),
    { wrapper: inside, initialProps: props }
  )
  const choice = (kind: 'claude' | 'antigravity', name: string) => {
    const found = hook.result.current.choices.find(
      c => c.kind === kind && c.account.name === name
    )
    if (!found) {
      throw new Error(`no ${kind} account ${name}`)
    }
    return found
  }
  return { ...fake, ...hook, ...spies, choice }
}

type Operation<
  Route extends keyof paths,
  Method extends string,
> = Method extends keyof paths[Route] ? paths[Route][Method] : never
type Asked<Route extends keyof paths, Method extends string> =
  Operation<Route, Method> extends { parameters: infer P }
    ? [P, Operation<Route, Method> extends { requestBody: infer B } ? B : never]
    : never
type Routes = typeof antigravityRoutes

describe('antigravityApi', () => {
  it("takes on every route what Claude Code's takes, which its calls send", () => {
    expectTypeOf<Asked<Routes['hostAccounts'], 'get'>>().toEqualTypeOf<
      Asked<ClaudeRoutes['hostAccounts'], 'get'>
    >()
    expectTypeOf<Asked<Routes['sessionAccounts'], 'get'>>().toEqualTypeOf<
      Asked<ClaudeRoutes['sessionAccounts'], 'get'>
    >()
    expectTypeOf<
      Asked<Routes['sessionModels'], 'get'>[0]['path']
    >().toEqualTypeOf<Asked<ClaudeRoutes['sessionModels'], 'get'>[0]['path']>()
    expectTypeOf<Asked<Routes['move'], 'post'>[0]>().toEqualTypeOf<
      Asked<ClaudeRoutes['move'], 'post'>[0]
    >()
    expectTypeOf<Asked<Routes['account'], 'delete'>>().toEqualTypeOf<
      Asked<ClaudeRoutes['account'], 'delete'>
    >()
    expectTypeOf<Asked<Routes['rename'], 'post'>>().toEqualTypeOf<
      Asked<ClaudeRoutes['rename'], 'post'>
    >()
    expectTypeOf<Asked<Routes['logins'], 'post'>>().toEqualTypeOf<
      Asked<ClaudeRoutes['logins'], 'post'>
    >()
    expectTypeOf<Asked<Routes['login'], 'get'>>().toEqualTypeOf<
      Asked<ClaudeRoutes['login'], 'get'>
    >()
    expectTypeOf<Asked<Routes['loginInput'], 'post'>>().toEqualTypeOf<
      Asked<ClaudeRoutes['loginInput'], 'post'>
    >()
    expect(Object.values(antigravityRoutes).join()).not.toContain('claude')
  })

  it('lists the models of the account asked for', async () => {
    const { api, calls } = daemon()
    renderHook(() => api.useAntigravityModels(machine, true, false, 'work'), {
      wrapper,
    })
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]?.query).toMatchObject({ account: 'work' })
  })
})

describe('antigravityOnMachine', () => {
  it("needs the CLI, the organization's leave and a pw that lists its accounts", () => {
    const machine = {
      antigravityAllowed: true,
      antigravityInstalled: true,
      antigravityAccounts: true,
      antigravityLogin: true,
    }
    expect(antigravityOnMachine(machine)).toEqual({
      available: true,
      login: true,
      accountRemove: false,
      accountRename: false,
    })
    for (const missing of [
      'antigravityAllowed',
      'antigravityInstalled',
      'antigravityAccounts',
    ]) {
      expect(antigravityOnMachine({ ...machine, [missing]: false })).toEqual({
        available: false,
        login: false,
        accountRemove: false,
        accountRename: false,
      })
    }
  })
})

describe('useAntigravityAccountLimits', () => {
  it('gives each group of models its own limits, the shorter window first', () => {
    const { result } = renderHook(
      () => useAntigravityAccountLimits(accounts[0]!, true),
      { wrapper }
    )
    expect(
      result.current.limits.map(l => [l.models, l.label, l.reading, l.reset])
    ).toEqual([
      ['Gemini', '5-hour limit', '5%', 'in 3h'],
      ['Gemini', 'Weekly limit', '25%', 'in 2d'],
      ['Claude and GPT', 'Weekly limit', '90%', null],
    ])
    expect(result.current.tier).toBe('Google AI Ultra')
    expect(result.current.status).toBeNull()
  })

  it('says why an account shows none', () => {
    const status = (account: AntigravityAccount, loaded = true) =>
      renderHook(() => useAntigravityAccountLimits(account, loaded), {
        wrapper,
      }).result.current.status
    expect(status({ name: 'a', signInRequired: true })).toBe('Not signed in')
    expect(status({ name: 'a', error: 'x' })).toBe('Usage unavailable')
    expect(status({ name: 'a' }, false)).toBe('Loading usage…')
    expect(status({ name: 'a' })).toBe('No limits reported.')
  })
})

describe('useAiAccountChip', () => {
  const chip = (model: string, ready = true) => {
    const { api } = daemon()
    return renderHook(
      () =>
        useAiAccountChip(api, {
          machine,
          model,
          account: undefined,
          connections: [],
          organization: 'lab',
          claudeReady: true,
          antigravityAccount: undefined,
          antigravityReady: ready,
        }),
      { wrapper }
    )
  }

  it('reads the limit the model in use draws on', async () => {
    const gemini = chip(NEON)
    await waitFor(() => expect(gemini.result.current?.reading).toBe('25%'))
    expect(gemini.result.current).toMatchObject({
      name: 'default',
      tone: 'normal',
      label: 'Antigravity · default: Gemini · Weekly limit · 25% · in 2d',
    })
    const claude = chip('acp/antigravity/claude-opus-5-5')
    await waitFor(() => expect(claude.result.current?.reading).toBe('90%'))
    expect(claude.result.current?.tone).toBe('warning')
  })

  it('shows none where the machine cannot list its Antigravity accounts', () => {
    expect(chip(NEON, false).result.current).toBeNull()
  })
})

describe('useAiAccountsPanel with Antigravity', () => {
  it("lists the machine's Antigravity accounts after its Claude Code ones", async () => {
    const { result } = renderPanel({ model: NEON })
    await waitFor(() => expect(result.current.choices).toHaveLength(4))
    expect(
      result.current.choices.map(c =>
        c.kind === 'connection' ? c.kind : [c.kind, c.account.name]
      )
    ).toEqual([
      ['claude', 'default'],
      ['claude', 'work'],
      ['antigravity', 'default'],
      ['antigravity', 'work'],
    ])
    expect(result.current.selectedIndex).toBe(2)
    expect(result.current.clis.map(c => [c.cli, c.label, c.addLabel])).toEqual([
      ['claude', 'Claude Code on My computer', 'Add Claude Code account'],
      ['antigravity', 'Antigravity on My computer', 'Add Antigravity account'],
    ])
  })

  it('asks nothing of a machine that cannot list them', async () => {
    const { result, calls } = renderPanel({
      model: 'claude-code/opus',
      available: false,
    })
    await waitFor(() => expect(result.current.choices).toHaveLength(2))
    expect(result.current.clis.map(c => c.cli)).toEqual(['claude'])
    expect(calls.filter(c => c.path.includes('antigravity'))).toEqual([])
  })

  it('switches the account alone while an Antigravity model runs', async () => {
    const panel = renderPanel({ model: NEON })
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.choose(panel.choice('antigravity', 'work')))
    await waitFor(() => expect(panel.onClose).toHaveBeenCalledOnce())
    expect(panel.pickAntigravity).toHaveBeenCalledExactlyOnceWith('work')
    expect(panel.pickClaude).not.toHaveBeenCalled()
    expect(panel.switchAccount).not.toHaveBeenCalled()
    expect(panel.remember).not.toHaveBeenCalled()
  })

  it("picks one of the account's models with it where its plan leaves out the one in use", async () => {
    const panel = renderPanel({ model: 'acp/antigravity/ultra-only' })
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.choose(panel.choice('antigravity', 'work')))
    await waitFor(() => expect(panel.onClose).toHaveBeenCalledOnce())
    expect(panel.switchAccount).toHaveBeenCalledExactlyOnceWith(NEON, 'work')
    expect(panel.remember).toHaveBeenCalledExactlyOnceWith(NEON, null)
    expect(panel.pickAntigravity).not.toHaveBeenCalled()
  })

  it("asks only for the session's models in a session, as the machine refuses its own where remote start is off", async () => {
    const panel = renderPanel(
      { model: 'claude-code/opus', session: sessionId },
      daemon(call =>
        call.path === `${host}/antigravity/models`
          ? { status: 403, body: { code: 'agents_remote_start_off' } }
          : undefined
      )
    )
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.refresh())
    await waitFor(() => expect(panel.result.current.refreshing).toBe(false))
    expect(panel.result.current.error).toBeFalsy()
    act(() => panel.result.current.choose(panel.choice('antigravity', 'work')))
    await waitFor(() =>
      expect(panel.switchAccount).toHaveBeenCalledExactlyOnceWith(NEON, 'work')
    )
  })

  it('says why the last pick failed, not an earlier one of the other CLI', async () => {
    const signedOut = { code: 'agents_antigravity_sign_in_required' }
    const panel = renderPanel(
      { model: 'org:lab/gpt' },
      daemon(call => {
        if (call.path.endsWith('/antigravity/models')) {
          return { status: 409, body: signedOut }
        }
        return call.path.endsWith('/models') ? { body: [] } : undefined
      })
    )
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.choose(panel.choice('claude', 'work')))
    await waitFor(() =>
      expect(panel.result.current.notice).toBe(
        'This account has no available models.'
      )
    )
    act(() => panel.result.current.choose(panel.choice('antigravity', 'work')))
    await waitFor(() =>
      expect(panel.result.current.error).toMatchObject(signedOut)
    )
    expect(panel.result.current.notice).toBeNull()
  })

  it('reads the models of each pick anew, past an earlier refusal or list', async () => {
    let answer: Reply = {
      status: 409,
      body: { code: 'agents_antigravity_sign_in_required' },
    }
    const panel = renderPanel(
      { model: NEON },
      daemon(call =>
        call.path.endsWith('/antigravity/models') ? answer : undefined
      )
    )
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    const pickWork = () =>
      act(() =>
        panel.result.current.choose(panel.choice('antigravity', 'work'))
      )
    pickWork()
    await waitFor(() => expect(panel.result.current.error).toBeTruthy())

    answer = { body: [{ id: NEON }] }
    pickWork()
    expect(panel.result.current.error).toBeFalsy()
    await waitFor(() => expect(panel.onClose).toHaveBeenCalledOnce())
    expect(panel.pickAntigravity).toHaveBeenCalledExactlyOnceWith('work')

    answer = { body: [{ id: 'acp/antigravity/lite' }] }
    pickWork()
    await waitFor(() =>
      expect(panel.switchAccount).toHaveBeenCalledExactlyOnceWith(
        'acp/antigravity/lite',
        'work'
      )
    )
    expect(panel.pickAntigravity).toHaveBeenCalledOnce()
  })

  it('switches once settings that were saving as the models came can change again', async () => {
    const panel = renderPanel({ model: 'claude-code/opus' })
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.choose(panel.choice('antigravity', 'work')))
    panel.rerender({ model: 'claude-code/opus', disabled: true })
    await waitFor(() =>
      expect(
        panel.calls.filter(c => c.path.endsWith('/antigravity/models'))
      ).toHaveLength(1)
    )
    await act(() => new Promise(resolve => setTimeout(resolve, 20)))
    expect(panel.result.current.notice).toBe('Loading Antigravity models…')
    expect(panel.switchAccount).not.toHaveBeenCalled()
    panel.rerender({ model: 'claude-code/opus' })
    await waitFor(() =>
      expect(panel.switchAccount).toHaveBeenCalledExactlyOnceWith(NEON, 'work')
    )
  })

  it('leaves a removed account for default even once the panel has closed', async () => {
    const panel = renderPanel(
      { model: NEON, account: 'work' },
      daemon(),
      PageThatCloses
    )
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    const removal = panel.result.current.antigravity.removeAccount('work')
    act(() => closePanel())
    await act(() => removal)
    expect(panel.pickAntigravity).toHaveBeenCalledExactlyOnceWith('default')
    expect(panel.switchAccount).not.toHaveBeenCalled()
  })

  it('ends a pick as Antigravity goes away, rather than making it once it is back', async () => {
    const panel = renderPanel({ model: 'claude-code/opus' })
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.choose(panel.choice('antigravity', 'work')))
    panel.rerender({ model: 'claude-code/opus', available: false })
    expect(panel.result.current.notice).toBeNull()
    panel.rerender({ model: 'claude-code/opus' })
    await waitFor(() =>
      expect(
        panel.calls.filter(c => c.path.endsWith('/antigravity/models'))
      ).toHaveLength(1)
    )
    await act(() => new Promise(resolve => setTimeout(resolve, 20)))
    expect(panel.switchAccount).not.toHaveBeenCalled()
    expect(panel.onClose).not.toHaveBeenCalled()
  })

  it('returns to the list to switch to an account just signed in, where a failure shows', async () => {
    const panel = renderPanel(
      { model: 'claude-code/opus' },
      daemon(call =>
        call.path.endsWith('/antigravity/models') ? { body: [] } : undefined
      )
    )
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.antigravity.startSignIn('work'))
    expect(panel.result.current.step?.cli).toBe('antigravity')
    act(() => panel.result.current.antigravity.selectSignedIn?.())
    expect(panel.result.current.step).toBeNull()
    await waitFor(() =>
      expect(panel.result.current.notice).toBe(
        'This account has no available models.'
      )
    )
  })

  it("picks one of the account's models from another provider, holding every other choice meanwhile", async () => {
    const panel = renderPanel({ model: 'claude-code/opus', session: sessionId })
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.choose(panel.choice('antigravity', 'work')))
    expect(panel.result.current.notice).toBe('Loading Antigravity models…')
    expect(
      panel.result.current.choices.every(panel.result.current.isDisabled)
    ).toBe(true)
    await waitFor(() => expect(panel.onClose).toHaveBeenCalledOnce())
    expect(panel.switchAccount).toHaveBeenCalledExactlyOnceWith(NEON, 'work')
    expect(panel.remember).toHaveBeenCalledExactlyOnceWith(NEON, null)
    expect(panel.calls).toContainEqual(
      expect.objectContaining({
        path: `${session(sessionId)}/antigravity/models`,
        query: expect.objectContaining({ account: 'work' }),
      })
    )
    expect(panel.calls.filter(c => c.method === 'PATCH')).toEqual([])
  })

  it('takes the Claude Code sessions at the limit along, each as the account picked', async () => {
    const panel = renderPanel({
      model: 'claude-code/opus',
      session: sessionId,
      waitingAtLimit: true,
    })
    await waitFor(() =>
      expect(panel.result.current.accounts.moveOthersLabel).toBe(
        'Also move 1 other session on work'
      )
    )
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.choose(panel.choice('antigravity', 'work')))
    await waitFor(() =>
      expect(panel.onMovedOthers).toHaveBeenCalledExactlyOnceWith(
        'Moved 1 other session to work',
        1,
        'work'
      )
    )
    expect(panel.calls.filter(c => c.method === 'PATCH')).toMatchObject([
      {
        path: `${session('sess-2')}/settings`,
        body: { model: NEON, antigravityAccount: 'work', allocation: '' },
      },
    ])
  })

  it('says why an account with no models to run was not switched to', async () => {
    const panel = renderPanel(
      { model: 'claude-code/opus' },
      daemon(call =>
        call.path === `${host}/antigravity/models` ? { body: [] } : undefined
      )
    )
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.choose(panel.choice('antigravity', 'work')))
    await waitFor(() =>
      expect(panel.result.current.notice).toBe(
        'This account has no available models.'
      )
    )
    expect(panel.switchAccount).not.toHaveBeenCalled()
    expect(panel.onClose).not.toHaveBeenCalled()
  })

  it("shows an Antigravity step in Antigravity's words, and removes through its own route", async () => {
    const panel = renderPanel({ model: NEON })
    await waitFor(() => expect(panel.result.current.choices).toHaveLength(4))
    act(() => panel.result.current.antigravity.startSignIn('home'))
    expect(panel.result.current.step?.cli).toBe('antigravity')
    expect(panel.result.current.title).toBe('Sign in to Antigravity')
    expect(panel.result.current.description).toBe('home on My computer')
    act(() => panel.result.current.antigravity.back())
    await waitFor(() => expect(panel.result.current.step).toBeNull())
    expect(panel.result.current.title).toBe('AI accounts')
    const work = panel.choice('antigravity', 'work')
    const steps = panel.result.current.accountsOf(work)
    const labels =
      work.kind === 'antigravity'
        ? steps?.actions(work.account).map(a => a.kind)
        : []
    expect(labels).toEqual(['use', 'signInAgain', 'rename', 'remove'])
    await act(() => panel.result.current.antigravity.removeAccount('work'))
    expect(panel.calls).toContainEqual(
      expect.objectContaining({
        method: 'DELETE',
        path: `${host}/antigravity/accounts/work`,
      })
    )
  })
})
