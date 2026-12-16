// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { fakeApi, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import {
  BACKGROUND_TOOL,
  backgroundOfferDelayMs,
  offersBackground,
  type SlashDeps,
} from './commandsApi'
import { createPwCodeApi } from './createPwCodeApi'

const palette: Schemas['AgentPalette'] = {
  commands: [
    { name: 'status', description: 'Show session status' },
    { name: 'model', usage: '/model [model-name]' },
    { name: 'clear' },
    { name: 'review' },
  ],
  mcpPrompts: [{ name: 'mcp__github__pr', description: 'Summarize a PR' }],
  prompts: ['review'],
}

/** An API whose next requests are answered in turn by `replies`. */
function answering(...replies: Reply[]) {
  const queue = [...replies]
  const fake = fakeApi(() => queue.shift() ?? {})
  return {
    ...fake,
    api: createPwCodeApi(fake.client),
    reply: (...more: Reply[]) => queue.push(...more),
  }
}

describe('runSlashAction /plan', () => {
  it('follows the action the daemon names', async () => {
    const { api, calls, reply } = answering()
    const plan = (args: string) =>
      api.runSlashAction('m1', 's1', { kind: 'plan', args }, p => `at ${p}`)

    reply({ body: { action: 'show', planBody: '1. do it' } })
    await expect(plan('')).resolves.toEqual({ kind: 'filed' })

    reply({ body: { action: 'turn' } })
    await expect(plan('add a cache')).resolves.toEqual({
      kind: 'send',
      text: 'add a cache',
    })

    reply({ body: { action: 'open', planPath: '/p.md' } })
    await expect(plan('open')).resolves.toEqual({
      kind: 'output',
      text: 'at /p.md',
    })

    reply({ body: { action: 'quiet' } })
    await expect(plan('on')).resolves.toEqual({ kind: 'none' })

    const midTurn = { message: 'session is mid-turn', code: 'conflict' }
    reply({ status: 409, body: midTurn })
    await expect(plan('')).resolves.toEqual({ kind: 'refused', error: midTurn })
    expect(calls.at(-1)).toMatchObject({
      method: 'POST',
      path: '/api/code/machines/m1/sessions/s1/plan',
      body: { args: '' },
    })
  })
})

