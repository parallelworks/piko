// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { useState } from 'react'
import { fakeApi, type Reply } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'
import {
  chatModelPreference,
  foldedGroupsPreference,
  lastModelPreference,
  preferenceKey,
  sessionGroupsPreference,
  startAccountPreference,
  startAntigravityAccountPreference,
  startEffortPreference,
  startFoldersPreference,
  startMachinePreference,
  startModePreference,
  useLastModelPreference,
  useStartAccountPreference,
  useStartDefaultsFromSession,
  useStartEffortPreference,
  useStartFoldersPreference,
  useStartMachinePreference,
  useStartModePreference,
} from './preferences'

describe('the keys every client keeps piko choices under', () => {
  it('are the ones already saved in accounts', () => {
    expect(
      [
        startModePreference,
        startEffortPreference,
        startMachinePreference,
        startFoldersPreference('u1'),
        startAccountPreference,
        startAntigravityAccountPreference,
        lastModelPreference,
        chatModelPreference,
        foldedGroupsPreference,
        sessionGroupsPreference('u1'),
      ].map(p => [p.key, p.fallback])
    ).toEqual([
      ['agents:startMode', 'auto'],
      ['agents:startEffort', ''],
      ['agents:startMachine', ''],
      ['agents:startFolders:u1', []],
      ['agents:startAccount', {}],
      ['agents:startAntigravityAccount', {}],
      ['agents:lastModel', {}],
      ['aiChat:model', null],
      ['aiChatSidebarCollapsedGroups', []],
      ['agentsSessionGroups:u1', []],
    ])
  })

  it('save a dotted key with a colon', () => {
    expect(preferenceKey('aiChat.model')).toBe('aiChat:model')
    expect(preferenceKey('agents:startMode')).toBe('agents:startMode')
  })
})

describe('useStartModePreference', () => {
  it('keeps a mode picked, but never bypass', () => {
    const { result } = renderHook(() =>
      useStartModePreference(useState(startModePreference.fallback))
    )
    expect(result.current.saved).toBe('auto')
    act(() => result.current.remember('read-only'))
    act(() => result.current.remember('bypass-permissions'))
    expect(result.current.saved).toBe('read-only')
  })
})

describe('useStartEffortPreference', () => {
  it('keeps a level, and reads one no longer offered as the machine’s own', () => {
    const { result } = renderHook(() =>
      useStartEffortPreference(useState('turbo'))
    )
    expect(result.current.saved).toBe('')
    act(() => result.current.remember('high'))
    expect(result.current.saved).toBe('high')
    act(() => result.current.remember('max-ish'))
    expect(result.current.saved).toBe('')
  })
})

describe('useStartMachinePreference', () => {
  it('keeps the machine picked, and reads none saved as none', () => {
    const { result } = renderHook(() =>
      useStartMachinePreference(useState(startMachinePreference.fallback))
    )
    expect(result.current.saved).toBeUndefined()
    act(() => result.current.remember('m2'))
    expect(result.current.saved).toBe('m2')
  })
})

describe('useStartFoldersPreference', () => {
  const core = { directory: '/home/carol/core', addDirs: ['/home/carol/ui'] }
  const app = { directory: '/srv/app', addDirs: [] }
  const renderFolders = () =>
    renderHook(() =>
      useStartFoldersPreference(useState(startFoldersPreference('u1').fallback))
    )

  it('keeps the folders last started in per machine', () => {
    const { result } = renderFolders()
    expect(result.current.saved('m1')).toBeUndefined()
    act(() => {
      result.current.remember('m1', app)
      result.current.remember('m2', app)
      result.current.remember('m1', core)
    })
    expect(result.current.saved('m1')).toMatchObject(core)
    expect(result.current.saved('m2')).toMatchObject(app)
  })

  it('forgets the machine started on longest ago once there are too many', () => {
    const { result } = renderFolders()
    act(() => {
      for (let i = 1; i <= 20; i++) {
        result.current.remember(`m${i}`, app)
      }
      result.current.remember('m1', core)
      result.current.remember('m21', app)
    })
    expect(result.current.saved('m1')).toMatchObject(core)
    expect(result.current.saved('m2')).toBeUndefined()
    expect(result.current.saved('m3')).toMatchObject(app)
    expect(result.current.saved('m21')).toMatchObject(app)
  })
})

