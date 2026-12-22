// @vitest-environment jsdom
import type { BoundSetting } from '@parallelworks/ui/ai/headless'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { createTranslator, IntlProvider } from 'use-intl'
import agentTranscript from '../locales/en/agentTranscript.json'
import agents from '../locales/en/agents.json'
import { type Call, fakeApi } from '../test/fakeApi'
import { slashAction } from './command'
import { completeCommand } from './commandCompletion'
import { createPwCodeApi } from './createPwCodeApi'
import type { PwCodeTranslator } from './messages'
import {
  modelGroups,
  platformModelStatus,
  providerIssueOf,
  type PwCodePlatformModelList,
  useModelPicker,
} from './modelPicker'

const words = createTranslator({
  locale: 'en',
  messages: { agentTranscript },
  namespace: 'agentTranscript',
}) as unknown as PwCodeTranslator<'agentTranscript'>

const machine = '0123456789abcdef01234567'
const hostModels = `/api/code/machines/${machine}/claude-code/models`
const antigravityModels = `/api/code/machines/${machine}/antigravity/models`

const gpt = {
  id: 'org:openai/gpt-5',
  name: 'GPT-5',
  provider: 'OpenAI',
  provider_name: 'openai',
  provider_owner: 'org',
}
const mine = {
  id: 'carol:local/qwen',
  name: 'Qwen',
  provider: 'Local',
  provider_name: 'local',
  provider_owner: 'carol',
}
const shared = {
  id: 'ana:lab/llama',
  name: 'Llama',
  provider: 'Lab',
  provider_name: 'lab',
  provider_owner: 'ana',
}

describe('providerIssueOf', () => {
  const rejected = {
    provider_name: 'lab',
    provider_owner: 'ana',
    status: 'unauthorized' as const,
  }

  it('matches the connection by its name and owner', () => {
    expect(providerIssueOf([rejected], shared)).toBe(rejected)
    expect(
      providerIssueOf([rejected], { ...shared, provider_owner: 'carol' })
    ).toBeUndefined()
  })

  it('reads a missing owner as the organization connection, which has none', () => {
    const org = { provider_name: 'openai', status: 'unreachable' as const }
    expect(providerIssueOf([org], { provider_name: 'openai' })).toBe(org)
  })

  it('finds none for a model that names no connection', () => {
    expect(providerIssueOf([rejected], { provider_owner: 'ana' })).toBe(
      undefined
    )
  })
})

describe('modelGroups', () => {
  it("groups the models by their id's provider, under its name", () => {
    const groups = modelGroups(
      [gpt, { ...gpt, id: 'org:openai/gpt-5-mini', name: '' }, mine],
      [],
      'carol',
      words
    )
    expect(groups).toEqual([
      {
        label: 'OpenAI',
        description: undefined,
        items: [
          { value: 'org:openai/gpt-5', label: 'GPT-5', disabled: false },
          {
            value: 'org:openai/gpt-5-mini',
            label: 'gpt-5-mini',
            disabled: false,
          },
        ],
      },
      {
        label: 'Local',
        description: undefined,
        items: [{ value: 'carol:local/qwen', label: 'Qwen', disabled: false }],
      },
    ])
  })

  it('names who shared models, and disables the ones a broken connection serves', () => {
    const [lab, openai] = modelGroups(
      [shared, gpt],
      [
        { provider_name: 'lab', provider_owner: 'ana', status: 'unauthorized' },
        {
          provider_name: 'openai',
          provider_owner: 'org',
          status: 'unreachable',
        },
      ],
      'carol',
      words
    )
    expect(lab).toMatchObject({
      description: 'Shared by ana · API key rejected',
      items: [{ disabled: true }],
    })
    expect(openai).toMatchObject({
      description: 'Endpoint unreachable',
      items: [{ disabled: true }],
    })
  })

  it('says which models their owner added by name', () => {
    const [local] = modelGroups(
      [
        mine,
        {
          ...mine,
          id: 'carol:local/Private-Model',
          name: 'Local (Private-Model)',
          manual: true,
        },
      ],
      [],
      'carol',
      words
    )
    expect(local?.items).toEqual([
      { value: 'carol:local/qwen', label: 'Qwen', disabled: false },
      {
        value: 'carol:local/Private-Model',
        label: 'Local (Private-Model)',
        description: 'Added by name',
        disabled: false,
      },
    ])
  })
})

