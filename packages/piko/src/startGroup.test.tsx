// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import en from './locales/en'
import type { PwCodeMachine } from './machine'
import type { SessionGroup } from './sessionGroups'
import { useStartGroup } from './startGroup'

type Machine = Pick<PwCodeMachine, 'name' | 'sessionGroups'>

const groups: SessionGroup[] = [
  { id: 'g-1', name: 'Infra' },
  { id: 'g-2', name: 'Frontend' },
]

function wrapper({ children }: { children: ReactNode }) {
  return (
    <IntlProvider locale='en' timeZone='UTC' messages={en}>
      {children}
    </IntlProvider>
  )
}

interface Props {
  groups: SessionGroup[]
  machine: Machine | undefined
}

function startGroup(machine: Machine | undefined) {
  return renderHook(
    ({ groups, machine }: Props) => useStartGroup(groups, machine),
    { wrapper, initialProps: { groups, machine } as Props }
  )
}

describe('useStartGroup', () => {
  it('starts in no group until one is picked, and in none again once it is cleared', () => {
    const { result } = startGroup({ name: 'mac-studio', sessionGroups: true })
    expect(result.current.groups).toBe(groups)
    expect(result.current.group).toBeUndefined()
    expect(result.current.blocked).toBeUndefined()
    act(() => result.current.pick('g-2'))
    expect(result.current.group).toEqual({ id: 'g-2', name: 'Frontend' })
    act(() => result.current.pick(null))
    expect(result.current.group).toBeUndefined()
  })

  it('opens on the group of an earlier start, until another is picked', () => {
    const { result } = renderHook(
      () =>
        useStartGroup(
          groups,
          { name: 'mac-studio', sessionGroups: true },
          { group: 'g-2' }
        ),
      { wrapper }
    )
    expect(result.current.group?.id).toBe('g-2')
    act(() => result.current.pick(null))
    expect(result.current.group).toBeUndefined()
  })

  it('takes none on a machine whose pw predates groups, and says why', () => {
    const { result } = startGroup({ name: 'mac-studio', sessionGroups: false })
    act(() => result.current.pick('g-1'))
    expect(result.current.group).toBeUndefined()
    expect(result.current.blocked).toBe(
      'Update pw on mac-studio to keep its sessions in groups'
    )
  })

  it('keeps the pick for a machine that takes groups once one is chosen', () => {
    const { result, rerender } = startGroup({
      name: 'old-box',
      sessionGroups: false,
    })
    act(() => result.current.pick('g-1'))
    rerender({ groups, machine: { name: 'mac-studio', sessionGroups: true } })
    expect(result.current.blocked).toBeUndefined()
    expect(result.current.group).toEqual({ id: 'g-1', name: 'Infra' })
  })

  it('blocks nothing before a machine is chosen', () => {
    const { result } = startGroup(undefined)
    act(() => result.current.pick('g-1'))
    expect(result.current.blocked).toBeUndefined()
    expect(result.current.group).toEqual({ id: 'g-1', name: 'Infra' })
  })

  it('starts in none once the picked group is deleted', () => {
    const machine = { name: 'mac-studio', sessionGroups: true }
    const { result, rerender } = startGroup(machine)
    act(() => result.current.pick('g-1'))
    rerender({ groups: groups.slice(1), machine })
    expect(result.current.group).toBeUndefined()
  })
})
