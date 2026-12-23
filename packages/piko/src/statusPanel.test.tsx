// @vitest-environment jsdom
import { HIDDEN_MARK } from '@parallelworks/ui/ai/headless'
import { act, renderHook, waitFor } from '@testing-library/react'
import { DateTime } from 'luxon'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import { intlWrapper } from '../test/sessionHost'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import en from './locales/en'
import type { PwCodePanelTab } from './panels'
import { type PwCodeStatusSection, useStatusPanel } from './statusPanel'

const commandsPath = '/api/code/machines/m1/sessions/s1/commands'

type Sent = { name: string; args?: string }

/** Each command prints its name and arguments. */
function printed(call: Call): Reply {
  const { name, args } = call.body as Sent
  return { body: { output: [name, args].filter(Boolean).join(' ') } }
}

function renderStatus(
  reply: (call: Call) => Reply | Promise<Reply> = printed,
  initial: { open: boolean; tab: PwCodePanelTab | undefined } = {
    open: true,
    tab: undefined,
  }
) {
  const fake = fakeApi(reply)
  const api = createPwCodeApi(fake.client)
  const Host = intlWrapper()
  let instance = 0
  const hook = renderHook(
    props => useStatusPanel(api, { machine: 'm1', sessionId: 's1', ...props }),
    {
      initialProps: initial,
      // SWR's own dedupe window, which the shared wrapper turns off.
      wrapper: ({ children }: { children: ReactNode }) => (
        <Host>
          <SWRConfig key={instance} value={{ dedupingInterval: 2_000 }}>
            {children}
          </SWRConfig>
        </Host>
      ),
    }
  )
  const sent = () =>
    fake.calls
      .filter(c => c.path === commandsPath)
      .map(c => c.body as Sent)
      .map(({ name, args }) => [name, args ?? ''].join(' ').trim())
  const remount = () => {
    instance++
    hook.rerender(initial)
  }
  return { ...fake, ...hook, sent, remount }
}

const outputs = (panel: ReturnType<typeof useStatusPanel>) =>
  panel.blocks?.map(b => (b.kind === 'text' ? b.output : b.kind))

const rows = (section: PwCodeStatusSection | undefined) =>
  section?.items.map(i => [i.label, i.value])

/** The sections the tab's commands answered with, in order. */
const sections = (panel: ReturnType<typeof useStatusPanel>) =>
  panel.blocks?.flatMap(b => (b.kind === 'sections' ? b.sections : [])) ?? []

