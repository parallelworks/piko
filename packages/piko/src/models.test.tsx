// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'
import {
  canRunModel,
  isClaudeModel,
  modelLabel,
  runsClaude,
  useModelCatalog,
} from './models'

const machine = '0123456789abcdef01234567'
const sessionId = '20261113-101500-ab12cd34'
const hostModels = `/api/code/machines/${machine}/claude-code/models`
const sessionModels = `/api/code/machines/${machine}/sessions/${sessionId}/models`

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

describe('isClaudeModel', () => {
  it.each([
    ['claude-code/sonnet', true],
    ['org:openai/gpt-5', false],
    ['', false],
    [null, false],
    [undefined, false],
  ])('%s: %s', (model, claude) => {
    expect(isClaudeModel(model)).toBe(claude)
  })
})

describe('runsClaude', () => {
  it.each([
    [{ claudeInstalled: true, claudeCodeAllowed: true }, true],
    [{ claudeInstalled: true, claudeCodeAllowed: false }, false],
    [{ claudeInstalled: false, claudeCodeAllowed: true }, false],
    [{ claudeCodeAllowed: true }, false],
    [undefined, false],
  ])('%o: %s', (on, runs) => {
    expect(runsClaude(on)).toBe(runs)
  })
})

describe('canRunModel', () => {
  const platform = [{ id: 'org:openai/gpt-5' }]
  const claude = [{ id: 'claude-code/sonnet' }]

  it('keeps a model while its list loads or failed to load', () => {
    expect(canRunModel('org:gone/model', true, undefined, claude)).toBe(true)
    expect(canRunModel('claude-code/opus', true, platform, undefined)).toBe(
      true
    )
  })

  it('keeps a model its list offers, and drops one it does not', () => {
    expect(canRunModel('org:openai/gpt-5', true, platform, claude)).toBe(true)
    expect(canRunModel('org:gone/model', true, platform, claude)).toBe(false)
    expect(canRunModel('claude-code/sonnet', true, platform, claude)).toBe(true)
    expect(canRunModel('claude-code/opus', true, platform, claude)).toBe(false)
  })

  it('keeps Claude Code’s default, which the Claude list leaves out', () => {
    expect(canRunModel('claude-code/default', true, platform, claude)).toBe(
      true
    )
  })

  it('drops a Claude model where Claude Code cannot run', () => {
    expect(canRunModel('claude-code/sonnet', false, platform, undefined)).toBe(
      false
    )
    expect(canRunModel('claude-code/default', false, platform, claude)).toBe(
      false
    )
  })

  it("checks an Antigravity model against the machine's Antigravity list", () => {
    const agy = [{ id: 'acp/antigravity/gemini-4-neon' }]
    expect(
      canRunModel('acp/antigravity/gemini-4-neon', true, platform, claude)
    ).toBe(true)
    expect(
      canRunModel('acp/antigravity/gemini-4-neon', true, platform, claude, agy)
    ).toBe(true)
    expect(
      canRunModel('acp/antigravity/gone', true, platform, claude, agy)
    ).toBe(false)
  })
})

describe('modelLabel', () => {
  it('is the name, else the id past its provider, else the fallback', () => {
    expect(modelLabel('claude-code/sonnet', 'Sonnet')).toBe('Sonnet')
    expect(modelLabel('claude-code/sonnet')).toBe('sonnet')
    expect(modelLabel('', undefined, 'Select a model')).toBe('Select a model')
  })
})

describe('useModelCatalog', () => {
  const answer = (call: Call) => ({
    body: [
      {
        id: `claude-code/${call.path === sessionModels ? 'session' : 'host'}`,
        name: call.query['refresh'] === 'true' ? 'Fresh' : 'Cached',
      },
    ],
  })

  function renderCatalog(
    props: Partial<Parameters<typeof useModelCatalog>[1]> = {}
  ) {
    const fake = fakeApi(answer)
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(
      (over: Partial<Parameters<typeof useModelCatalog>[1]>) =>
        useModelCatalog(api, {
          machine,
          claudeReady: true,
          canStart: true,
          model: 'org:openai/gpt-5',
          account: undefined,
          open: false,
          ...props,
          ...over,
        }),
      { wrapper, initialProps: {} }
    )
    return { ...fake, ...hook }
  }

  it('reads nothing for a platform model until the picker opens', async () => {
    const { calls, result, rerender } = renderCatalog()
    expect(result.current.models).toEqual([])
    expect(calls).toEqual([])
    rerender({ open: true })
    await waitFor(() =>
      expect(result.current.models).toEqual([
        { id: 'claude-code/host', name: 'Cached' },
      ])
    )
    expect(calls.map(c => [c.path, c.query])).toEqual([
      [hostModels, { refresh: 'false' }],
    ])
  })

  it("reads the machine's list for a Claude model where a session could start", async () => {
    const { calls, result } = renderCatalog({
      model: 'claude-code/sonnet',
      account: 'work',
    })
    await waitFor(() => expect(result.current.models).toHaveLength(1))
    expect(calls.map(c => [c.path, c.query])).toEqual([
      [hostModels, { account: 'work', refresh: 'false' }],
    ])
  })

  it("leaves a session's own list until its picker is asked for", async () => {
    const { calls, result } = renderCatalog({
      sessionId,
      model: 'claude-code/sonnet',
      canStart: false,
    })
    expect(calls).toEqual([])
    act(() => result.current.request())
    await waitFor(() =>
      expect(result.current.models).toEqual([
        { id: 'claude-code/session', name: 'Cached' },
      ])
    )
    expect(calls.map(c => c.path)).toEqual([sessionModels])
  })

  it('reads nothing where Claude Code cannot run', () => {
    const { calls, result } = renderCatalog({
      claudeReady: false,
      model: 'claude-code/sonnet',
      open: true,
    })
    expect(result.current.models).toEqual([])
    expect(calls).toEqual([])
  })

  it('asks the machine afresh on refresh, and again on the next', async () => {
    const { calls, result } = renderCatalog({ open: true })
    await waitFor(() => expect(result.current.models).toHaveLength(1))
    act(() => result.current.refresh())
    await waitFor(() =>
      expect(result.current.models).toEqual([
        { id: 'claude-code/host', name: 'Fresh' },
      ])
    )
    act(() => result.current.refresh())
    await waitFor(() => expect(calls).toHaveLength(3))
    expect(calls.map(c => c.query['refresh'])).toEqual([
      'false',
      'true',
      'true',
    ])
  })
})
