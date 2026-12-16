// @vitest-environment jsdom
import { HIDDEN_MARK } from '@parallelworks/ui/ai/headless'
import { act, renderHook, waitFor } from '@testing-library/react'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import { feed } from '../test/feed'
import { intlWrapper } from '../test/sessionHost'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import en from './locales/en'
import { useMcpPanel } from './mcp'
import { createPwCodeMcpApi } from './mcpApi'

const serversPath = '/api/code/machines/m1/sessions/s1/mcp'
const words = en.agents.mcp

const listing: Schemas['AgentMCPServer'][] = [
  {
    name: 'docs',
    disabled: true,
    transport: 'http',
  },
  {
    name: 'github',
    connected: true,
    transport: 'stdio',
    tools: [
      { name: 'create_issue', description: 'Opens an issue' },
      { name: 'list_pulls' },
    ],
    prompts: [{ name: 'review', description: 'Reviews a pull request' }],
  },
  {
    name: 'jira',
    connecting: true,
    transport: 'http',
  },
  {
    name: 'sentry',
    transport: 'http',
    err: 'connect sentry: initialize: Post "https://mcp.sentry.dev/mcp": dial tcp: connection refused',
  },
]

function renderMcp(
  action: (call: Call) => Reply | Promise<Reply> = () => ({ body: {} }),
  initial: { open: boolean } = { open: true },
  read: () => Reply = () => ({ body: listing })
) {
  const fake = fakeApi(call =>
    call.path === serversPath ? read() : action(call)
  )
  const api = createPwCodeMcpApi(createPwCodeApi(fake.client))
  const events = feed()
  const hook = renderHook(
    props =>
      useMcpPanel(api, {
        machine: 'm1',
        sessionId: 's1',
        subscribe: events.subscribe,
        ...props,
      }),
    { initialProps: initial, wrapper: intlWrapper() }
  )
  const reads = () => fake.calls.filter(c => c.path === serversPath)
  const sent = () =>
    fake.calls
      .filter(c => c.method === 'POST')
      .map(c => [c.path.slice(serversPath.length), c.body])
  return { ...fake, ...hook, events, reads, sent }
}

const row = (panel: ReturnType<typeof useMcpPanel>, name: string) =>
  panel.rows.find(r => r.name === name)

