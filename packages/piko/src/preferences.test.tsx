// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import { useState } from 'react'
import {
  chatModelPreference,
  foldedGroupsPreference,
  lastModelPreference,
  preferenceKey,
  sessionGroupsPreference,
  startAccountPreference,
  startEffortPreference,
  startMachinePreference,
  startModePreference,
  useLastModelPreference,
  useStartAccountPreference,
  useStartEffortPreference,
  useStartMachinePreference,
  useStartModePreference,
} from './preferences'

describe('the keys every client keeps pw code choices under', () => {
  it('are the ones already saved in accounts', () => {
    expect(
      [
        startModePreference,
        startEffortPreference,
        startMachinePreference,
        startAccountPreference,
        lastModelPreference,
        chatModelPreference,
        foldedGroupsPreference,
        sessionGroupsPreference('u1'),
      ].map(p => [p.key, p.fallback])
    ).toEqual([
      ['agents:startMode', 'auto'],
      ['agents:startEffort', ''],
      ['agents:startMachine', ''],
      ['agents:startAccount', {}],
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