describe('platformModelStatus', () => {
  it('says why the platform offers no model', () => {
    expect(
      platformModelStatus({ isLoading: true, error: undefined }, words)
    ).toBe('Loading models…')
    expect(platformModelStatus({ isLoading: true, error: 'down' }, words)).toBe(
      'Failed to load models'
    )
    expect(platformModelStatus({ isLoading: false, error: null }, words)).toBe(
      'No models available'
    )
  })
})

function wrapper({ children }: { children: ReactNode }) {
  return (
    <IntlProvider locale='en' messages={{ agents, agentTranscript }}>
      <SWRConfig
        value={{
          provider: () => new Map(),
          shouldRetryOnError: false,
          dedupingInterval: 0,
        }}
      >
        {children}
      </SWRConfig>
    </IntlProvider>
  )
}

type PickerOptions = Parameters<typeof useModelPicker>[1]

/** `agy` is what the machine's Antigravity route answers: its models, or not_found as a platform that predates it does. */
function renderPicker(
  over: Partial<PickerOptions> = {},
  agy: { id: string; name: string }[] | 'missing' = 'missing'
) {
  const fake = fakeApi((call: Call) =>
    call.query['account'] === 'signed-out'
      ? { status: 403, body: { code: 'agents_claude_sign_in_required' } }
      : call.path === antigravityModels && agy !== 'missing'
        ? { body: agy }
        : call.path === hostModels
          ? {
              body: [
                {
                  id: 'claude-code/sonnet',
                  name:
                    call.query['refresh'] === 'true' ? 'Sonnet 5' : 'Sonnet',
                },
              ],
            }
          : { status: 404, body: { code: 'not_found' } }
  )
  const api = createPwCodeApi(fake.client)
  const remember = vi.fn()
  const pickModel = vi.fn()
  const pickAllocation = vi.fn()
  const onAccounts = vi.fn()
  const refreshPlatform = vi.fn()
  const platform: PwCodePlatformModelList = {
    models: [gpt, shared],
    providerIssues: [],
    isLoading: false,
    error: undefined,
    refresh: refreshPlatform,
  }
  const model: BoundSetting = { value: gpt.id, onChange: pickModel }
  const allocation: BoundSetting = {
    value: 'research',
    onChange: pickAllocation,
  }
  const hook = renderHook(
    (props: Partial<PickerOptions>) =>
      useModelPicker(api, {
        machine,
        claudeReady: true,
        antigravityReady: true,
        canStart: true,
        account: undefined,
        open: false,
        model,
        allocation,
        platform,
        reader: 'carol',
        errorMessage: () => 'Claude is not signed in on this machine',
        remember,
        onAccounts,
        ...over,
        ...props,
      }),
    { wrapper, initialProps: {} }
  )
  return {
    ...fake,
    ...hook,
    remember,
    pickModel,
    pickAllocation,
    onAccounts,
    refreshPlatform,
  }
}