describe('resolveTyped', () => {
  const deps = (): SlashDeps => ({
    machine: 'm1',
    sessionId: 's1',
    palette,
    loadPalette: vi.fn(async () => palette),
    planOnMachine: path => path,
    onOutput: vi.fn(),
    onShellRun: vi.fn(),
    onCompacted: vi.fn(),
    onCleared: vi.fn(),
    onArchive: vi.fn(),
    onRefused: vi.fn(),
  })

  it('passes messages through untouched', async () => {
    const { api, calls } = answering()
    const d = deps()
    await expect(api.resolveTyped('fix the tests', d)).resolves.toBe(
      'fix the tests'
    )
    await expect(api.resolveTyped('/review the diff', d)).resolves.toBe(
      '/review the diff'
    )
    expect(calls).toHaveLength(0)
  })

  it('shows what a command printed under the command as typed', async () => {
    const { api, calls } = answering({ body: { output: 'Model: gpt' } })
    const d = deps()
    await expect(api.resolveTyped(' /status ', d)).resolves.toBeNull()
    expect(d.onOutput).toHaveBeenCalledWith('/status', 'Model: gpt')
    expect(calls[0]).toMatchObject({
      path: '/api/code/machines/m1/sessions/s1/commands',
      body: { name: 'status', args: '' },
    })
  })

  it('shows a command note under its output', async () => {
    const { api } = answering({
      body: { output: 'Claude Code account: work', note: 'Limits not in yet' },
    })
    const d = deps()
    await api.resolveTyped('/status', d)
    expect(d.onOutput).toHaveBeenCalledWith(
      '/status',
      'Claude Code account: work\n\nLimits not in yet'
    )
  })

  it('refreshes after a compact and moves to the fresh session after a clear', async () => {
    const { api, calls } = answering(
      { body: { output: '# Summary', compacted: true } },
      { body: { id: 'fresh' } }
    )
    const d = deps()
    await api.resolveTyped('/compact', d)
    expect(d.onCompacted).toHaveBeenCalled()
    // The refetched transcript carries the summary, folded under the /compact.
    expect(d.onOutput).not.toHaveBeenCalled()
    await api.resolveTyped('/clear', d)
    expect(d.onCleared).toHaveBeenCalledWith('fresh')
    expect(calls.map(c => c.path)).toEqual([
      '/api/code/machines/m1/sessions/s1/compact',
      '/api/code/machines/m1/sessions/s1/clear',
    ])
  })

  it('reports a command running until it settles, and whether the machine filed it', async () => {
    const { api, answer, calls } = answering(
      { body: { output: '# Summary', compacted: true } },
      { body: { output: 'Not enough messages to compact.', compacted: false } },
      { status: 409, body: { code: 'conflict' } }
    )
    const ended: boolean[] = []
    const d = {
      ...deps(),
      onRunning: vi.fn(() => (filed: boolean) => void ended.push(filed)),
    }
    await api.resolveTyped(' /compact keep the API ', d)
    await api.resolveTyped('/compact', d)
    await api.resolveTyped('/compact', d)
    answer(() => Promise.reject(new TypeError('Failed to fetch')))
    await expect(api.resolveTyped('/compact', d)).rejects.toThrow()
    expect(d.onRunning).toHaveBeenNthCalledWith(
      1,
      '/compact keep the API',
      'compact',
      expect.any(String)
    )
    expect(ended).toEqual([true, false, false, false])
    // The feed names each request by the id it was sent with.
    const ids = d.onRunning.mock.calls.map(c => (c as unknown[])[2])
    expect(calls.map(c => (c.body as { client?: string }).client)).toEqual(ids)
    expect(new Set(ids).size).toBe(ids.length)
  })

  it('hands /archive to the host instead of the command route', async () => {
    const { api, calls } = answering()
    const d = deps()
    await expect(api.resolveTyped('/archive', d)).resolves.toBeNull()
    expect(d.onArchive).toHaveBeenCalledTimes(1)
    expect(calls).toHaveLength(0)
  })

  it('leaves /goal to the transcript, where the daemon files its answer', async () => {
    const { api, calls } = answering({
      body: { output: 'Goal set: tests pass' },
    })
    const d = deps()
    await expect(api.resolveTyped('/goal tests pass', d)).resolves.toBeNull()
    expect(d.onOutput).not.toHaveBeenCalled()
    expect(calls[0]).toMatchObject({
      path: '/api/code/machines/m1/sessions/s1/goal',
      body: { args: 'tests pass' },
    })
  })

  it("prints /plan's answers but not the plan it shows, which the daemon files", async () => {
    const { api } = answering(
      { body: { action: 'show', planBody: '# Retry uploads' } },
      { body: { action: 'answer', output: 'No plan written yet.' } }
    )
    const ended: boolean[] = []
    const d = {
      ...deps(),
      onRunning: vi.fn(() => (filed: boolean) => void ended.push(filed)),
    }
    await expect(api.resolveTyped('/plan', d)).resolves.toBeNull()
    await expect(api.resolveTyped('/plan', d)).resolves.toBeNull()
    expect(ended).toEqual([true, false])
    expect(d.onOutput).toHaveBeenCalledTimes(1)
    expect(d.onOutput).toHaveBeenCalledWith('/plan', 'No plan written yet.')
  })

  it('reports a refusal, and sends what /plan hands back as a turn', async () => {
    const midTurn = { message: 'session is mid-turn', code: 'conflict' }
    const { api } = answering(
      { status: 409, body: midTurn },
      { body: { action: 'turn' } }
    )
    const d = deps()
    await expect(api.resolveTyped('/compact', d)).resolves.toBeNull()
    expect(d.onRefused).toHaveBeenCalledWith(midTurn)
    await expect(api.resolveTyped('/plan add a cache', d)).resolves.toBe(
      'add a cache'
    )
  })

  it('runs a ! line on the machine instead of sending it to the model', async () => {
    const refused = { message: 'not from here', code: 'forbidden' }
    const { api, calls } = answering(
      { body: { output: 'a.txt\n', replyId: 'msg_r' } },
      { status: 403, body: refused }
    )
    const d = deps()
    await expect(api.resolveTyped(' ! ls | grep a ', d)).resolves.toBeNull()
    expect(calls[0]).toMatchObject({
      method: 'POST',
      path: '/api/code/machines/m1/sessions/s1/shell',
      body: { command: 'ls | grep a' },
    })
    expect(d.onShellRun).toHaveBeenCalledWith(
      'ls | grep a',
      'a.txt\n',
      undefined,
      'msg_r'
    )

    await api.resolveTyped('!rm -rf build', d)
    expect(d.onRefused).toHaveBeenCalledWith(refused)
    expect(d.onShellRun).toHaveBeenCalledTimes(1)
  })

  it("passes on a hook's stop with the run", async () => {
    const { api } = answering({ body: { output: 'x\n', stop: 'audit hold' } })
    const d = deps()
    await api.resolveTyped('!echo x', d)
    expect(d.onShellRun).toHaveBeenCalledWith(
      'echo x',
      'x\n',
      'audit hold',
      undefined
    )
  })

  it('runs nothing for a bare !', async () => {
    const { api, calls } = answering()
    await expect(api.resolveTyped('!  ', deps())).resolves.toBeNull()
    expect(calls).toHaveLength(0)
  })

  it('loads the palette when the host has none yet', async () => {
    const { api } = answering({ body: { output: 'ok' } })
    const d = { ...deps(), palette: null }
    await api.resolveTyped('/status', d)
    expect(d.loadPalette).toHaveBeenCalled()
    expect(d.onOutput).toHaveBeenCalledWith('/status', 'ok')
  })
})