describe('useMcpPanel', () => {
  it('reads the servers only once the panel opens', async () => {
    const { result, rerender, reads } = renderMcp(undefined, { open: false })
    expect(reads()).toHaveLength(0)
    expect(result.current.rows).toEqual([])

    rerender({ open: true })
    expect(result.current.loading).toBe(true)
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(reads()).toHaveLength(1)
  })

  it('shows each server as the terminal does', async () => {
    const { result } = renderMcp()
    await waitFor(() => expect(result.current.rows).toHaveLength(4))
    expect(
      result.current.rows.map(r => [r.name, r.statusLabel, r.summary, r.on])
    ).toEqual([
      ['docs', 'Off', null, false],
      ['github', 'Connected', '2 tools · 1 prompt', true],
      ['jira', 'Connecting', null, true],
      ['sentry', 'Failed', 'connection refused', true],
    ])
    expect(result.current.title).toBe(words.title)
    expect(result.current.description).toBe(words.description)
  })

  it("details a server's transport, tools and prompts, a prompt by what to type", async () => {
    const { result } = renderMcp()
    await waitFor(() => expect(result.current.rows).toHaveLength(4))

    expect(row(result.current, 'github')).toMatchObject({
      transport: { label: 'Transport', value: 'stdio' },
      error: null,
      tools: {
        title: 'Tools',
        items: [
          { name: 'create_issue', description: 'Opens an issue' },
          { name: 'list_pulls', description: '' },
        ],
      },
      prompts: {
        title: 'Prompts',
        items: [
          {
            name: '/mcp__github__review',
            description: 'Reviews a pull request',
          },
        ],
      },
      reconnectLabel: 'Reconnect',
    })
    expect(row(result.current, 'sentry')?.error).toEqual({
      title: words.error,
      text: 'connect sentry: initialize: Post "https://mcp.sentry.dev/mcp": dial tcp: connection refused',
    })
    expect(row(result.current, 'docs')).toMatchObject({
      tools: null,
      prompts: null,
      reconnectLabel: null,
    })
  })

  it('lists only the prompts the / menu can run, leaving out a name the machine could never dispatch', async () => {
    const char = String.fromCodePoint
    const { result } = renderMcp(undefined, undefined, () => ({
      body: [
        {
          name: 'github',
          connected: true,
          prompts: [
            { name: 'review' },
            { name: 'code review' },
            { name: `tab${char(0x09)}here` },
            { name: `bell${char(0x07)}` },
            { name: `c1${char(0x9b)}` },
            { name: `zero${char(0x200b)}width` },
            { name: `bidi${char(0x202e)}` },
          ],
        },
      ],
    }))
    await waitFor(() => expect(result.current.rows).toHaveLength(1))

    expect(row(result.current, 'github')).toMatchObject({
      summary: '0 tools · 1 prompt',
      prompts: { items: [{ name: '/mcp__github__review', description: '' }] },
    })
  })

  it('marks each hidden character where it is in what a server names and says, keeping its name for its actions', async () => {
    const rlo = String.fromCodePoint(0x202e)
    const { result } = renderMcp(undefined, undefined, () => ({
      body: [
        {
          name: `gh${rlo}`,
          connected: true,
          tools: [
            {
              name: 'run\u00a0it',
              description: `Lists\u00a0files${rlo} safely`,
            },
          ],
          prompts: [{ name: 'fix\u00a0it' }],
        },
        { name: 'broken', err: `connect broken: dial${rlo} tcp` },
      ],
    }))
    await waitFor(() => expect(result.current.rows).toHaveLength(2))

    expect(row(result.current, `gh${rlo}`)).toMatchObject({
      label: `gh${HIDDEN_MARK}`,
      switchLabel: `MCP server gh${HIDDEN_MARK}`,
      tools: {
        items: [
          {
            name: 'run\u00a0it',
            label: `run${HIDDEN_MARK}it`,
            description: `Lists\u00a0files${HIDDEN_MARK} safely`,
          },
        ],
      },
      prompts: {
        items: [
          {
            name: `/mcp__gh${rlo}__fix\u00a0it`,
            label: `/mcp__gh${HIDDEN_MARK}__fix${HIDDEN_MARK}it`,
            description: '',
          },
        ],
      },
    })
    expect(row(result.current, 'broken')).toMatchObject({
      summary: `dial${HIDDEN_MARK} tcp`,
      error: { text: `connect broken: dial${HIDDEN_MARK} tcp` },
    })
  })

  it('lists no tools or prompts for a server that is not connected, as the machine runs none of them', async () => {
    const offers = {
      tools: [{ name: 'create_issue' }],
      prompts: [{ name: 'review' }],
    }
    const { result } = renderMcp(undefined, undefined, () => ({
      body: [
        { name: 'jira', connecting: true, ...offers },
        { name: 'sentry', err: 'connect sentry: refused', ...offers },
        { name: 'docs', disabled: true, ...offers },
      ],
    }))
    await waitFor(() => expect(result.current.rows).toHaveLength(3))

    expect(
      result.current.rows.map(r => [r.name, r.statusLabel, r.tools, r.prompts])
    ).toEqual([
      ['jira', 'Connecting', null, null],
      ['sentry', 'Failed', null, null],
      ['docs', 'Off', null, null],
    ])
  })

  it('says where to add a server when the session has none', async () => {
    const { result } = renderMcp(undefined, undefined, () => ({ body: [] }))
    await waitFor(() =>
      expect(result.current.empty).toEqual({
        title: words.empty,
        terminal: { label: words.addInTerminal, command: 'pw piko mcp add' },
      })
    )
  })

  it("turns a server off at once, then shows the machine's answer", async () => {
    const held = heldAnswers()
    let disabled = false
    const { result, reads, sent } = renderMcp(held.answer, undefined, () => ({
      body: listing.map(s =>
        s.name === 'github' && disabled
          ? { name: 'github', disabled, transport: 'stdio' }
          : s
      ),
    }))
    await waitFor(() => expect(result.current.rows).toHaveLength(4))

    act(() => result.current.toggle('github'))
    expect(row(result.current, 'github')).toMatchObject({
      statusLabel: 'Off',
      on: false,
      changing: true,
      tools: null,
    })
    await waitFor(() =>
      expect(sent()).toEqual([['/github/enabled', { enabled: false }]])
    )

    disabled = true
    await act(async () => held.release({ body: {} }))
    await waitFor(() =>
      expect(row(result.current, 'github')?.changing).toBe(false)
    )
    expect(row(result.current, 'github')?.statusLabel).toBe('Off')
    expect(reads()).toHaveLength(2)
  })

  it('turns a server that is off back on, connecting it', async () => {
    const held = heldAnswers()
    const { result, sent } = renderMcp(held.answer)
    await waitFor(() => expect(result.current.rows).toHaveLength(4))

    act(() => result.current.toggle('docs'))
    expect(row(result.current, 'docs')).toMatchObject({
      statusLabel: 'Connecting',
      on: true,
      changing: true,
    })
    await waitFor(() =>
      expect(sent()).toEqual([['/docs/enabled', { enabled: true }]])
    )
  })

  it('shows and changes a server named like an object property, such as constructor', async () => {
    const { result, sent } = renderMcp(undefined, undefined, () => ({
      body: [
        { name: 'constructor', connected: true, transport: 'stdio' },
        { name: 'toString', disabled: true, transport: 'http' },
      ],
    }))
    await waitFor(() => expect(result.current.rows).toHaveLength(2))
    expect(
      result.current.rows.map(r => [r.name, r.statusLabel, r.changing])
    ).toEqual([
      ['constructor', 'Connected', false],
      ['toString', 'Off', false],
    ])

    act(() => result.current.toggle('constructor'))
    await waitFor(() =>
      expect(sent()).toEqual([['/constructor/enabled', { enabled: false }]])
    )
    act(() => result.current.reconnect('toString'))
    await waitFor(() =>
      expect(sent()).toEqual([
        ['/constructor/enabled', { enabled: false }],
        ['/toString/reconnect', undefined],
      ])
    )
  })

  it('reconnects a server, showing it connecting until the machine answers', async () => {
    const held = heldAnswers()
    const { result, sent } = renderMcp(held.answer)
    await waitFor(() => expect(result.current.rows).toHaveLength(4))

    act(() => result.current.reconnect('sentry'))
    expect(row(result.current, 'sentry')).toMatchObject({
      statusLabel: 'Connecting',
      summary: null,
      error: null,
      changing: true,
    })
    act(() => result.current.reconnect('sentry'))
    await waitFor(() =>
      expect(sent()).toEqual([['/sentry/reconnect', undefined]])
    )

    await act(async () => held.release({ body: {} }))
    await waitFor(() =>
      expect(row(result.current, 'sentry')?.changing).toBe(false)
    )
    expect(sent()).toHaveLength(1)
  })

  it('puts the server back as it was when the machine refuses', async () => {
    const { result } = renderMcp(() => ({
      status: 403,
      body: { code: 'forbidden', message: 'drive it from the machine' },
    }))
    await waitFor(() => expect(result.current.rows).toHaveLength(4))

    act(() => result.current.toggle('github'))
    await waitFor(() =>
      expect(result.current.refusal).toMatchObject({ code: 'forbidden' })
    )
    await waitFor(() =>
      expect(row(result.current, 'github')?.changing).toBe(false)
    )
    expect(row(result.current, 'github')).toMatchObject({
      statusLabel: 'Connected',
      on: true,
    })
  })

  it("doesn't show a refusal that lands once the panel closes when it opens again", async () => {
    const held = heldAnswers()
    const { result, rerender, sent } = renderMcp(held.answer)
    await waitFor(() => expect(result.current.rows).toHaveLength(4))

    act(() => result.current.reconnect('sentry'))
    await waitFor(() => expect(sent()).toHaveLength(1))
    rerender({ open: false })
    await act(async () =>
      held.release({
        status: 403,
        body: { code: 'forbidden', message: 'drive it from the machine' },
      })
    )

    rerender({ open: true })
    await waitFor(() =>
      expect(row(result.current, 'sentry')?.changing).toBe(false)
    )
    expect(result.current.refusal).toBeNull()
  })

  it("reads the list once for a change, not again for the server's status the machine sends before it answers", async () => {
    const held = heldAnswers()
    const { result, reads, sent, events } = renderMcp(held.answer)
    await waitFor(() => expect(result.current.rows).toHaveLength(4))
    expect(reads()).toHaveLength(1)

    act(() => result.current.toggle('github'))
    await waitFor(() => expect(sent()).toHaveLength(1))
    act(() =>
      events.emit({ seq: 1, type: 'mcp_status', mcp: { server: 'github' } })
    )
    act(() =>
      events.emit({ seq: 2, type: 'mcp_status', mcp: { server: 'jira' } })
    )
    await waitFor(() => expect(reads()).toHaveLength(2))

    await act(async () => held.release({ body: {} }))
    await waitFor(() =>
      expect(row(result.current, 'github')?.changing).toBe(false)
    )
    expect(reads()).toHaveLength(3)
  })

  it('reads the list again when a server connects or changes elsewhere', async () => {
    const { result, reads, events } = renderMcp()
    await waitFor(() => expect(result.current.rows).toHaveLength(4))
    expect(reads()).toHaveLength(1)

    act(() =>
      events.emit({ seq: 1, type: 'mcp_status', mcp: { server: 'jira' } })
    )
    await waitFor(() => expect(reads()).toHaveLength(2))

    await act(async () => events.emit({ seq: 2, type: 'turn_start' }))
    expect(reads()).toHaveLength(2)
  })

  it('stops listening to the session once closed', async () => {
    const { result, rerender, events } = renderMcp()
    await waitFor(() => expect(result.current.rows).toHaveLength(4))
    expect(events.listening()).toBe(1)

    rerender({ open: false })
    expect(events.listening()).toBe(0)
  })
})