describe('useModelPicker inline /model choices', () => {
  it('shares model matches without opening the picker or completing another command', () => {
    const { result, calls } = renderPicker()
    const picker = result.current
    const commands = [{ name: 'model' }]
    const input = '/model org:openai/gpt'
    const completion = completeCommand(input, { commands, picker })
    expect(completion?.matches).toEqual(picker.completeCommand(input)?.matches)
    expect(completion?.accept('Enter')).toEqual({ kind: 'submit', text: input })
    expect(completion?.accept('Tab')).toEqual({
      kind: 'fill',
      text: `/model ${gpt.id} `,
    })
    expect(completeCommand(input, { commands: [], picker })).toBeUndefined()
    expect(picker.completeCommand('/effort h')).toBeUndefined()
    expect(calls).toHaveLength(0)
  })

  it('offers the platform immediately and adds Claude models on request, without picking one', async () => {
    const { result, calls, pickModel } = renderPicker()
    const complete = (input: string) => result.current.completeCommand(input)
    const claudeCalls = () => calls.filter(c => c.path === hostModels)
    expect(complete('/model ')?.submitTyped).toBe(true)
    expect(calls).toHaveLength(0)
    act(() => result.current.opened())
    expect(complete('/model ')).toMatchObject({
      loading: true,
      matches: [{ name: `model ${gpt.id}` }, { name: `model ${shared.id}` }],
    })
    await waitFor(() => expect(complete('/model ')?.loading).toBe(false))
    const sonnet = { name: 'model claude-code/sonnet', description: 'Sonnet' }
    expect(complete('/model ')?.matches).toHaveLength(3)
    expect(complete('/model SoN')).toEqual({
      matches: [sonnet],
      loading: false,
      submitTyped: false,
    })
    expect(complete('/model CODE/s')?.matches).toEqual([sonnet])
    expect(claudeCalls()).toHaveLength(1)
    expect(pickModel).not.toHaveBeenCalled()
  })

  it('filters by friendly name, prioritizes the typed ID and leaves the completed draft to Enter', () => {
    const mini = { ...gpt, id: `${gpt.id}-mini`, name: 'GPT-5 Mini' }
    const { result } = renderPicker({
      platform: {
        models: [mini, shared, gpt],
        providerIssues: [
          {
            provider_name: 'lab',
            provider_owner: 'ana',
            status: 'unreachable',
          },
        ],
        isLoading: false,
        error: undefined,
        refresh: vi.fn(),
      },
    })
    const complete = result.current.completeCommand
    expect(complete('/model ')?.matches).toHaveLength(2)
    const [match] = complete('/model  5 Mi')?.matches ?? []
    expect(match).toEqual({ name: `model ${mini.id}`, description: mini.name })
    const draft = `/${match?.name} `
    expect(complete(draft)).toBeUndefined()
    expect(slashAction(draft, { commands: [{ name: 'model' }] })).toEqual({
      kind: 'command',
      name: 'model',
      args: mini.id,
    })
    expect(complete(`/model ${gpt.id}`)).toMatchObject({
      matches: [{ name: `model ${gpt.id}` }, { name: `model ${mini.id}` }],
      submitTyped: true,
    })
    expect(complete('/model org:openai/gpt')?.submitTyped).toBe(true)
    expect(complete('/model not-in-the-list')).toMatchObject({
      matches: [],
      submitTyped: true,
    })
  })

  it('keeps Claude shorthand on Enter even before subscription models load', async () => {
    const { result } = renderPicker({
      model: { value: 'claude-code/opus', onChange: vi.fn() },
      platform: {
        models: [{ ...gpt, id: 'org:lab/sonnet-5', name: 'Sonnet 5' }],
        providerIssues: [],
        isLoading: false,
        error: undefined,
        refresh: vi.fn(),
      },
    })
    const complete = () => result.current.completeCommand('/model sonnet')
    expect(complete()?.submitTyped).toBe(true)
    act(() => result.current.opened())
    await waitFor(() => expect(complete()?.matches).toHaveLength(2))
    expect(complete()?.matches[0]?.name).toBe('model claude-code/sonnet')
    expect(complete()?.submitTyped).toBe(true)
  })

  it('keeps Antigravity shorthand on Enter and suggests its models once they load', async () => {
    const neon = { id: 'acp/antigravity/gemini-4-neon', name: 'Gemini Neon' }
    const lite = { ...gpt, id: 'org:lab/gemini-4-neon-lite', name: 'Neon Lite' }
    const { result } = renderPicker(
      {
        model: {
          value: 'acp/antigravity/gemini-4-carbon',
          onChange: vi.fn(),
        },
        platform: {
          models: [lite],
          providerIssues: [],
          isLoading: false,
          error: undefined,
          refresh: vi.fn(),
        },
      },
      [neon]
    )
    const complete = () =>
      result.current.completeCommand('/model gemini-4-neon')
    expect(complete()?.submitTyped).toBe(true)
    act(() => result.current.opened())
    await waitFor(() => expect(complete()?.matches).toHaveLength(2))
    expect(complete()?.matches[0]?.name).toBe(`model ${neon.id}`)
    expect(complete()?.submitTyped).toBe(true)
  })

  it('only suggests models without tool support in chat-only sessions', () => {
    const { result, rerender } = renderPicker({
      platform: {
        models: [{ ...gpt, tool_calling_mode: 'none' }],
        providerIssues: [],
        isLoading: false,
        error: undefined,
        refresh: vi.fn(),
      },
    })
    expect(result.current.completeCommand('/model gpt')?.matches).toEqual([])
    rerender({ toolsDisabled: true })
    expect(result.current.completeCommand('/model gpt')?.matches).toHaveLength(
      1
    )
  })

  it('leaves bare commands, prose, multiline input and disabled settings alone', () => {
    const { result, rerender } = renderPicker()
    for (const input of ['/model', '/models ', 'try /model a', '/model a\nb']) {
      expect(result.current.completeCommand(input)).toBeUndefined()
    }
    rerender({ model: { value: gpt.id, onChange: vi.fn(), disabled: true } })
    expect(result.current.completeCommand('/model ')).toBeUndefined()
  })
})