describe('usePalette', () => {
  it('loads again after a lost connection instead of repeating the failure', async () => {
    const { api, calls, answer } = answering()
    answer(() => Promise.reject(new TypeError('Failed to fetch')))
    const { result } = renderHook(() => api.usePalette('m1', 's1'))

    await act(async () => {
      await expect(result.current.load()).rejects.toThrow('Failed to fetch')
    })
    answer(() => ({ body: { commands: [] } }))
    await act(async () => {
      await expect(result.current.load()).resolves.toEqual({ commands: [] })
    })
    expect(calls).toHaveLength(2)
    expect(calls[1]?.path).toBe('/api/code/machines/m1/sessions/s1/palette')
    expect(result.current.palette).toEqual({ commands: [] })
  })

  it('says it is loading until the palette arrives', async () => {
    const { api, calls, answer } = answering()
    let release: (reply: Reply) => void = () => {}
    answer(() => new Promise(resolve => (release = resolve)))
    const { result } = renderHook(() => api.usePalette('m1', 's2'))
    expect(result.current.loading).toBe(false)

    act(() => void result.current.load())
    expect(result.current.loading).toBe(true)

    await waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => release({ body: { commands: [] } }))
    expect(result.current.loading).toBe(false)
  })

  it('stops loading when the palette cannot load, so the menu is not left waiting', async () => {
    const { api } = answering({ status: 404, body: { code: 'not_found' } })
    const { result } = renderHook(() => api.usePalette('m1', 's3'))
    await act(async () => {
      await expect(result.current.load()).resolves.toBeNull()
    })
    expect(result.current.loading).toBe(false)
    expect(result.current.palette).toBeNull()
  })

  it('lists a session opened again at once, refreshing it on the next command', async () => {
    const before = { commands: [{ name: 'status' }] }
    const after = { commands: [{ name: 'status' }, { name: 'review' }] }
    const { api } = answering({ body: before }, { body: after })
    const first = renderHook(() => api.usePalette('m2', 's1'))
    await act(async () => {
      await first.result.current.load()
    })
    first.unmount()

    const { result } = renderHook(() => api.usePalette('m2', 's1'))
    expect(result.current.palette).toEqual(before)

    await act(async () => {
      await result.current.load()
    })
    expect(result.current.loading).toBe(false)
    expect(result.current.palette).toEqual(after)
  })

  it('keeps the palette it has while a refresh is out', async () => {
    const before = { commands: [{ name: 'status' }] }
    const { api, answer } = answering({ body: before })
    const first = renderHook(() => api.usePalette('m3', 's1'))
    await act(async () => {
      await first.result.current.load()
    })
    first.unmount()

    answer(() => new Promise(() => {}))
    const { result } = renderHook(() => api.usePalette('m3', 's1'))
    act(() => void result.current.load())
    expect(result.current.loading).toBe(false)
    expect(result.current.palette).toEqual(before)
  })

  it('keeps each client’s palettes apart', async () => {
    const one = answering({ body: palette })
    const first = renderHook(() => one.api.usePalette('m4', 's1'))
    await act(async () => {
      await first.result.current.load()
    })
    const other = answering()
    const { result } = renderHook(() => other.api.usePalette('m4', 's1'))
    expect(result.current.palette).toBeNull()
  })

  it('reloads a palette only once it was read', async () => {
    const before = { commands: [{ name: 'status' }, { name: 'deploy' }] }
    const after = { commands: [{ name: 'status' }] }
    const { api, calls } = answering({ body: before }, { body: after })
    const { result } = renderHook(() => api.usePalette('m5', 's1'))
    act(() => result.current.reload())
    expect(calls).toHaveLength(0)

    await act(async () => {
      await result.current.load()
    })
    act(() => result.current.reload())
    await waitFor(() => expect(result.current.palette).toEqual(after))
    expect(calls).toHaveLength(2)
  })

  it('keeps the newest palette when an older read answers last', async () => {
    const older = { commands: [{ name: 'status' }] }
    const newer = { commands: [{ name: 'status' }, { name: 'mcp__gh__fix' }] }
    const { api, calls, answer } = answering()
    const held: ((reply: Reply) => void)[] = []
    answer(() => new Promise(resolve => held.push(resolve)))
    const first = renderHook(() => api.usePalette('m6', 's1'))
    act(() => void first.result.current.load())
    act(() => first.result.current.reload())
    await waitFor(() => expect(calls).toHaveLength(2))

    await act(async () => held[1]?.({ body: newer }))
    await act(async () => held[0]?.({ body: older }))
    expect(first.result.current.palette).toEqual(newer)
    first.unmount()

    const { result } = renderHook(() => api.usePalette('m6', 's1'))
    expect(result.current.palette).toEqual(newer)
  })
})