describe('useStatusPanel', () => {
  it('runs /status once the panel opens, on Status unless a command named another tab', async () => {
    const { result, rerender, sent } = renderStatus(printed, {
      open: false,
      tab: undefined,
    })
    expect(sent()).toEqual([])
    expect(result.current.blocks).toBeNull()

    rerender({ open: true, tab: undefined })
    await waitFor(() => expect(outputs(result.current)).toEqual(['status']))
    expect(result.current.blocks?.[0]).toEqual({
      command: 'status',
      kind: 'text',
      output: 'status',
      note: null,
    })
    expect(sent()).toEqual(['status'])
    expect(result.current.tab).toBe('status')
    expect(result.current.title).toBe(en.agents.statusPanel.title)
    expect(result.current.tabs.map(t => [t.value, t.label])).toEqual([
      ['status', 'Status'],
      ['usage', 'Usage'],
    ])
  })

  it('shows /cost then /usage on Usage, and asks again each time a tab shows', async () => {
    const { result, rerender, sent } = renderStatus(printed, {
      open: true,
      tab: 'usage',
    })
    await waitFor(() =>
      expect(outputs(result.current)).toEqual(['cost', 'usage'])
    )
    expect(sent().sort()).toEqual(['cost', 'usage'])

    rerender({ open: true, tab: 'status' })
    await waitFor(() => expect(outputs(result.current)).toEqual(['status']))
    rerender({ open: true, tab: 'usage' })
    await waitFor(() => expect(sent()).toHaveLength(5))
    expect(sent().slice(3).sort()).toEqual(['cost', 'usage'])
  })

  it.each([
    ['status', undefined, ['status']],
    ['usage', 'usage', ['cost', 'usage refresh']],
  ] as const)(
    'a refresh on %s asks its commands again, /usage reading usage anew',
    async (_, tab, refreshed) => {
      const { result, sent } = renderStatus(printed, { open: true, tab })
      await waitFor(() => expect(result.current.blocks).not.toBeNull())
      const asked = sent().length

      await act(() => result.current.refresh())
      expect(sent().slice(asked).sort()).toEqual(refreshed)
      expect(outputs(result.current)).toEqual(refreshed)
    }
  )

  it.each([
    [
      'refuses',
      (): Reply => ({
        status: 403,
        body: { error: true, code: 'forbidden', message: 'no' },
      }),
      { code: 'forbidden' },
    ],
    [
      'responds with no error body',
      (): Reply => ({ status: 502 }),
      new Error('HTTP 502'),
    ],
    [
      'cannot be reached',
      (): Reply => {
        throw new TypeError('Failed to fetch')
      },
      new TypeError('Failed to fetch'),
    ],
  ])(
    'a command whose machine %s shows why in its place, and the tab still shows the other',
    async (_, usage, why) => {
      const { result } = renderStatus(
        call =>
          (call.body as Sent).name === 'usage' ? usage() : printed(call),
        { open: true, tab: 'usage' }
      )
      await waitFor(() => expect(result.current.blocks).not.toBeNull())
      const [cost, failed] = result.current.blocks ?? []
      expect(cost).toMatchObject({
        command: 'cost',
        kind: 'text',
        output: 'cost',
      })
      expect(failed).toMatchObject({ command: 'usage', kind: 'error' })
      expect(failed?.kind === 'error' && failed.error).toMatchObject(why)
    }
  )

  it("lays /status out as the session, its model and its activity, in the reader's words", async () => {
    const report: Schemas['StatusReport'] = {
      version: 'development',
      name: 'forecast review',
      session: '20261202-124317-483e1c1b',
      transcript: '/state/20261202-124317-483e1c1b.jsonl',
      workspace: '/repo/forecast-service',
      platform: 'activate.example.com',
      remoteControl: true,
      model: 'openai/gpt-5',
      effort: 'high',
      effortApplied: 'medium',
      permissionMode: 'read-only',
      mcpServers: { connected: 2, failed: 1 },
      sandbox: { state: 'off', off: 'mode', mode: 'read-only' },
      messages: 18,
      usage: {
        inputTokens: 12_400,
        outputTokens: 3_100,
        turns: 6,
        contextTokens: 41_000,
        contextLimit: 128_000,
        incomplete: true,
      },
      backgroundCommands: 1,
    }
    const { result } = renderStatus(() => ({
      body: {
        output: 'Version: development',
        shellSandboxDefault: 'off by default in read-only mode',
        status: report,
      },
    }))
    await waitFor(() => expect(outputs(result.current)).toEqual(['sections']))
    const [session, model, activity] = sections(result.current)
    expect(sections(result.current).map(s => s.title)).toEqual([
      'Session',
      'Model',
      'Activity',
    ])
    expect(rows(session)).toEqual([
      ['Name', 'forecast review'],
      ['Session', '20261202-124317-483e1c1b'],
      ['Working directory', '/repo/forecast-service'],
      ['Transcript', '/state/20261202-124317-483e1c1b.jsonl'],
      ['Platform', 'activate.example.com'],
      ['Remote control', 'On'],
      ['Version', 'development'],
    ])
    expect(session?.items[1]).toMatchObject({
      mono: true,
      copy: '20261202-124317-483e1c1b',
    })
    expect(rows(model)).toEqual([
      ['Model', 'openai/gpt-5'],
      ['Effort', 'high, run as medium'],
      ['Permissions', 'Read only'],
      ['Shell sandbox', 'Off by default in Read only mode'],
      ['MCP servers', '2 connected · 1 failed'],
    ])
    expect(model?.items.at(-1)?.warning).toBe(true)
    expect(rows(activity)).toEqual([
      ['Context', '41K of 128K'],
      ['Messages', '18'],
      ['Tokens', '12.4K in · 3.1K out'],
      ['Background commands', '1'],
    ])
    expect(activity?.items[0]?.used).toBeCloseTo(32.03, 1)
    expect(activity?.notes).toEqual([en.agents.statusPanel.incomplete])
  })

  it('marks a hidden character in what the session reports where it is, and copies a path as it is', async () => {
    const rlo = String.fromCodePoint(0x202e)
    const report: Schemas['StatusReport'] = {
      version: 'development',
      name: `review${rlo}`,
      session: 's1',
      workspace: `/repo${rlo}`,
      remoteControl: false,
      model: `openai/gpt${rlo}`,
      permissionMode: 'read-only',
      mcpServers: {},
      sandbox: { state: 'unavailable', reason: `no${rlo} bwrap` },
      messages: 0,
      usage: { inputTokens: 0, outputTokens: 0, turns: 0, contextTokens: 0 },
      backgroundCommands: 0,
    }
    const { result } = renderStatus(() => ({
      body: { output: 'Version: development', status: report },
    }))
    await waitFor(() => expect(outputs(result.current)).toEqual(['sections']))
    const [session, model] = sections(result.current)
    const shown = (s: PwCodeStatusSection | undefined, id: string) =>
      s?.items.find(i => i.id === id)
    expect(shown(session, 'name')?.value).toBe(`review${HIDDEN_MARK}`)
    expect(shown(session, 'workspace')).toMatchObject({
      value: `/repo${HIDDEN_MARK}`,
      copy: `/repo${rlo}`,
    })
    expect(shown(model, 'model')?.value).toBe(`openai/gpt${HIDDEN_MARK}`)
    expect(shown(model, 'sandbox')?.detail?.text).toContain(
      `no${HIDDEN_MARK} bwrap`
    )
  })

  it("marks a hidden character in a provider's names where it is", async () => {
    const rlo = String.fromCodePoint(0x202e)
    const { result } = renderStatus(
      call =>
        (call.body as Sent).name === 'usage'
          ? {
              body: {
                output: 'usage',
                usage: {
                  provider: `acme${rlo}`,
                  plan: `pro${rlo}`,
                  limits: [
                    {
                      id: 'a',
                      name: `tokens${rlo}`,
                      used: 5,
                      limit: 10,
                      unit: `tok${rlo}`,
                    },
                  ],
                },
              },
            }
          : printed(call),
      { open: true, tab: 'usage' }
    )
    await waitFor(() => expect(sections(result.current)).toHaveLength(1))
    expect(rows(sections(result.current)[0])).toEqual([
      ['Provider', `acme${HIDDEN_MARK}`],
      ['Plan', `pro${HIDDEN_MARK}`],
      [`tokens${HIDDEN_MARK}`, `5 of 10 tok${HIDDEN_MARK}`],
    ])
  })

  it('marks a hidden character in what an older pw printed where it is', async () => {
    const rlo = String.fromCodePoint(0x202e)
    const { result } = renderStatus(() => ({
      body: { output: `ok${rlo}`, note: `see${rlo}` },
    }))
    await waitFor(() => expect(result.current.blocks).not.toBeNull())
    expect(result.current.blocks?.[0]).toMatchObject({
      output: `ok${HIDDEN_MARK}`,
      note: `see${HIDDEN_MARK}`,
    })
  })

  it('keeps showing the tab it closed on while it slides away', async () => {
    const { result, rerender } = renderStatus(printed, {
      open: true,
      tab: 'usage',
    })
    await waitFor(() => expect(result.current.blocks).not.toBeNull())
    rerender({ open: false, tab: undefined })
    expect(result.current.tab).toBe('usage')
  })

  it("lays /cost and /usage out with each limit's meter and when it resets", async () => {
    const fetchedAt = '2026-12-02T10:00:00Z'
    const { result } = renderStatus(
      call =>
        (call.body as Sent).name === 'cost'
          ? {
              body: {
                output: 'Token Usage:',
                cost: {
                  inputTokens: 12_400,
                  cachedTokens: 8_000,
                  outputTokens: 3_100,
                  turns: 6,
                  contextTokens: 0,
                  cost: 0.0421,
                  incomplete: true,
                  time: {
                    aiMs: 125_000,
                    toolsMs: 60_000,
                    waitingMs: 15_000,
                    slowestTools: [
                      { name: 'Bash', durationMs: 45_000, calls: 3 },
                      { name: 'GrepSearch', durationMs: 15_000, calls: 1 },
                    ],
                    incomplete: true,
                  },
                },
              },
            }
          : {
              body: {
                output: 'Provider usage',
                cached: true,
                usage: {
                  account: 'default',
                  plan: 'Max',
                  fetchedAt,
                  limits: [
                    {
                      id: 'claude_session_0',
                      windowMinutes: 300,
                      usedPercent: 42,
                      resetsAt: DateTime.now().plus({ hours: 2 }).toISO(),
                    },
                    {
                      id: 'claude_weekly_scoped_1',
                      kind: 'weekly_scoped',
                      windowMinutes: 10_080,
                      model: 'Fable',
                      usedPercent: 12,
                    },
                    { id: 'extra_usage', kind: 'extra_usage', usedPercent: 25 },
                    {
                      id: 'monthly',
                      windowMinutes: 43_200,
                      used: 123,
                      limit: 1_000,
                      unit: 'credits',
                    },
                    { id: 'burst', windowMinutes: 90, remaining: 5 },
                  ],
                },
              },
            },
      { open: true, tab: 'usage' }
    )
    await waitFor(() =>
      expect(outputs(result.current)).toEqual(['sections', 'sections'])
    )
    const [cost, time, claude] = sections(result.current)
    expect(cost?.title).toBe('This session')
    expect(rows(cost)).toEqual([
      ['Input', '12.4K (8K from the prompt cache)'],
      ['Output', '3.1K'],
      ['Turns', '6'],
      ['Estimated cost', '$0.0421'],
    ])
    expect(cost?.notes).toEqual([en.agents.statusPanel.incomplete])
    expect(time?.title).toBe('Time')
    expect(rows(time)).toEqual([
      ['AI', '2m 5s (63%)'],
      ['Tools', '1m 0s (30%)'],
      ['Waiting for you', '15s (8%)'],
      ['Slowest tools', 'Bash 45s (3 calls) · GrepSearch 15s (1 call)'],
    ])
    expect(time?.notes).toEqual([en.agents.statusPanel.timeIncomplete])
    expect(claude?.title).toBe('Claude Code subscription')
    expect(rows(claude)).toEqual([
      ['Account', 'default'],
      ['Plan', 'Max'],
      ['5-hour limit', '42%'],
      ['Weekly scoped limit · Fable', '12%'],
      ['Extra usage', '25%'],
      ['30-day limit', '123 of 1,000 credits'],
      ['90-minute limit', '5 left'],
    ])
    expect(claude?.items.map(i => i.used)).toEqual([
      null,
      null,
      42,
      12,
      25,
      12.3,
      null,
    ])
    expect(claude?.items[2]?.detail?.text).toMatch(/^Resets in 2/)
    expect(claude?.items.slice(2).map(i => i.id)).toEqual([
      'limit-claude_session_0',
      'limit-claude_weekly_scoped_1',
      'limit-extra_usage',
      'limit-monthly',
      'limit-burst',
    ])
    expect(result.current.updatedAt).toBe(fetchedAt)
  })

  it.each([
    [
      'a provider that reports no usage',
      { limits: [] },
      'Provider limits',
      [['Limits', "This model's provider doesn't report usage."]],
    ],
    [
      'a provider that reports none for now',
      { provider: 'openai', limits: [] },
      'Provider limits',
      [
        ['Provider', 'openai'],
        ['Limits', 'No limits reported.'],
      ],
    ],
    [
      'a Claude Code account with no limits reported yet',
      { account: 'default', limits: [] },
      'Claude Code subscription',
      [
        ['Account', 'default'],
        ['Limits', "Claude Code hasn't reported limits for this account yet."],
      ],
    ],
  ] as const)('says so for %s', async (_, usage, title, items) => {
    const { result } = renderStatus(
      call =>
        (call.body as Sent).name === 'usage'
          ? { body: { output: '', usage } }
          : printed(call),
      { open: true, tab: 'usage' }
    )
    await waitFor(() =>
      expect(outputs(result.current)).toEqual(['cost', 'sections'])
    )
    const [section] = sections(result.current)
    expect(section?.title).toBe(title)
    expect(rows(section)).toEqual(items)
  })

  it("tells apart limits that share a window by the provider's own names", async () => {
    const { result } = renderStatus(
      call =>
        (call.body as Sent).name === 'usage'
          ? {
              body: {
                output: '',
                usage: {
                  provider: 'openai',
                  limits: [
                    {
                      id: 'requests',
                      name: 'Requests per minute',
                      windowMinutes: 1,
                      usedPercent: 10,
                    },
                    {
                      id: 'tokens',
                      name: 'Tokens per minute',
                      windowMinutes: 1,
                      usedPercent: 30,
                    },
                    {
                      id: 'weekly',
                      name: 'Weekly',
                      windowMinutes: 10_080,
                      usedPercent: 5,
                    },
                  ],
                },
              },
            }
          : printed(call),
      { open: true, tab: 'usage' }
    )
    await waitFor(() =>
      expect(outputs(result.current)).toEqual(['cost', 'sections'])
    )
    expect(rows(sections(result.current)[0])?.slice(1)).toEqual([
      ['1-minute limit · Requests per minute', '10%'],
      ['1-minute limit · Tokens per minute', '30%'],
      ['Weekly limit', '5%'],
    ])
  })

  it.each([
    [
      'on',
      { state: 'on', method: 'seatbelt', network: 'none', sockets: true },
      'On · macOS Seatbelt',
      false,
      /the agent's state is hidden except for permitted reads\. IP network blocked\. Selected Unix sockets allowed\.$/,
    ],
    [
      'on with Landlock',
      { state: 'on', method: 'landlock' },
      'On · Landlock',
      false,
      /the agent's state isn't hidden/,
    ],
    [
      'off in bypass-permissions mode',
      { state: 'off', off: 'bypass' },
      'Off in bypass-permissions mode',
      false,
      null,
    ],
    [
      'unavailable',
      { state: 'unavailable', reason: 'no usable backend' },
      'Unavailable',
      true,
      /without the OS sandbox: no usable backend$/,
    ],
    [
      'blocked',
      { state: 'blocked', reason: 'full sandbox protection is required' },
      'Blocked',
      true,
      /^full sandbox protection is required$/,
    ],
  ] as const)(
    'words the shell sandbox when it is %s',
    async (_, sandbox, value, warning, detail) => {
      const { result } = renderStatus(() => ({
        body: {
          output: '',
          status: {
            version: 'development',
            workspace: '/repo',
            remoteControl: false,
            model: 'openai/gpt-5',
            permissionMode: 'auto',
            mcpServers: {},
            sandbox,
            messages: 0,
            usage: {
              inputTokens: 0,
              outputTokens: 0,
              turns: 0,
              contextTokens: 0,
            },
          },
        },
      }))
      await waitFor(() => expect(outputs(result.current)).toEqual(['sections']))
      const row = sections(result.current)[1]?.items.find(
        i => i.id === 'sandbox'
      )
      expect(row).toMatchObject({ label: 'Shell sandbox', value, warning })
      if (detail) {
        expect(row?.detail?.text).toMatch(detail)
      } else {
        expect(row?.detail).toBeNull()
      }
    }
  )

  describe('keeping usage current', () => {
    beforeEach(() => {
      vi.useFakeTimers({
        shouldAdvanceTime: true,
        toFake: ['setTimeout', 'clearTimeout'],
      })
    })
    afterEach(() => {
      vi.useRealTimers()
    })

    const at = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))

    it('counts down uncached limits without rereading or changing their observation time', async () => {
      vi.useFakeTimers()
      vi.setSystemTime(DateTime.fromISO('2026-12-02T10:00:00Z').toMillis())
      const fetchedAt = '2026-12-02T09:23:00Z'
      const { result, sent } = renderStatus(
        call =>
          (call.body as Sent).name === 'usage'
            ? {
                body: {
                  output: '',
                  usage: {
                    provider: 'example',
                    fetchedAt,
                    limits: [{ id: 'a', resetsAt: '2026-12-02T10:02:00Z' }],
                  },
                },
              }
            : printed(call),
        { open: true, tab: 'usage' }
      )
      const detail = () => sections(result.current)[0]?.items.at(-1)?.detail
      await at(0)
      const first = detail()
      expect(first?.text).toBe('Resets in 2m')
      await at(60_000)
      expect(detail()).toEqual({ ...first, text: 'Resets in 1m' })
      await at(120_000)
      expect(detail()?.text).toBe('Resets in 0m')
      expect(result.current.updatedAt).toBe(fetchedAt)
      expect(sent().sort()).toEqual(['cost', 'usage'])
    })

    it('continues the shared backoff after remounting during a read', async () => {
      vi.useFakeTimers()
      const pending = Promise.withResolvers<Reply>()
      const refreshing = {
        body: { output: 'Claude', cached: true, refreshing: true },
      }
      let reads = 0
      const { result, remount } = renderStatus(
        call => {
          if ((call.body as Sent).name !== 'usage') {
            return printed(call)
          }
          return ++reads === 3 ? pending.promise : refreshing
        },
        { open: true, tab: 'usage' }
      )
      await at(0)
      await at(1_000)
      await at(2_000)
      expect(reads).toBe(3)
      remount()
      await act(async () => pending.resolve(refreshing))
      expect(result.current.refreshing).toBe(true)
      for (const delay of [4_000, 8_000, 8_000]) {
        const before = reads
        await at(delay - 1)
        expect(reads).toBe(before)
        await at(1)
        expect(reads).toBe(before + 1)
      }
    })

    it('polls from a manual refresh even if a superseded request finishes later', async () => {
      vi.useFakeTimers()
      const pending = Promise.withResolvers<Reply>()
      let reads = 0
      const { result } = renderStatus(
        call => {
          if ((call.body as Sent).name !== 'usage') {
            return printed(call)
          }
          return ++reads === 1
            ? pending.promise
            : { body: { output: 'Claude', cached: true } }
        },
        { open: true, tab: 'usage' }
      )
      await at(0)
      expect(reads).toBe(1)
      await act(() => result.current.refresh())
      await act(async () => pending.resolve({ body: { output: 'old' } }))
      expect(outputs(result.current)).toEqual(['cost', 'Claude'])
      await at(59_999)
      expect(reads).toBe(2)
      await at(1)
      expect(reads).toBe(3)
    })

    it('asks again while the machine reads usage again, backing off, then every minute', async () => {
      let reads = 0
      const usage = (): Schemas['AgentCommandOutput'] =>
        ++reads <= 3
          ? { output: 'Claude (refreshing)', cached: true, refreshing: true }
          : { output: 'Claude', cached: true }
      const { result, sent } = renderStatus(
        call =>
          (call.body as Sent).name === 'usage'
            ? { body: usage() }
            : printed(call),
        { open: true, tab: 'usage' }
      )
      const usageReads = () => sent().filter(s => s === 'usage').length
      await waitFor(() => expect(result.current.refreshing).toBe(true))

      await at(500)
      expect(usageReads()).toBe(1)
      await at(1_000)
      expect(usageReads()).toBe(2)
      await at(2_000)
      expect(usageReads()).toBe(3)
      await at(4_000)
      expect(usageReads()).toBe(4)
      expect(result.current.refreshing).toBe(false)
      expect(outputs(result.current)).toEqual(['cost', 'Claude'])

      await at(50_000)
      expect(usageReads()).toBe(4)
      await at(10_000)
      expect(usageReads()).toBe(5)
    })

    it('keeps its minute while the page around it renders again', async () => {
      const { result, rerender, sent } = renderStatus(
        call =>
          (call.body as Sent).name === 'usage'
            ? { body: { output: 'Claude', cached: true } }
            : printed(call),
        { open: true, tab: 'usage' }
      )
      const usageReads = () => sent().filter(s => s === 'usage').length
      await waitFor(() => expect(result.current.blocks).not.toBeNull())

      await at(40_000)
      rerender({ open: true, tab: 'usage' })
      await at(20_000)
      expect(usageReads()).toBe(2)
    })

    it('keeps asking on a tab picked while the one left was still asking', async () => {
      let answerStatus: (reply: Reply) => void = () => undefined
      const { result, rerender, sent } = renderStatus(
        call => {
          const { name } = call.body as Sent
          if (name === 'status') {
            return new Promise<Reply>(resolve => {
              answerStatus = resolve
            })
          }
          return name === 'usage'
            ? { body: { output: 'Claude', cached: true } }
            : printed(call)
        },
        { open: true, tab: undefined }
      )
      const usageReads = () => sent().filter(s => s === 'usage').length
      await waitFor(() => expect(sent()).toEqual(['status']))

      rerender({ open: true, tab: 'usage' })
      await waitFor(() =>
        expect(outputs(result.current)).toEqual(['cost', 'Claude'])
      )
      await act(async () => answerStatus({ body: { output: 'status' } }))
      await at(60_000)
      expect(usageReads()).toBe(2)
    })

    it('asks a failed command again a minute later, showing why until it answers', async () => {
      let reads = 0
      const { result, sent } = renderStatus(
        call =>
          (call.body as Sent).name === 'usage' && ++reads === 2
            ? { status: 502, body: { error: true, code: 'bad_gateway' } }
            : {
                body: {
                  output: (call.body as Sent).name,
                  cached: (call.body as Sent).name === 'usage',
                },
              },
        { open: true, tab: 'usage' }
      )
      const usageReads = () => sent().filter(s => s === 'usage').length
      await waitFor(() =>
        expect(outputs(result.current)).toEqual(['cost', 'usage'])
      )

      await at(60_000)
      expect(usageReads()).toBe(2)
      expect(result.current.blocks?.[1]).toMatchObject({
        kind: 'error',
        error: { code: 'bad_gateway' },
      })
      await at(60_000)
      expect(usageReads()).toBe(3)
      expect(outputs(result.current)).toEqual(['cost', 'usage'])
    })

    it('never asks again for an answer the machine keeps no cache of, nor once the panel closes', async () => {
      const cached = renderStatus(
        call =>
          (call.body as Sent).name === 'usage'
            ? { body: { output: 'Claude', cached: true } }
            : printed(call),
        { open: true, tab: 'usage' }
      )
      const plain = renderStatus(printed, { open: true, tab: 'usage' })
      await waitFor(() => expect(cached.result.current.blocks).not.toBeNull())
      await waitFor(() => expect(plain.result.current.blocks).not.toBeNull())

      cached.rerender({ open: false, tab: 'usage' })
      await at(180_000)
      expect(cached.sent()).toHaveLength(2)
      expect(plain.sent()).toHaveLength(2)
    })
  })
})