describe('useStartAccountPreference', () => {
  it('keeps an account per machine', () => {
    const { result, rerender } = renderHook(
      ({ machine }: { machine: string | undefined }) =>
        useStartAccountPreference(
          useState<Record<string, string>>({ m2: 'home' }),
          machine
        ),
      { initialProps: { machine: 'm1' as string | undefined } }
    )
    expect(result.current.saved).toBeUndefined()
    act(() => result.current.remember('work'))
    expect(result.current.saved).toBe('work')
    rerender({ machine: 'm2' })
    expect(result.current.saved).toBe('home')
    rerender({ machine: undefined })
    act(() => result.current.remember('lost'))
    expect(result.current.saved).toBeUndefined()
  })

  it('reads a value that is not an account as none', () => {
    const { result } = renderHook(() =>
      useStartAccountPreference(
        useState({ m1: 7 } as unknown as Record<string, string>),
        'm1'
      )
    )
    expect(result.current.saved).toBeUndefined()
  })
})

describe('useStartDefaultsFromSession', () => {
  function render(answer: () => Reply | Promise<Reply> = () => ({})) {
    const fake = fakeApi(answer)
    const api = createPwCodeApi(fake.client)
    const view = renderHook(() => {
      const mode = useState(startModePreference.fallback)
      const effort = useState(startEffortPreference.fallback)
      const account = useState<Record<string, string>>({ m2: 'home' })
      const agy = useState<Record<string, string>>({})
      const settings = api.useSessionSettings({
        machine: 'm1',
        sessionId: 's1',
        model: 'claude-code/sonnet',
        allocation: undefined,
        locked: false,
        live: true,
        onPatched: () => {},
        onError: () => {},
        ...useStartDefaultsFromSession(
          { mode, effort, account, antigravityAccount: agy },
          'm1'
        ),
      })
      return {
        settings,
        mode: mode[0],
        effort: effort[0],
        account: account[0],
        antigravityAccount: agy[0],
      }
    })
    return { ...fake, ...view }
  }

  it('makes a mode or effort picked in a session where new ones start, as it is picked', () => {
    const { result } = render(() => new Promise<Reply>(() => {}))
    act(() => result.current.settings.setMode('read-only'))
    act(() => result.current.settings.effort.onChange('high'))
    expect(result.current.mode).toBe('read-only')
    expect(result.current.effort).toBe('high')
    act(() => result.current.settings.setMode('bypass-permissions'))
    expect(result.current.mode).toBe('read-only')
  })

  it("keeps an Antigravity account apart from the machine's Claude Code one", async () => {
    const { result } = render()
    act(() => result.current.settings.antigravityAccount.onChange('work'))
    await waitFor(() =>
      expect(result.current.antigravityAccount).toEqual({ m1: 'work' })
    )
    expect(result.current.account).toEqual({ m2: 'home' })
  })

  it("keeps an account for the session's machine once the machine takes it", async () => {
    const { result, answer } = render()
    act(() => result.current.settings.account.onChange('work'))
    await waitFor(() =>
      expect(result.current.account).toEqual({ m1: 'work', m2: 'home' })
    )
    answer(() => ({ status: 409, body: { code: 'conflict' } }))
    act(() => result.current.settings.account.onChange('spare'))
    await waitFor(() =>
      expect(result.current.settings.account.value).toBeUndefined()
    )
    expect(result.current.account).toEqual({ m1: 'work', m2: 'home' })
  })
})

describe('useLastModelPreference', () => {
  it('keeps the platform allocation through a Claude pick, for the next platform model', () => {
    const { result } = renderHook(() =>
      useLastModelPreference(useState(lastModelPreference.fallback))
    )
    act(() => result.current.remember('org:openai/gpt-5', 'research'))
    act(() => result.current.remember('claude-code/sonnet', ''))
    expect(result.current.last).toEqual({
      model: 'claude-code/sonnet',
      allocation: 'research',
    })
    act(() => result.current.remember('org:openai/gpt-5', 'misc'))
    expect(result.current.last).toEqual({
      model: 'org:openai/gpt-5',
      allocation: 'misc',
    })
  })
})