describe('useBackgroundCommands', () => {
  const onError = vi.fn()

  beforeEach(() => {
    vi.useFakeTimers()
    onError.mockReset()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  const renderOffer = (
    api: ReturnType<typeof createPwCodeApi>,
    running: boolean
  ) =>
    renderHook(
      (p: { running: boolean }) =>
        api.useBackgroundCommands({
          machine: 'm1',
          sessionId: 's1',
          onError,
          ...p,
        }),
      { initialProps: { running } }
    )

  it('offers the background once a command has run long enough to reach for it', () => {
    const { result, rerender } = renderOffer(answering().api, true)
    expect(result.current.offered).toBe(false)

    act(() => vi.advanceTimersByTime(backgroundOfferDelayMs))
    expect(result.current.offered).toBe(true)

    rerender({ running: false })
    expect(result.current.offered).toBe(false)

    rerender({ running: true })
    expect(result.current.offered).toBe(false)
  })

  it('never offers a command that ends quickly', () => {
    const { result, rerender } = renderOffer(answering().api, true)
    act(() => vi.advanceTimersByTime(backgroundOfferDelayMs - 1))
    rerender({ running: false })
    act(() => vi.advanceTimersByTime(backgroundOfferDelayMs))
    expect(result.current.offered).toBe(false)
  })

  it('is the same offer from one render to the next until it changes, as a context value must be', () => {
    const { result, rerender } = renderOffer(answering().api, true)
    const first = result.current
    rerender({ running: true })
    expect(result.current).toBe(first)

    act(() => vi.advanceTimersByTime(backgroundOfferDelayMs))
    const offered = result.current
    expect(offered).not.toBe(first)
    expect(offered.offered).toBe(true)
    rerender({ running: true })
    expect(result.current).toBe(offered)
  })

  it("moving asks the session's machine, and a refusal reaches the host", async () => {
    const refusal = { code: 'not_found' }
    const { api, calls } = answering(
      { status: 204 },
      { status: 404, body: refusal }
    )
    const { result } = renderOffer(api, true)
    await act(() => result.current.move())
    expect(calls[0]).toMatchObject({
      method: 'POST',
      path: '/api/code/machines/m1/sessions/s1/background',
    })
    expect(onError).not.toHaveBeenCalled()

    await act(() => result.current.move())
    expect(onError).toHaveBeenCalledWith(refusal)
    expect(result.current.moving).toBe(false)
  })
})

describe('offersBackground', () => {
  const call = (name: string, status: 'running' | 'ok') => ({ name, status })

  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('sits under a running Bash call once the session offers it', () => {
    const { result } = renderHook(() =>
      answering().api.useBackgroundCommands({
        machine: 'm1',
        sessionId: 's1',
        running: true,
        onError: vi.fn(),
      })
    )
    expect(BACKGROUND_TOOL).toBe('Bash')
    expect(offersBackground(call('Bash', 'running'), result.current)).toBe(
      false
    )
    act(() => vi.advanceTimersByTime(backgroundOfferDelayMs))
    expect(offersBackground(call('Bash', 'running'), result.current)).toBe(true)
  })

  it.each([
    ['a finished call', call('Bash', 'ok'), { offered: true }],
    ['another tool', call('ReadFile', 'running'), { offered: true }],
    ['a view outside a session', call('Bash', 'running'), null],
  ])('leaves out %s', (_, part, background) => {
    expect(offersBackground(part, background)).toBe(false)
  })
})

describe('requestRecap', () => {
  it('asks the session for a recap, and stops asking once its signal aborts', async () => {
    const { api, calls } = answering({ status: 204 })
    const controller = new AbortController()
    await api.requestRecap('m1', 's1', controller.signal)
    expect(calls[0]).toMatchObject({
      method: 'POST',
      path: '/api/code/machines/m1/sessions/s1/recap',
    })
    controller.abort()
    expect(calls[0]?.signal.aborted).toBe(true)
  })
})