describe('useModelPicker', () => {
  it("offers the platform's models, the machine's Claude ones with its accounts, then a refresh", async () => {
    const { result } = renderPicker({ open: true })
    await waitFor(() =>
      expect(result.current.entries).toEqual([
        {
          label: 'OpenAI',
          description: undefined,
          items: [{ value: gpt.id, label: 'GPT-5', disabled: false }],
        },
        {
          label: 'Lab',
          description: 'Shared by ana',
          items: [{ value: shared.id, label: 'Llama', disabled: false }],
        },
        {
          label: 'Claude subscription',
          description: undefined,
          items: [
            { value: 'claude-code/sonnet', label: 'Sonnet' },
            { value: 'claude-code-accounts', label: 'Claude Code accounts' },
          ],
        },
        { value: 'refresh', label: 'Refresh models' },
      ])
    )
    expect(result.current.label).toBe('GPT-5')
  })

  it('says why the platform offers none, and while the Claude list loads', async () => {
    const { result } = renderPicker({
      open: true,
      platform: {
        models: [],
        providerIssues: [],
        isLoading: true,
        error: undefined,
        refresh: () => {},
      },
    })
    expect(result.current.entries[0]).toEqual({
      label: 'Platform models',
      description: 'Loading models…',
      items: [],
    })
    expect(result.current.entries[1]).toMatchObject({
      label: 'Claude subscription',
      description: 'Loading Claude models…',
    })
    await waitFor(() =>
      expect(result.current.entries[1]).toMatchObject({
        description: undefined,
      })
    )
  })

  it("says why the Claude list is missing in the reader's words, keeping the accounts", async () => {
    const errorMessage = vi.fn(() => 'Claude is not signed in on this machine')
    const { result } = renderPicker({
      open: true,
      account: 'signed-out',
      errorMessage,
    })
    await waitFor(() =>
      expect(result.current.entries[2]).toEqual({
        label: 'Claude subscription',
        description: 'Claude is not signed in on this machine',
        items: [
          { value: 'claude-code-accounts', label: 'Claude Code accounts' },
        ],
      })
    )
    expect(errorMessage).toHaveBeenLastCalledWith({
      code: 'agents_claude_sign_in_required',
    })
  })

  it('leaves out the Claude models where Claude Code cannot run', () => {
    const { result, calls } = renderPicker({ claudeReady: false, open: true })
    const claudeCalls = () => calls.filter(c => c.path === hostModels)
    expect(result.current.entries.map(e => e.label)).toEqual([
      'OpenAI',
      'Lab',
      'Refresh models',
    ])
    expect(claudeCalls()).toEqual([])
  })

  it('remembers a model picked with the allocation it bills, then picks it', () => {
    const { result, remember, pickModel } = renderPicker()
    act(() => result.current.pick(shared.id))
    expect(remember).toHaveBeenCalledExactlyOnceWith(shared.id, 'research')
    expect(pickModel).toHaveBeenCalledExactlyOnceWith(shared.id)
  })

  it('opens the accounts rather than picking a model', () => {
    const { result, remember, pickModel, onAccounts } = renderPicker()
    act(() => result.current.pick('claude-code-accounts'))
    expect(onAccounts).toHaveBeenCalledOnce()
    expect(remember).not.toHaveBeenCalled()
    expect(pickModel).not.toHaveBeenCalled()
  })

  it('reads both lists again on refresh, the Claude one from the machine', async () => {
    const { result, refreshPlatform, calls, pickModel } = renderPicker({
      open: true,
    })
    const claudeCalls = () => calls.filter(c => c.path === hostModels)
    await waitFor(() => expect(claudeCalls()).toHaveLength(1))
    act(() => result.current.pick('refresh'))
    expect(refreshPlatform).toHaveBeenCalledOnce()
    expect(pickModel).not.toHaveBeenCalled()
    await waitFor(() =>
      expect(result.current.entries[2]).toMatchObject({
        items: [{ label: 'Sonnet 5' }, {}],
      })
    )
    expect(claudeCalls().map(c => c.query['refresh'])).toEqual([
      'false',
      'true',
    ])
  })

  it("offers the machine's Antigravity models in a group of their own", async () => {
    const neon = { id: 'acp/antigravity/gemini-4-neon', name: 'Gemini Neon' }
    const { result, pickModel, remember } = renderPicker({ open: true }, [neon])
    await waitFor(() =>
      expect(result.current.entries).toContainEqual({
        label: 'Antigravity (Google AI plan)',
        items: [{ value: neon.id, label: 'Gemini Neon' }],
      })
    )
    act(() => result.current.pick(neon.id))
    expect(remember).toHaveBeenCalledExactlyOnceWith(neon.id, 'research')
    expect(pickModel).toHaveBeenCalledExactlyOnceWith(neon.id)
  })

  it('keeps the Antigravity models while a refresh reads them again', async () => {
    const neon = { id: 'acp/antigravity/gemini-4-neon', name: 'Gemini Neon' }
    const { result, calls } = renderPicker({ open: true }, [neon])
    const group = () =>
      result.current.entries.find(
        e => e.label === 'Antigravity (Google AI plan)'
      )
    await waitFor(() => expect(group()).toBeDefined())
    act(() => result.current.pick('refresh'))
    expect(group()).toMatchObject({
      description: 'Loading Antigravity models…',
      items: [{ value: neon.id }],
    })
    await waitFor(() =>
      expect(
        calls.filter(
          c => c.path === antigravityModels && c.query['refresh'] === 'true'
        )
      ).toHaveLength(1)
    )
    await waitFor(() => expect(group()?.description).toBeUndefined())
  })

  it('leaves out the Antigravity group, reading none, where Antigravity cannot run', async () => {
    const neon = { id: 'acp/antigravity/gemini-4-neon', name: 'Gemini Neon' }
    const { result, calls } = renderPicker(
      { antigravityReady: false, open: true },
      [neon]
    )
    await waitFor(() =>
      expect(result.current.entries[2]).toMatchObject({
        items: [{ label: 'Sonnet' }, {}],
      })
    )
    expect(result.current.entries.map(e => e.label)).toEqual([
      'OpenAI',
      'Lab',
      'Claude subscription',
      'Refresh models',
    ])
    expect(calls.filter(c => c.path === antigravityModels)).toEqual([])
  })

  it('leaves out the Antigravity group where the machine lists none', async () => {
    const { result, calls } = renderPicker({ open: true }, [])
    await waitFor(() =>
      expect(calls.some(c => c.path === antigravityModels)).toBe(true)
    )
    expect(
      result.current.entries.some(
        e => e.label === 'Antigravity (Google AI plan)'
      )
    ).toBe(false)
  })

  it('shows no allocation for an Antigravity model, which bills none', () => {
    const { result } = renderPicker({
      canStart: false,
      model: { value: 'acp/antigravity/gemini-4-neon', onChange: () => {} },
    })
    expect(result.current.allocation).toBeNull()
  })

  it('remembers an allocation picked with its model, then picks it', () => {
    const { result, remember, pickAllocation } = renderPicker()
    act(() => result.current.allocation?.onChange('misc'))
    expect(remember).toHaveBeenCalledExactlyOnceWith(gpt.id, 'misc')
    expect(pickAllocation).toHaveBeenCalledExactlyOnceWith('misc')
    expect(result.current.allocation).toMatchObject({ value: 'research' })
  })

  it('shows no allocation for a Claude model, which bills none', () => {
    const { result } = renderPicker({
      canStart: false,
      model: { value: 'claude-code/sonnet', onChange: () => {} },
    })
    expect(result.current.allocation).toBeNull()
  })

  it("shows no allocation for the reader's own or a shared provider's model, which bills none", () => {
    for (const value of ['josh:local/qwen', 'ana:lab/llama']) {
      const { result } = renderPicker({
        model: { value, onChange: () => {} },
      })
      expect(result.current.allocation).toBeNull()
    }
  })

  it('names the model as the session does, else as its list does, else asks for one', async () => {
    expect(
      renderPicker({ names: { [gpt.id]: 'GPT-5 (session)' } }).result.current
        .label
    ).toBe('GPT-5 (session)')
    expect(
      renderPicker({ model: { value: 'org:gone/model', onChange: () => {} } })
        .result.current.label
    ).toBe('model')
    expect(
      renderPicker({ model: { value: undefined, onChange: () => {} } }).result
        .current.label
    ).toBe('Select a model')
  })

  it('names Claude Code’s default, which the Claude list leaves out', () => {
    expect(
      renderPicker({
        model: { value: 'claude-code/default', onChange: () => {} },
      }).result.current.label
    ).toBe('Default (recommended)')
  })
})
