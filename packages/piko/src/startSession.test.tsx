// @vitest-environment jsdom
import type { PermissionMode } from '@parallelworks/ui/ai/headless'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createTranslator, IntlProvider } from 'use-intl'
import { createPwCodeApi } from './createPwCodeApi'
import en from './locales/en'
import type { PwCodeTranslator } from './messages'
import type { PwCodeStartFolders } from './preferences'
import {
  type PwCodeStartPlace,
  type PwCodeStartProgress,
  startControls,
  startingMode,
  startMachines,
  startProgressMessage,
  startProgressWord,
  startTarget,
  useStartLocation,
  useStartModel,
  useStartPermissionMode,
  useStartSession,
  useStartStays,
} from './startSession'
import type { PwCodeImageRef } from './types'
import type { PwCodeImagesSaving, PwCodeSavedImage } from './useComposerImages'
import { sessionLabel } from './wording'

type Machine = Schemas['AgentMachine']
type Session = Schemas['AgentSession']

const machine = (over: Partial<Machine> = {}): Machine => ({
  id: 'm1',
  name: 'mac-studio',
  kind: 'local',
  owner: 'carol',
  status: 'connected',
  remoteStart: true,
  remoteMaxPermissionMode: 'accept-edits',
  claudeCodeAllowed: false,
  ...over,
})

const session = (over: Partial<Session> = {}): Session => ({
  machineId: 'm1',
  id: 'a',
  name: '',
  preview: '',
  createdAt: '2026-11-12T10:00:00Z',
  updatedAt: '2026-11-12T10:05:00Z',
  workspace: '/home/carol/core',
  model: 'sonnet',
  status: 'idle',
  messages: 1,
  ...over,
})

const ids = (machines: { id: string }[]) => machines.map(m => m.id)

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

describe('startMachines', () => {
  it('offers the machines that let a session start, computers first', () => {
    const { startable } = startMachines([
      machine({ id: 'cluster', kind: 'cloud' }),
      machine({ id: 'laptop' }),
      machine({ id: 'closed', remoteStart: false }),
      machine({ id: 'away', status: 'unreachable' }),
    ])
    expect(ids(startable)).toEqual(['laptop', 'cluster'])
  })

  // A resource with no agent on it is one the reader has not touched.
  it('lists the machines not answering, but not one never set up', () => {
    const { down } = startMachines([
      machine({ id: 'cluster', kind: 'cloud', status: 'unreachable' }),
      machine({ id: 'laptop', status: 'no_daemon' }),
      machine({ id: 'untouched', kind: 'cloud', status: 'no_agent' }),
      machine({ id: 'up' }),
    ])
    expect(ids(down)).toEqual(['laptop', 'cluster'])
  })

  // A computer reconnecting is back within seconds, so it stays in the menu, with what it is doing.
  it('lists a computer that is reconnecting beside those not answering', () => {
    const { startable, down, closed } = startMachines([
      machine({ id: 'laptop', status: 'reconnecting' }),
      machine({ id: 'up' }),
    ])
    expect(ids(startable)).toEqual(['up'])
    expect(ids(down)).toEqual(['laptop'])
    expect(closed).toEqual([])
  })

  it('puts the workspace before every other machine', () => {
    const workspace = machine({ id: 'workspace', kind: 'workspace' })
    const { startable, down } = startMachines([
      machine({ id: 'cluster', kind: 'cloud' }),
      machine({ id: 'laptop' }),
      workspace,
      { ...workspace, id: 'starting', status: 'unreachable' },
      machine({ id: 'away', status: 'unreachable' }),
    ])
    expect(ids(startable)).toEqual(['workspace', 'laptop', 'cluster'])
    expect(ids(down)).toEqual(['starting', 'away'])
  })
})

describe('startingMode', () => {
  const every = [
    'read-only',
    'accept-edits',
    'auto',
    'bypass-permissions',
  ] satisfies Machine['permissionModes']

  it('keeps a mode the machine allows', () => {
    expect(startingMode('read-only', machine({ permissionModes: every }))).toBe(
      'read-only'
    )
  })

  it("stops at the machine's ceiling", () => {
    expect(
      startingMode('bypass-permissions', machine({ permissionModes: every }))
    ).toBe('accept-edits')
  })

  it('never widens to bypass on a machine too old for auto', () => {
    expect(
      startingMode(
        'auto',
        machine({ remoteMaxPermissionMode: 'bypass-permissions' })
      )
    ).toBe('accept-edits')
  })
})

describe('useStartLocation', () => {
  const sessions = [
    session({ id: 'a', workspace: '/home/carol/core' }),
    session({
      id: 'b',
      workspace: '/home/carol/docs',
      updatedAt: '2026-11-12T09:00:00Z',
    }),
    session({ id: 'c', machineId: 'm2', workspace: '/srv/app' }),
  ]
  const m1 = machine()
  const m2 = machine({ id: 'm2', name: 'dev-box', kind: 'cloud' })

  const renderLocation = (machines: Machine[]) =>
    renderHook(
      ({ machines }: { machines: Machine[] }) =>
        useStartLocation(machines, sessions),
      { initialProps: { machines } }
    )

  it('starts on the only machine that allows it, in its newest directory', () => {
    const { result } = renderLocation([m1])
    expect(result.current.machine).toBe(m1)
    expect(result.current.directories.map(d => d.path)).toEqual([
      '/home/carol/core',
      '/home/carol/docs',
    ])
    expect(result.current.directory).toBe('/home/carol/core')
  })

  it('can grant paths on a daemon that predates browsing, but not one that refuses remote --add-dir', () => {
    const { result, rerender } = renderLocation([
      { ...m1, pwVersion: 'v7.139.0' },
    ])
    expect(result.current.canAddDirectory).toBe(false)
    rerender({ machines: [{ ...m1, pwVersion: 'v7.140.0' }] })
    expect(result.current.canAddDirectory).toBe(true)
    act(() => result.current.addDirectory('../docs'))
    expect(result.current.addDirs).toEqual(['/home/carol/docs'])
    act(() => result.current.pickDirectory('/another/project'))
    expect(result.current.addDirs).toEqual(['/home/carol/docs'])
  })

  it('keeps additional folders separate from the workspace and on their machine', () => {
    const { result, rerender } = renderLocation([{ ...m1, directories: true }])
    act(() => {
      result.current.addDirectory('/home/carol/core')
      result.current.addDirectory('/home/carol/docs')
      result.current.addDirectory('/home/carol/docs')
      result.current.addDirectory('/shared data')
    })
    expect(result.current.directory).toBe('/home/carol/core')
    expect(result.current.addDirs).toEqual(['/home/carol/docs', '/shared data'])
    act(() => result.current.pickDirectory('/home/carol/docs'))
    expect(result.current.addDirs).toEqual(['/shared data'])
    act(() => result.current.removeDirectory('/shared data'))
    expect(result.current.addDirs).toEqual([])
    act(() => result.current.addDirectory('/home/carol/core'))
    rerender({
      machines: [
        { ...m1, directories: true },
        { ...m2, directories: true },
      ],
    })
    act(() => result.current.pickMachine('m2'))
    expect(result.current.addDirs).toEqual([])
  })

  it('needs a machine picked when several allow it', () => {
    const { result } = renderLocation([m1, m2])
    expect(result.current.machine).toBeUndefined()
    expect(result.current.directory).toBe('')
    act(() => result.current.pickMachine('m2'))
    expect(result.current.machine).toBe(m2)
    expect(result.current.directory).toBe('/srv/app')
  })

  it('starts in the workspace when nothing was picked, at its home', () => {
    const workspace = machine({
      id: 'workspace',
      kind: 'workspace',
      home: '/home/carol',
    })
    const { result } = renderLocation([m1, m2, workspace])
    expect(result.current.machine).toBe(workspace)
    expect(result.current.directories).toEqual([])
    expect(result.current.directory).toBe('/home/carol')
    act(() => result.current.pickMachine('m1'))
    expect(result.current.directory).toBe('/home/carol/core')
  })

  it('waits for the workspace while it starts, rather than starting elsewhere', () => {
    const starting = machine({
      id: 'workspace',
      kind: 'workspace',
      status: 'starting',
      remoteStart: false,
    })
    const { result, rerender } = renderLocation([m1, starting])
    expect(result.current.machine).toBeUndefined()
    expect(result.current.pending).toBe(starting)

    rerender({
      machines: [
        m1,
        {
          ...starting,
          status: 'connected',
          remoteStart: true,
          home: '/home/carol',
        },
      ],
    })
    expect(result.current.machine?.id).toBe('workspace')
    expect(result.current.pending).toBeUndefined()
    expect(result.current.directory).toBe('/home/carol')
  })

  it('waits for the workspace while it starts when the machine picked last time is not answering', () => {
    const starting = machine({
      id: 'workspace',
      kind: 'workspace',
      status: 'starting',
      remoteStart: false,
    })
    const { result } = renderHook(() =>
      useStartLocation([m1, starting], sessions, {
        saved: 'away',
        remember: vi.fn(),
      })
    )
    expect(result.current.machine).toBeUndefined()
    expect(result.current.pending).toBe(starting)
  })

  it('starts on another machine picked, even while the workspace starts', () => {
    const starting = machine({
      id: 'workspace',
      kind: 'workspace',
      status: 'starting',
      remoteStart: false,
    })
    const { result } = renderHook(() =>
      useStartLocation([m1, starting], sessions, {
        saved: 'm1',
        remember: vi.fn(),
      })
    )
    expect(result.current.machine).toBe(m1)
    expect(result.current.pending).toBeUndefined()
  })

  it('waits for the computer picked while it reconnects, keeping the folder typed for it', () => {
    const workspace = machine({
      id: 'workspace',
      kind: 'workspace',
      home: '/home/carol',
    })
    const { result, rerender } = renderLocation([m1, workspace])
    act(() => result.current.pickMachine('m1'))
    act(() => result.current.typeDirectory('/home/carol/new'))

    const reconnecting = machine({ status: 'reconnecting', remoteStart: false })
    rerender({ machines: [reconnecting, workspace] })
    expect(result.current.machine).toBeUndefined()
    expect(result.current.pending).toBe(reconnecting)

    rerender({ machines: [m1, workspace] })
    expect(result.current.machine).toBe(m1)
    expect(result.current.directory).toBe('/home/carol/new')
  })

  it('waits for the only computer it was on while it reconnects, though none was picked', () => {
    const { result, rerender } = renderLocation([m1])
    act(() => result.current.typeDirectory('/home/carol/new'))

    const reconnecting = machine({ status: 'reconnecting', remoteStart: false })
    rerender({ machines: [reconnecting] })
    expect(result.current.machine).toBeUndefined()
    expect(result.current.pending).toBe(reconnecting)

    rerender({ machines: [m1] })
    expect(result.current.machine).toBe(m1)
    expect(result.current.directory).toBe('/home/carol/new')
  })

  it('waits for the computer picked while it reconnects, though it read as down a moment before', () => {
    const workspace = machine({ id: 'workspace', kind: 'workspace' })
    const { result, rerender } = renderLocation([m1, workspace])
    act(() => result.current.pickMachine('m1'))

    const down = machine({ status: 'unreachable', remoteStart: false })
    rerender({ machines: [down, workspace] })
    expect(result.current.machine).toBeUndefined()
    expect(result.current.pending).toBe(down)
    expect(result.current.holdsFor).toBeUndefined()

    const reconnecting = machine({ status: 'reconnecting', remoteStart: false })
    rerender({ machines: [reconnecting, workspace] })
    expect(result.current.machine).toBeUndefined()
    expect(result.current.pending).toBe(reconnecting)
    expect(result.current.holdsFor).toBe('m1')
  })

  describe('once its machine goes away', () => {
    const laptop = machine({ directories: true, home: '/home/carol' })
    const workspace = machine({
      id: 'workspace',
      kind: 'workspace',
      directories: true,
      home: '/home/work',
    })
    const bare = (status: Machine['status']) =>
      machine({ status, remoteStart: false })
    const saved = { saved: 'm1', remember: () => {} }
    const renderSaved = (machines: Machine[], attached = false) =>
      renderHook(
        (props: { machines: Machine[]; attached: boolean }) => {
          const location = useStartLocation(props.machines, sessions, saved)
          useStartStays(location, props.attached)
          return location
        },
        { initialProps: { machines, attached } }
      )

    it.each([
      ['reconnects', [bare('reconnecting'), workspace], 'm1'],
      ['is down', [bare('unreachable'), workspace], undefined],
      ['leaves the listing', [workspace], undefined],
    ])(
      'waits with its folders while it %s, and goes on there once it is back',
      (_case, away, holdsFor) => {
        const { result, rerender } = renderSaved([laptop, workspace])
        act(() => result.current.pickDirectory('/home/carol/new'))
        act(() => result.current.addDirectory('/shared'))
        const recent = result.current.directories

        rerender({ machines: away, attached: false })
        expect(result.current.machine).toBeUndefined()
        expect(result.current.pending?.id).toBe('m1')
        expect(result.current.holdsFor).toBe(holdsFor)
        expect(result.current.shown).toBe(laptop)
        expect(result.current.directory).toBe('/home/carol/new')
        expect(result.current.addDirs).toEqual(['/shared'])
        expect(result.current.directories).toBe(recent)

        act(() => result.current.addDirectory('/added-while-away'))
        rerender({ machines: [laptop, workspace], attached: false })
        expect(result.current.machine).toBe(laptop)
        expect(result.current.pending).toBeUndefined()
        expect(result.current.directory).toBe('/home/carol/new')
        expect(result.current.addDirs).toEqual(['/shared', '/added-while-away'])
      }
    )

    it('moves to another machine only when that one is picked', () => {
      const { result, rerender } = renderSaved([laptop, workspace])
      act(() => result.current.addDirectory('/shared'))
      rerender({
        machines: [bare('unreachable'), workspace],
        attached: false,
      })
      act(() => result.current.pickMachine('workspace'))
      expect(result.current.machine).toBe(workspace)
      expect(result.current.pending).toBeUndefined()
      expect(result.current.directory).toBe('/home/work')
      expect(result.current.addDirs).toEqual([])
      rerender({ machines: [laptop, workspace], attached: false })
      expect(result.current.machine).toBe(workspace)
    })

    it.each<[string, Machine, Machine[]]>([
      [
        'a computer that turned starting off',
        laptop,
        [machine({ remoteStart: false })],
      ],
      ['a cluster that was deleted', { ...laptop, kind: 'cloud' }, []],
      [
        'a sandbox that stopped',
        { ...laptop, kind: 'pod' },
        [{ ...bare('stopped'), kind: 'pod' }],
      ],
    ])(
      'asks for a machine after %s, rather than wait or move',
      (_case, on, after) => {
        const { result, rerender } = renderSaved([on, workspace])
        expect(result.current.machine).toBe(on)
        rerender({ machines: [...after, workspace], attached: false })
        expect(result.current.machine).toBeUndefined()
        expect(result.current.pending).toBeUndefined()
        expect(result.current.shown).toBeUndefined()
      }
    )

    describe('when the screen is closed and opened again', () => {
      const reopen = (
        place: PwCodeStartPlace<Machine> | undefined,
        machines: Machine[]
      ) =>
        renderHook(
          (props: { machines: Machine[] }) =>
            useStartLocation(props.machines, sessions, saved, place),
          { initialProps: { machines } }
        )

      it.each([
        ['reconnects', [bare('reconnecting'), workspace]],
        ['is down', [bare('unreachable'), workspace]],
        ['has left the listing', [workspace]],
      ])(
        'still waits for a computer that %s, with its folders',
        (_case, away) => {
          const left = renderSaved([laptop, workspace])
          act(() => left.result.current.pickDirectory('/home/carol/new'))
          act(() => left.result.current.addDirectory('/shared'))
          const { place } = left.result.current
          left.unmount()

          const { result, rerender } = reopen(place, [])
          expect(result.current.machine).toBeUndefined()
          expect(result.current.pending).toBeUndefined()
          expect(result.current.place).toEqual(place)

          rerender({ machines: away })
          expect(result.current.machine).toBeUndefined()
          expect(result.current.pending?.id).toBe('m1')
          expect(result.current.shown).toBe(laptop)
          expect(result.current.directory).toBe('/home/carol/new')
          expect(result.current.addDirs).toEqual(['/shared'])

          rerender({ machines: [laptop, workspace] })
          expect(result.current.machine).toBe(laptop)
          expect(result.current.directory).toBe('/home/carol/new')
          expect(result.current.addDirs).toEqual(['/shared'])
        }
      )

      it('asks for a machine, rather than move, once the one it was on is gone for good', () => {
        const cluster = { ...laptop, kind: 'cloud' as const }
        const left = renderSaved([cluster, workspace])
        const { result } = reopen(left.result.current.place, [workspace])
        expect(result.current.machine).toBeUndefined()
        expect(result.current.pending).toBeUndefined()
        expect(result.current.place?.machine).toBe('m1')
      })

      it('does not wait for a computer that turned starting off before it dropped', () => {
        const left = renderSaved([laptop, workspace], true)
        left.rerender({
          machines: [machine({ remoteStart: false }), workspace],
          attached: true,
        })
        const { result, rerender } = reopen(left.result.current.place, [
          bare('reconnecting'),
          workspace,
        ])
        expect(result.current.machine).toBeUndefined()
        expect(result.current.pending).toBeUndefined()
        rerender({ machines: [laptop, workspace] })
        expect(result.current.machine).toBe(laptop)
        expect(result.current.place?.closed).toBe(false)
      })
    })

    it('keeps waiting for a computer an image was attached for, though it leaves the listing before it ever answers', () => {
      const { result, rerender } = renderSaved(
        [bare('reconnecting'), workspace],
        true
      )
      expect(result.current.pending?.id).toBe('m1')
      rerender({ machines: [workspace], attached: true })
      expect(result.current.machine).toBeUndefined()
      expect(result.current.pending).toMatchObject({
        id: 'm1',
        name: 'mac-studio',
        status: 'unreachable',
      })
      rerender({ machines: [laptop, workspace], attached: true })
      expect(result.current.machine).toBe(laptop)
    })

    it('waits for the workspace picked last time once it starts, though it read as down at first', () => {
      const asleep = (status: Machine['status']) => ({
        ...workspace,
        status,
        remoteStart: false,
      })
      const { result, rerender } = renderHook(
        ({ machines }: { machines: Machine[] }) =>
          useStartLocation(machines, sessions, {
            saved: 'workspace',
            remember: () => {},
          }),
        { initialProps: { machines: [laptop, asleep('unreachable')] } }
      )
      expect(result.current.machine).toBe(laptop)
      rerender({ machines: [laptop, asleep('starting')] })
      expect(result.current.machine).toBeUndefined()
      expect(result.current.holdsFor).toBe('workspace')
    })

    it('moves to the machine picked last time once it answers, unless an image or a folder keeps it', () => {
      const back = { machines: [laptop, workspace] }
      const untouched = renderSaved([bare('unreachable'), workspace])
      expect(untouched.result.current.machine).toBe(workspace)
      untouched.rerender({ ...back, attached: false })
      expect(untouched.result.current.machine).toBe(laptop)

      const image = renderSaved([], true)
      image.rerender({
        machines: [bare('unreachable'), workspace],
        attached: true,
      })
      image.rerender({ ...back, attached: true })
      expect(image.result.current.machine).toBe(workspace)

      const folder = renderSaved([bare('unreachable'), workspace])
      act(() => folder.result.current.addDirectory('/shared'))
      folder.rerender({ ...back, attached: false })
      expect(folder.result.current.machine).toBe(workspace)
      expect(folder.result.current.addDirs).toEqual(['/shared'])
    })
  })

  it('starts elsewhere once the computer picked is not back from reconnecting', () => {
    const workspace = machine({ id: 'workspace', kind: 'workspace' })
    const { result, rerender } = renderHook(
      ({ machines }: { machines: Machine[] }) =>
        useStartLocation(machines, sessions, {
          saved: 'm1',
          remember: vi.fn(),
        }),
      {
        initialProps: {
          machines: [
            machine({ status: 'reconnecting', remoteStart: false }),
            workspace,
          ],
        },
      }
    )
    expect(result.current.pending?.id).toBe('m1')

    rerender({
      machines: [
        machine({ status: 'unreachable', remoteStart: false }),
        workspace,
      ],
    })
    expect(result.current.pending).toBeUndefined()
    expect(result.current.machine).toBe(workspace)
  })

  it('does not wait for the computer picked last time while it reconnects when it answered without letting a session start', () => {
    const workspace = machine({ id: 'workspace', kind: 'workspace' })
    const { result, rerender } = renderHook(
      ({ machines }: { machines: Machine[] }) =>
        useStartLocation(machines, sessions, {
          saved: 'm1',
          remember: vi.fn(),
        }),
      {
        initialProps: {
          machines: [machine({ remoteStart: false }), workspace],
        },
      }
    )
    expect(result.current.machine).toBe(workspace)
    act(() => result.current.typeDirectory('/home/carol/new'))

    rerender({
      machines: [
        machine({ status: 'reconnecting', remoteStart: false }),
        workspace,
      ],
    })
    expect(result.current.pending).toBeUndefined()
    expect(result.current.machine).toBe(workspace)
    expect(result.current.directory).toBe('/home/carol/new')
  })

  it('skips a reconnecting saved computer when the last listing had remote start off', () => {
    const workspace = machine({ id: 'workspace', kind: 'workspace' })
    const { result } = renderHook(() =>
      useStartLocation(
        [
          machine({
            status: 'reconnecting',
            remoteStart: false,
            pwVersion: '2.7.1',
          }),
          workspace,
        ],
        sessions,
        { saved: 'm1', remember: vi.fn() }
      )
    )
    expect(result.current.pending).toBeUndefined()
    expect(result.current.machine).toBe(workspace)
  })

  it('starts on the machine picked last time, and remembers a new pick', () => {
    const remember = vi.fn()
    const { result } = renderHook(() =>
      useStartLocation([m1, m2], sessions, { saved: 'm2', remember })
    )
    expect(result.current.machine).toBe(m2)
    expect(result.current.directory).toBe('/srv/app')
    act(() => result.current.pickMachine('m1'))
    expect(result.current.machine).toBe(m1)
    expect(remember).toHaveBeenCalledWith('m1')
  })

  it('needs a pick when the machine picked last time cannot start one', () => {
    const { result } = renderHook(() =>
      useStartLocation(
        [m1, m2, machine({ id: 'm3', remoteStart: false })],
        sessions,
        { saved: 'm3', remember: () => {} }
      )
    )
    expect(result.current.machine).toBeUndefined()
  })

  it('takes a recent directory picked', () => {
    const { result } = renderLocation([m1])
    act(() => result.current.pickDirectory('/home/carol/docs'))
    expect(result.current.directory).toBe('/home/carol/docs')
    expect(result.current.typing).toBe(false)
  })

  // Falling back to a recent directory would refill the field as it empties.
  it('keeps a typed directory even once it is emptied', () => {
    const { result } = renderLocation([m1])
    act(() => result.current.typeDirectory('/x'))
    expect(result.current.directory).toBe('/x')
    expect(result.current.typing).toBe(true)
    act(() => result.current.typeDirectory(''))
    expect(result.current.directory).toBe('')
  })

  it('starts typing empty, and keeps what was typed when asked again', () => {
    const { result } = renderLocation([m1])
    act(() => result.current.typeOtherDirectory())
    expect(result.current.directory).toBe('')
    act(() => result.current.typeDirectory('/home/carol/new'))
    act(() => result.current.typeOtherDirectory())
    expect(result.current.directory).toBe('/home/carol/new')
  })

  describe('on a machine started on before', () => {
    const mac = { ...m1, directories: true }
    const box = { ...m2, directories: true }
    const lastFolders: Record<string, PwCodeStartFolders> = {
      m1: {
        directory: '/home/carol/docs',
        addDirs: ['/home/carol/ui', '/home/carol/piko'],
      },
    }
    const renderLast = (
      machines: Machine[],
      place?: PwCodeStartPlace<Machine>
    ) =>
      renderHook(
        (props: {
          machines: Machine[]
          last: Record<string, PwCodeStartFolders>
        }) =>
          useStartLocation(
            props.machines,
            sessions,
            { saved: 'm1', remember: () => {} },
            place,
            { saved: id => props.last[id] }
          ),
        { initialProps: { machines, last: lastFolders } }
      )

    it('opens on the folders it last started in, over the newest one', () => {
      const { result } = renderLast([mac, box])
      expect(result.current.directory).toBe('/home/carol/docs')
      expect(result.current.addDirs).toEqual([
        '/home/carol/ui',
        '/home/carol/piko',
      ])
    })

    it('opens on them once the machines and the saved folders load', () => {
      const { result, rerender } = renderLast([])
      expect(result.current.addDirs).toEqual([])
      rerender({ machines: [mac, box], last: {} })
      expect(result.current.directory).toBe('/home/carol/core')
      expect(result.current.addDirs).toEqual([])
      rerender({ machines: [mac, box], last: lastFolders })
      expect(result.current.directory).toBe('/home/carol/docs')
      expect(result.current.addDirs).toHaveLength(2)
    })

    it('keeps the added ones when the directory is picked before they load', () => {
      const { result, rerender } = renderLast([mac, box])
      rerender({ machines: [mac, box], last: {} })
      act(() => result.current.pickDirectory('/home/carol/other'))
      expect(result.current.place?.addDirs).toBeUndefined()
      rerender({ machines: [mac, box], last: lastFolders })
      expect(result.current.directory).toBe('/home/carol/other')
      expect(result.current.addDirs).toEqual([
        '/home/carol/ui',
        '/home/carol/piko',
      ])
    })

    it('adds to them and removes from them', () => {
      const { result } = renderLast([mac, box])
      act(() => {
        result.current.addDirectory('/shared')
        result.current.addDirectory('/other')
      })
      act(() => result.current.removeDirectory('/home/carol/ui'))
      expect(result.current.addDirs).toEqual([
        '/home/carol/piko',
        '/shared',
        '/other',
      ])
      act(() => result.current.pickDirectory('/home/carol/piko'))
      expect(result.current.directory).toBe('/home/carol/piko')
      expect(result.current.addDirs).toEqual(['/shared', '/other'])
    })

    it('leaves them on their machine, and brings them back with it', () => {
      const { result } = renderLast([mac, box])
      act(() => result.current.removeDirectory('/home/carol/ui'))
      act(() => result.current.pickMachine('m2'))
      expect(result.current.directory).toBe('/srv/app')
      expect(result.current.addDirs).toEqual([])
      act(() => result.current.pickMachine('m1'))
      expect(result.current.directory).toBe('/home/carol/docs')
      expect(result.current.addDirs).toHaveLength(2)
    })

    it('adds none where its piko no longer takes them', () => {
      const { result } = renderLast([m1])
      expect(result.current.canAddDirectory).toBe(false)
      expect(result.current.directory).toBe('/home/carol/docs')
      expect(result.current.addDirs).toEqual([])
    })

    it('opens again without the ones removed before the screen closed', () => {
      const left = renderLast([mac, box])
      const untouched = left.result.current.place
      act(() => left.result.current.removeDirectory('/home/carol/ui'))
      act(() => left.result.current.removeDirectory('/home/carol/piko'))
      const emptied = left.result.current.place
      left.unmount()
      expect(renderLast([mac], emptied).result.current.addDirs).toEqual([])
      expect(renderLast([mac], untouched).result.current.addDirs).toHaveLength(
        2
      )
    })

    it('stays on the machine a folder was removed on', () => {
      const away: Machine = { ...box, status: 'unreachable' }
      const { result, rerender } = renderHook(
        ({ machines }: { machines: Machine[] }) =>
          useStartLocation(
            machines,
            sessions,
            { saved: 'm2', remember: () => {} },
            undefined,
            { saved: id => lastFolders[id] }
          ),
        { initialProps: { machines: [mac, away] } }
      )
      expect(result.current.machine).toBe(mac)
      act(() => result.current.removeDirectory('/home/carol/ui'))
      rerender({ machines: [mac, box] })
      expect(result.current.machine).toBe(mac)
      expect(result.current.addDirs).toEqual(['/home/carol/piko'])
    })
  })

  describe('opening on an earlier start', () => {
    const draft = {
      machine: 'm2',
      directory: '/srv/other',
      addDirs: ['/shared'],
    }
    const box = { ...m2, directories: true }
    const renderDraft = (machines: Machine[]) =>
      renderHook(
        ({ machines }: { machines: Machine[] }) =>
          useStartLocation(
            machines,
            sessions,
            { saved: 'm1', remember: () => {} },
            draft
          ),
        { initialProps: { machines } }
      )

    it.each([
      ['with the machines listed', [m1, box]],
      ['before the machines are listed', []],
    ])('starts where it did %s', (_case, first) => {
      const { result, rerender } = renderDraft(first)
      rerender({ machines: [m1, box] })
      expect(result.current.machine?.id).toBe('m2')
      expect(result.current.directory).toBe('/srv/other')
      expect(result.current.addDirs).toEqual(['/shared'])
      act(() => result.current.pickMachine('m1'))
      expect(result.current.directory).toBe('/home/carol/core')
      expect(result.current.addDirs).toEqual([])
    })

    it('waits with its directories where its machine no longer answers', () => {
      const { result, rerender } = renderDraft([
        m1,
        { ...box, status: 'unreachable' },
      ])
      expect(result.current.machine).toBeUndefined()
      expect(result.current.pending?.id).toBe('m2')
      rerender({ machines: [m1, box] })
      expect(result.current.machine?.id).toBe('m2')
      expect(result.current.directory).toBe('/srv/other')
      expect(result.current.addDirs).toEqual(['/shared'])
    })
  })
})

describe('useStartPermissionMode', () => {
  // As in pw code, the host keeps no bypass, so a later session never starts in it unasked.
  const preference = (saved: PermissionMode) => {
    const kept = { saved }
    return {
      kept,
      saved,
      remember: (mode: PermissionMode) => {
        if (mode !== 'bypass-permissions') {
          kept.saved = mode
        }
      },
    }
  }
  const open = machine({
    remoteMaxPermissionMode: 'bypass-permissions',
    permissionModes: [
      'read-only',
      'accept-edits',
      'auto',
      'bypass-permissions',
    ],
  })

  it('starts in the saved mode, within what the machine allows', () => {
    const { result, rerender } = renderHook(
      ({ on }: { on: Machine }) =>
        useStartPermissionMode(preference('auto'), on),
      { initialProps: { on: open } }
    )
    expect(result.current.mode).toBe('auto')
    rerender({ on: machine() })
    expect(result.current.mode).toBe('accept-edits')
  })

  it('holds a pick for this start even where the host does not save it', () => {
    const saved = preference('read-only')
    const { result } = renderHook(() => useStartPermissionMode(saved, open))
    act(() => result.current.pick('bypass-permissions'))
    expect(result.current.mode).toBe('bypass-permissions')
    expect(saved.kept.saved).toBe('read-only')
    act(() => result.current.pick('auto'))
    expect(saved.kept.saved).toBe('auto')
  })

  it('opens on the mode of an earlier start, within what the machine allows', () => {
    const { result, rerender } = renderHook(
      ({ on }: { on: Machine }) =>
        useStartPermissionMode(preference('auto'), on, {
          mode: 'bypass-permissions',
        }),
      { initialProps: { on: open } }
    )
    expect(result.current.mode).toBe('bypass-permissions')
    rerender({ on: machine() })
    expect(result.current.mode).toBe('accept-edits')
  })

  it("bounds the picker by the machine's ceiling and the modes its piko takes", () => {
    const { result, rerender } = renderHook(
      ({ on }: { on: Machine | undefined }) =>
        useStartPermissionMode(preference('auto'), on),
      { initialProps: { on: open as Machine | undefined } }
    )
    expect(result.current).toMatchObject({
      ceiling: 'bypass-permissions',
      accepted: ['read-only', 'accept-edits', 'auto', 'bypass-permissions'],
    })
    rerender({ on: machine({ permissionModes: null }) })
    expect(result.current).toMatchObject({
      ceiling: 'accept-edits',
      accepted: ['read-only', 'accept-edits', 'bypass-permissions'],
    })
    rerender({ on: undefined })
    expect(result.current).toMatchObject({
      ceiling: undefined,
      accepted: ['read-only', 'accept-edits', 'bypass-permissions'],
    })
  })

  it('keeps plan out of the platform start picker even if the daemon lists it', () => {
    const saved = preference('plan')
    const { result } = renderHook(() =>
      useStartPermissionMode(saved, {
        ...open,
        permissionModes: ['read-only', 'plan', 'accept-edits'],
      })
    )
    expect(result.current.accepted).toEqual(['read-only', 'accept-edits'])
    expect(result.current.mode).toBe('read-only')
  })
})

describe('startProgressWord', () => {
  const words = createTranslator({
    locale: 'en',
    messages: en,
    namespace: 'agents',
  }) as unknown as PwCodeTranslator<'agents'>
  const image = (n: number) => ({
    key: `[Image #${n}]`,
    placeholder: `[Image #${n}]`,
    previewUrl: `blob:${n}`,
    mime: 'image/png',
    saved: true,
  })
  const progress: PwCodeStartProgress = {
    text: 'look',
    images: [image(1), image(2)],
    imageCount: 2,
    machine: 'mac-studio',
    step: 'creating',
    startedAt: '2026-12-09T10:00:00Z',
  }

  it('names the machine the session starts on, and the message goes to', () => {
    expect(startProgressWord(progress, words)).toBe(
      'Starting a session on mac-studio'
    )
    expect(startProgressWord({ ...progress, step: 'sending' }, words)).toBe(
      'Sending your message to mac-studio'
    )
  })

  it('says how much of the images has gone, once the host can say', () => {
    const saving = { ...progress, step: 'saving' as const }
    expect(startProgressWord(saving, words)).toBe('Uploading 2 images')
    expect(
      startProgressWord(
        {
          ...saving,
          images: [image(1)],
          imageCount: 1,
          saving: { sent: 512 * 1024, total: 2 * 1024 * 1024 },
        },
        words
      )
    ).toBe('Uploading the image: 512 KB of 2 MB')
  })
})

describe('startProgressMessage', () => {
  it('shows the first message with the images from the composer', () => {
    const message = startProgressMessage({
      text: 'look [Image #1]',
      images: [
        {
          key: '[Image #1]',
          placeholder: '[Image #1]',
          previewUrl: 'blob:shot',
          mime: 'image/jpeg',
          saved: false,
        },
      ],
    })
    expect(message).toMatchObject({
      role: 'user',
      content: 'look [Image #1]',
      attachments: [
        {
          id: '[Image #1]',
          previewUrl: 'blob:shot',
          contentType: 'image/jpeg',
        },
      ],
    })
  })
})

describe('startControls', () => {
  it('locks the model, effort, allocation, account and images while the session starts', () => {
    expect(startControls(machine(), true)).toEqual({
      disabled: {
        model: true,
        effort: true,
        allocation: true,
        account: true,
        accountChip: false,
        images: true,
      },
      canStart: true,
    })
  })

  it('leaves them free once a machine is chosen', () => {
    expect(startControls(machine(), false)).toEqual({
      disabled: {
        model: false,
        effort: false,
        allocation: false,
        account: false,
        accountChip: false,
        images: false,
      },
      canStart: true,
    })
  })

  it('holds the model, effort and account chip until a machine is chosen', () => {
    expect(startControls(undefined, false)).toEqual({
      disabled: {
        model: true,
        effort: true,
        allocation: false,
        account: false,
        accountChip: true,
        images: false,
      },
      canStart: false,
    })
  })

  it('reads no Claude models ahead on a machine that cannot start one', () => {
    expect(startControls(machine({ remoteStart: false }), false).canStart).toBe(
      false
    )
    expect(
      startControls(machine({ status: 'unreachable' }), false).canStart
    ).toBe(false)
  })
})

const claude = machine({ claudeInstalled: true, claudeCodeAllowed: true })
const hostModels = '/api/code/machines/m1/claude-code/models'
const hostAccounts = '/api/code/machines/m1/claude-code/accounts'
const agyModels = '/api/code/machines/m1/antigravity/models'
const agyAccounts = '/api/code/machines/m1/antigravity/accounts'
const NEON = 'acp/antigravity/gemini-4-neon'
const antigravity = machine({
  antigravityAllowed: true,
  antigravityInstalled: true,
  antigravityAccounts: true,
})

describe('useStartModel', () => {
  const gpt = { id: 'org:openai/gpt-5', name: 'GPT 5' }
  const glm = { id: 'zai/glm-5', name: 'GLM 5' }

  function renderModel(
    props: Partial<Parameters<typeof useStartModel>[1]> & {
      claudeModels?: { id: string }[]
      accounts?: { name: string }[] | null
      antigravityModels?: { id: string }[]
      antigravityAccounts?: { name: string }[]
    } = {}
  ) {
    const {
      claudeModels,
      accounts,
      antigravityModels,
      antigravityAccounts,
      ...rest
    } = props
    const remember = vi.fn()
    const lists: Record<string, unknown[] | null | undefined> = {
      [hostModels]: claudeModels,
      [hostAccounts]: accounts,
      [agyModels]: antigravityModels,
      [agyAccounts]: antigravityAccounts,
    }
    const fake = fakeApi(call => {
      if (!(call.path in lists)) {
        return { status: 404 }
      }
      const list = lists[call.path]
      return list ? { body: list } : new Promise(() => {})
    })
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(
      (over: Partial<Parameters<typeof useStartModel>[1]>) =>
        useStartModel(api, {
          machine: machine(),
          platform: { models: [gpt, glm], model: glm.id, allocation: null },
          last: {},
          account: { saved: undefined, remember },
          handedOff: false,
          ...rest,
          ...over,
        }),
      { wrapper, initialProps: {} }
    )
    return { ...fake, ...hook, remember }
  }

  it("starts on the host's selected model without a model picked before", () => {
    const { result } = renderModel({
      platform: { models: [gpt], model: gpt.id, allocation: 'research' },
    })
    expect(result.current.model).toBe(gpt.id)
    expect(result.current.allocation).toBe('research')
  })

  // An org model cannot start without the allocation that bills it.
  it('brings back the model last picked and the allocation it billed', () => {
    const { result } = renderModel({
      last: { model: gpt.id, allocation: 'research' },
    })
    expect(result.current.model).toBe(gpt.id)
    expect(result.current.allocation).toBe('research')
  })

  it('picks a model and account together and keeps the allocation for the next org model', () => {
    const { result, remember } = renderModel({
      machine: claude,
      last: { model: gpt.id, allocation: 'research' },
    })
    act(() => result.current.switchAccount('claude-code/opus', 'work'))
    expect(result.current).toMatchObject({
      model: 'claude-code/opus',
      account: 'work',
      pickedAccount: 'work',
      allocation: null,
    })
    act(() => result.current.switchAccount('carol:openai/gpt'))
    expect(result.current).toMatchObject({
      model: 'carol:openai/gpt',
      account: 'work',
      allocation: null,
    })
    act(() => result.current.switchAccount(gpt.id))
    expect(result.current.allocation).toBe('research')
    expect(remember).toHaveBeenCalledExactlyOnceWith('work')
  })

  it('picks an Antigravity model with its own account, remembered apart from Claude Code’s', () => {
    const rememberAntigravity = vi.fn()
    const { result, remember } = renderModel({
      machine: { ...antigravity, claudeInstalled: true },
      antigravityAccount: { saved: undefined, remember: rememberAntigravity },
    })
    act(() => result.current.switchAccount(NEON, 'work'))
    expect(result.current).toMatchObject({
      model: NEON,
      account: undefined,
      antigravityAccount: 'work',
      allocation: null,
    })
    act(() => result.current.pickAntigravityAccount('home'))
    expect(result.current.antigravityAccount).toBe('home')
    expect(rememberAntigravity.mock.calls).toEqual([['work'], ['home']])
    expect(remember).not.toHaveBeenCalled()
  })

  it('starts on the Antigravity account saved for the machine, reading its models', async () => {
    const { result, calls } = renderModel({
      machine: antigravity,
      last: { model: NEON },
      antigravityModels: [{ id: NEON }],
      antigravityAccount: { saved: 'work', remember: vi.fn() },
      antigravityAccounts: [{ name: 'default' }, { name: 'work' }],
    })
    await waitFor(() => expect(result.current.antigravityAccount).toBe('work'))
    await waitFor(() =>
      expect(calls).toContainEqual(
        expect.objectContaining({
          path: agyModels,
          query: expect.objectContaining({ account: 'work' }),
        })
      )
    )
    expect(result.current.model).toBe(NEON)
  })

  it('stays on Antigravity when the account changes to one whose plan leaves the model out', async () => {
    const ultra = 'acp/antigravity/ultra-only'
    const { result } = renderModel({
      machine: antigravity,
      platform: { models: [gpt], model: gpt.id, allocation: 'research' },
      antigravityModels: [{ id: NEON }],
    })
    act(() => result.current.switchAccount(ultra, 'work'))
    expect(result.current.model).toBe(ultra)
    act(() => result.current.pickAntigravityAccount('default'))
    await waitFor(() => expect(result.current.model).toBe(NEON))
    expect(result.current.allocation).toBeNull()
  })

  it('keeps what was picked while an account was being removed, here or for another target', () => {
    const remember = vi.fn()
    const { result, rerender } = renderModel({
      machine: antigravity,
      antigravityAccount: { saved: undefined, remember },
    })
    const fallBack = result.current.pickAntigravityAccount
    act(() => result.current.pickModel('user:mine/codex'))
    act(() => fallBack('default'))
    expect(result.current).toMatchObject({
      model: 'user:mine/codex',
      antigravityAccount: 'default',
    })

    const later = result.current.pickAntigravityAccount
    rerender({ target: 'elsewhere' })
    act(() => result.current.pickModel(gpt.id))
    act(() => later('default'))
    expect(result.current.model).toBe(gpt.id)
    expect(remember).toHaveBeenCalledTimes(2)
  })

  it('leaves a removed account once its removal ends, though another target showed meanwhile', () => {
    const { result, rerender } = renderModel({
      machine: antigravity,
      target: 'one',
    })
    act(() => result.current.switchAccount(NEON, 'work'))
    const fallBack = result.current.pickAntigravityAccount
    rerender({ target: 'two' })
    act(() => fallBack('default'))
    expect(result.current.antigravityAccount).toBeUndefined()
    rerender({ target: 'one' })
    expect(result.current).toMatchObject({
      model: NEON,
      antigravityAccount: 'default',
    })
  })

  it('stays on Antigravity when the plan leaves out the model last picked', async () => {
    const { result } = renderModel({
      machine: antigravity,
      last: { model: 'acp/antigravity/ultra-only', allocation: 'research' },
      platform: { models: [gpt], model: gpt.id, allocation: 'research' },
      antigravityModels: [{ id: NEON }],
    })
    await waitFor(() => expect(result.current.model).toBe(NEON))
    expect(result.current.allocation).toBeNull()
  })

  it('keeps a model picked on the account in use, which the picker may have read from a newer list', async () => {
    const { result, calls } = renderModel({
      machine: antigravity,
      antigravityModels: [{ id: NEON }],
    })
    act(() => result.current.pickModel('acp/antigravity/just-out'))
    await waitFor(() =>
      expect(calls.filter(c => c.path === agyModels)).toHaveLength(1)
    )
    await act(() => new Promise(resolve => setTimeout(resolve, 20)))
    expect(result.current.model).toBe('acp/antigravity/just-out')
  })

  it('leaves out a saved Antigravity account the machine no longer lists, or cannot list', async () => {
    const saved = { saved: 'gone', remember: vi.fn() }
    const gone = renderModel({
      machine: antigravity,
      antigravityAccount: saved,
      antigravityAccounts: [{ name: 'default' }],
    })
    await waitFor(() =>
      expect(gone.result.current.antigravityAccount).toBeUndefined()
    )
    const older = renderModel({
      machine: { ...antigravity, antigravityAccounts: false },
      antigravityAccount: saved,
    })
    expect(older.result.current.antigravityAccount).toBeUndefined()
    expect(older.calls.filter(c => c.path === agyAccounts)).toEqual([])
  })

  it('gives way when the platform no longer offers it', () => {
    const { result } = renderModel({
      last: { model: 'org:gone/model', allocation: 'research' },
    })
    expect(result.current.model).toBe(glm.id)
    expect(result.current.allocation).toBeNull()
  })

  it("keeps it while the platform's list loads", () => {
    const { result } = renderModel({
      last: { model: 'org:gone/model' },
      platform: { models: undefined, model: glm.id, allocation: null },
    })
    expect(result.current.model).toBe('org:gone/model')
  })

  it('leaves a chat handed off on the model it was talking to', () => {
    const { result } = renderModel({
      last: { model: gpt.id, allocation: 'research' },
      handedOff: true,
    })
    expect(result.current.model).toBe(glm.id)
  })

  describe('a Claude model', () => {
    const last = { model: 'claude-code/sonnet' }

    it('applies while the machine lists it, on the account saved there', async () => {
      const { result, calls } = renderModel({
        machine: claude,
        last,
        claudeModels: [{ id: 'claude-code/sonnet' }],
        accounts: [{ name: 'default' }, { name: 'work' }],
        account: { saved: 'work', remember: vi.fn() },
      })
      expect(result.current.model).toBe('claude-code/sonnet')
      await waitFor(() =>
        expect(calls.map(c => [c.path, c.query])).toEqual([
          [hostAccounts, { namesOnly: 'true' }],
          [hostModels, { account: 'work', refresh: 'false' }],
        ])
      )
      expect(result.current.model).toBe('claude-code/sonnet')
      expect(result.current.account).toBe('work')
    })

    it('gives way once the machine lists it no more', async () => {
      const { result } = renderModel({
        machine: claude,
        last,
        claudeModels: [{ id: 'claude-code/opus' }],
      })
      await waitFor(() => expect(result.current.model).toBe(glm.id))
    })

    it('gives way where Claude Code cannot run', () => {
      const { result, calls } = renderModel({ last })
      expect(result.current.model).toBe(glm.id)
      expect(calls).toEqual([])
    })
  })

  describe('an Antigravity model', () => {
    const last = { model: 'acp/antigravity/gemini-4-neon' }
    const agy = machine({ antigravityAllowed: true })

    it('applies while the machine lists it', async () => {
      const { result, calls } = renderModel({
        machine: agy,
        last,
        antigravityModels: [{ id: last.model }],
      })
      expect(result.current.model).toBe(last.model)
      await waitFor(() => expect(calls.map(c => c.path)).toEqual([agyModels]))
      expect(result.current.model).toBe(last.model)
    })

    it('gives way on a machine whose Antigravity CLI lists it not', async () => {
      const { result } = renderModel({
        machine: agy,
        last,
        antigravityModels: [],
      })
      await waitFor(() => expect(result.current.model).toBe(glm.id))
    })

    // The account list, read alongside, answering shows the model list was never asked for.
    it('gives way where Antigravity cannot run, asking the machine nothing of it', async () => {
      const { result, calls } = renderModel({
        machine: claude,
        last,
        antigravityModels: [{ id: last.model }],
        accounts: [{ name: 'default' }],
        account: { saved: 'work', remember: vi.fn() },
      })
      expect(result.current.model).toBe(glm.id)
      await waitFor(() => expect(result.current.account).toBeUndefined())
      expect(calls.map(c => c.path)).not.toContain(agyModels)
      expect(result.current.model).toBe(glm.id)
    })

    it('gives way for a new sandbox, which has no Antigravity CLI', () => {
      const { result, calls } = renderModel({
        machine: undefined,
        target: startTarget({}, { cluster: 'kind-dev', namespace: 'ml' }),
        last,
      })
      expect(result.current.model).toBe(glm.id)
      expect(calls).toEqual([])
    })
  })

  describe('the Claude Code account', () => {
    it('is the one saved for the machine while its list loads', () => {
      const { result } = renderModel({
        machine: claude,
        account: { saved: 'work', remember: vi.fn() },
      })
      expect(result.current.account).toBe('work')
    })

    // Starting on an account the machine no longer has would be refused.
    it('is dropped once the list lacks it, which is asked for again once', async () => {
      const { result, calls } = renderModel({
        machine: claude,
        accounts: [{ name: 'default' }],
        account: { saved: 'work', remember: vi.fn() },
      })
      await waitFor(() => expect(result.current.account).toBeUndefined())
      await waitFor(() => expect(calls).toHaveLength(2))
      expect(calls.every(c => c.path === hostAccounts)).toBe(true)
    })

    it('waits where Claude Code cannot run', () => {
      const { result, calls } = renderModel({
        account: { saved: 'work', remember: vi.fn() },
      })
      expect(result.current.account).toBeUndefined()
      expect(calls).toEqual([])
    })
  })

  it('holds picks for the machine they were made on', () => {
    const { result, rerender, remember } = renderModel({
      machine: claude,
      accounts: [{ name: 'default' }, { name: 'work' }],
    })
    act(() => result.current.pickModel(gpt.id))
    act(() => result.current.pickAllocation('research'))
    act(() => result.current.pickAccount('work'))
    expect(result.current).toMatchObject({
      model: gpt.id,
      allocation: 'research',
      account: 'work',
      pickedAccount: 'work',
    })
    expect(remember).toHaveBeenCalledWith('work')
    rerender({ machine: machine({ id: 'm2' }) })
    expect(result.current).toMatchObject({
      model: glm.id,
      allocation: null,
      account: undefined,
      pickedAccount: undefined,
    })
  })

  it('holds a pick made for a new sandbox, until another target is picked', () => {
    const teamA = startTarget({}, { cluster: 'kind-dev', namespace: 'team-a' })
    const { result, rerender } = renderModel({
      machine: undefined,
      target: teamA,
      handedOff: true,
    })
    act(() => result.current.pickModel(gpt.id))
    act(() => result.current.pickAllocation('research'))
    expect(result.current).toMatchObject({
      model: gpt.id,
      allocation: 'research',
    })
    rerender({ machine: undefined, target: teamA })
    expect(result.current.allocation).toBe('research')
    rerender({
      machine: undefined,
      target: startTarget({}, { cluster: 'kind-dev', namespace: 'ml' }),
    })
    expect(result.current).toMatchObject({ model: glm.id, allocation: null })
  })

  // A prompt held for the workspace starts once it answers, billed as picked.
  it('keeps a pick made while the workspace starts once it answers', () => {
    const workspace = machine({ id: 'ws' })
    const { result, rerender } = renderModel({
      machine: undefined,
      target: startTarget({ pending: workspace }),
      platform: { models: [gpt], model: gpt.id, allocation: null },
    })
    act(() => result.current.pickAllocation('research'))
    rerender({
      machine: workspace,
      target: startTarget({ machine: workspace }),
    })
    expect(result.current.allocation).toBe('research')
  })
})

describe('useStartSession', () => {
  const created = '/api/code/machines/m1/sessions'
  const messages = '/api/code/machines/m1/sessions/new-id/messages'
  const t = ((key: string) => key) as unknown as PwCodeTranslator<'agents'>

  function renderStart(
    props: Partial<Parameters<typeof useStartSession>[1]> = {},
    answer: (call: Call) => Reply = () => ({}),
    { reactStrictMode = false } = {}
  ) {
    const onStarted = vi.fn()
    const fake = fakeApi(call => {
      if (call.method === 'GET' && call.path === '/api/code/sessions') {
        return { body: { machines: [], sessions: [] } }
      }
      const answered = answer(call)
      if (answered.status || answered.body) {
        return answered
      }
      if (call.path === created) {
        return { body: { id: 'new-id' } }
      }
      return { body: { queued: false, turnId: 't1' } }
    })
    const api = createPwCodeApi(fake.client)
    let shown = true
    const hook = renderHook(
      (over: Partial<Parameters<typeof useStartSession>[1]>) =>
        useStartSession(api, {
          machine: machine(),
          directory: '/home/carol/core',
          mode: 'accept-edits',
          model: undefined,
          effort: '',
          allocation: undefined,
          account: undefined,
          onStarted,
          ...props,
          ...over,
        }),
      {
        wrapper: ({ children }) => (
          <IntlProvider locale='en' timeZone='UTC' messages={en}>
            {wrapper({ children: shown ? children : null })}
          </IntlProvider>
        ),
        initialProps: {},
        reactStrictMode,
      }
    )
    /** Closes the start as leaving it does, while the app around it, and its cache, stay. */
    const leave = () => {
      shown = false
      hook.rerender({})
    }
    const posts = () => fake.calls.filter(c => c.method === 'POST')
    const deleted = () =>
      fake.calls.filter(c => c.method === 'DELETE').map(c => c.path)
    const listings = () =>
      fake.calls.filter(c => c.path === '/api/code/sessions').length
    return { ...fake, ...hook, api, onStarted, posts, deleted, listings, leave }
  }

  // The screen that started it shows the first message meanwhile, and the session opens on it.
  it('follows the start under way, then opens the session on the message it started with', async () => {
    const held = heldAnswers()
    const { result, api, answer, listings, onStarted } = renderStart()
    const seed = vi.spyOn(api, 'seedSessionDetail')
    await waitFor(() => expect(listings()).toBe(1))
    answer(call =>
      call.method === 'POST'
        ? held.answer()
        : { body: { machines: [], sessions: [] } }
    )
    let started: Promise<boolean> = Promise.resolve(false)
    act(() => {
      started = result.current.start('run the tests')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    expect(result.current.progress).toMatchObject({
      text: 'run the tests',
      images: [],
      machine: 'mac-studio',
      step: 'creating',
    })
    const first = { kind: 'user', text: 'run the tests' }
    await act(async () =>
      held.release({
        body: {
          ...session({ id: 'new-id' }),
          history: [first],
          turnId: 't1',
          addDirs: [{ path: '/private/shared' }],
        },
      })
    )
    expect(await started).toBe(true)
    expect(seed).toHaveBeenCalledWith(
      'm1',
      'new-id',
      expect.objectContaining({ id: 'new-id', history: [first] }),
      {
        turnId: 't1',
        text: 'run the tests',
        addDirs: ['/private/shared'],
        start: {
          prompt: 'run the tests',
          machine: 'm1',
          directory: '/home/carol/core',
          addDirs: [],
          mode: 'accept-edits',
          group: undefined,
          images: [],
        },
      }
    )
    expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    // Kept, so the screen never shows its composer again on the way to the session.
    expect(result.current.progress).not.toBeNull()
  })

  it('remembers the folders once a session starts in them, though its screen has closed', async () => {
    const rememberFolders = vi.fn()
    const held = heldAnswers()
    const { result, leave, answer, listings, onStarted } = renderStart({
      addDirs: ['/home/carol/ui'],
      rememberFolders,
    })
    await waitFor(() => expect(listings()).toBe(1))
    answer(call =>
      call.method === 'POST'
        ? held.answer()
        : { body: { machines: [], sessions: [] } }
    )
    let started: Promise<boolean> = Promise.resolve(false)
    act(() => {
      started = result.current.start('run the tests')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    expect(rememberFolders).not.toHaveBeenCalled()
    leave()
    await act(async () => held.release({ body: { id: 'new-id' } }))
    expect(await started).toBe(true)
    expect(onStarted).not.toHaveBeenCalled()
    expect(rememberFolders).toHaveBeenCalledExactlyOnceWith('m1', {
      directory: '/home/carol/core',
      addDirs: ['/home/carol/ui'],
    })
  })

  it('remembers the folders a held prompt starts in, once it does', async () => {
    const rememberFolders = vi.fn()
    const { result, rerender, listings, onStarted } = renderStart({
      machine: undefined,
      directory: '',
      pending: 'm1',
      rememberFolders,
    })
    await waitFor(() => expect(listings()).toBe(1))
    await act(async () => {
      await result.current.start('run the tests')
    })
    expect(rememberFolders).not.toHaveBeenCalled()
    rerender({
      machine: machine(),
      directory: '/home/carol',
      addDirs: ['/home/carol/ui'],
      pending: undefined,
    })
    await waitFor(() => expect(onStarted).toHaveBeenCalled())
    expect(rememberFolders).toHaveBeenCalledExactlyOnceWith('m1', {
      directory: '/home/carol',
      addDirs: ['/home/carol/ui'],
    })
  })

  it('does not remember the folders of a start that is stopped', async () => {
    const rememberFolders = vi.fn()
    const held = heldAnswers()
    const { result, answer, listings, deleted } = renderStart({
      rememberFolders,
    })
    await waitFor(() => expect(listings()).toBe(1))
    answer(call =>
      call.method === 'POST'
        ? held.answer()
        : { body: { machines: [], sessions: [] } }
    )
    let started: Promise<boolean> = Promise.resolve(true)
    act(() => {
      started = result.current.start('run the tests')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    act(() => result.current.cancel?.())
    await act(async () => held.release({ body: { id: 'new-id' } }))
    expect(await started).toBe(false)
    await waitFor(() => expect(deleted()).toHaveLength(1))
    expect(rememberFolders).not.toHaveBeenCalled()
  })

  it('does not remember folders its machine refuses to start in', async () => {
    const rememberFolders = vi.fn()
    const { result } = renderStart({ rememberFolders }, call =>
      call.path === created ? { status: 400, body: { error: 'no such' } } : {}
    )
    await act(async () => {
      expect(await result.current.start('run the tests')).toBe(false)
    })
    expect(rememberFolders).not.toHaveBeenCalled()
  })

  it('holds a prompt while the workspace starts, and sends it once it answers', async () => {
    const workspace = machine({ id: 'm1', kind: 'workspace' })
    const { result, rerender, posts, listings, onStarted } = renderStart({
      machine: undefined,
      directory: '',
      pending: 'm1',
    })
    await waitFor(() => expect(listings()).toBe(1))
    expect(result.current.ready).toBe(false)
    expect(result.current.canHold).toBe(true)
    let held = false
    await act(async () => {
      held = await result.current.start('what clusters do I have')
    })
    expect(held).toBe(true)
    expect(result.current.held).toBe('what clusters do I have')
    expect(posts()).toEqual([])

    rerender({
      machine: workspace,
      directory: '/home/carol',
      pending: undefined,
    })
    await waitFor(() => expect(onStarted).toHaveBeenCalledWith('m1', 'new-id'))
    expect(posts()[0]?.body).toMatchObject({
      workspace: '/home/carol',
      prompt: 'what clusters do I have',
    })
    expect(result.current.held).toBeNull()
  })

  it('gives a held prompt back when the workspace stops starting without answering', async () => {
    const { result, rerender, posts } = renderStart({
      machine: undefined,
      directory: '',
      pending: 'm1',
    })
    await act(() => result.current.start('hello'))
    rerender({ machine: undefined, directory: '', pending: undefined })
    await waitFor(() => expect(result.current.heldFailed).toBe(true))
    let taken: string | null = null
    act(() => {
      taken = result.current.takeHeld()
    })
    expect(taken).toBe('hello')
    expect(result.current.heldFailed).toBe(false)
    expect(posts()).toEqual([])
  })

  it('gives a held prompt back rather than send it to a machine the start fell to', async () => {
    const { result, rerender, posts } = renderStart({
      machine: undefined,
      directory: '',
      pending: 'workspace',
    })
    await act(() => result.current.start('hello'))
    rerender({
      machine: machine(),
      directory: '/home/carol',
      pending: undefined,
    })
    await waitFor(() => expect(result.current.heldFailed).toBe(true))
    expect(posts()).toEqual([])
  })

  it('gives a held prompt back once the start waits for another machine', async () => {
    const { result, rerender, posts } = renderStart({
      machine: undefined,
      directory: '',
      pending: 'm1',
    })
    await act(() => result.current.start('hello'))
    rerender({ machine: undefined, directory: '', pending: 'workspace' })
    await waitFor(() => expect(result.current.heldFailed).toBe(true))
    expect(posts()).toEqual([])
  })

  it.each([false, true])(
    'gives back the prompt of the start it opens on, once (StrictMode: %s)',
    reactStrictMode => {
      const draft = {
        prompt: '/plan the tests',
        machine: 'm1',
        directory: '/home/carol/core',
        addDirs: [],
        mode: 'auto' as const,
        images: [],
      }
      const open = () => renderStart({ draft }, undefined, { reactStrictMode })
      const { result, api, posts, unmount } = open()
      api.holdStartDraft(draft)
      const held = () => renderHook(() => api.useStartDraft()).result.current
      expect(held()).toBe(draft)
      expect(held()).toBe(draft)
      expect(result.current.heldFailed).toBe(true)
      expect(result.current.held).toBeNull()
      expect(result.current.ready).toBe(true)
      let taken: string | null = null
      act(() => {
        taken = result.current.takeHeld()
      })
      expect(taken).toBe('/plan the tests')
      expect(result.current.heldFailed).toBe(false)
      expect(held()).toBeUndefined()
      expect(posts()).toEqual([])
      unmount()
      expect(open().result.current.heldFailed).toBe(false)
    }
  )

  it('takes a held prompt back before it is sent', async () => {
    const { result, rerender, posts } = renderStart({
      machine: undefined,
      directory: '',
      pending: 'm1',
    })
    await act(() => result.current.start('never mind'))
    act(() => {
      result.current.takeHeld()
    })
    rerender({
      machine: machine(),
      directory: '/home/carol',
      pending: undefined,
    })
    await act(async () => {})
    expect(posts()).toEqual([])
  })

  it('creates the session with what was chosen and hands it to the host', async () => {
    const { result, posts, listings, onStarted } = renderStart({
      addDirs: ['/home/carol/docs', '/shared data'],
      model: 'org:openai/gpt-5',
      effort: 'max',
      allocation: 'research',
      account: 'work',
    })
    await waitFor(() => expect(listings()).toBe(1))
    let started = false
    await act(async () => {
      started = await result.current.start('run the tests')
    })
    expect(started).toBe(true)
    expect(posts().map(c => [c.path, c.body])).toEqual([
      [
        created,
        {
          workspace: '/home/carol/core',
          addDirs: ['/home/carol/docs', '/shared data'],
          model: 'org:openai/gpt-5',
          effort: 'max',
          allocation: 'research',
          permissionMode: 'accept-edits',
          prompt: 'run the tests',
        },
      ],
    ])
    expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    // The listing is read again so the new session shows at once.
    await waitFor(() => expect(listings()).toBe(2))
  })

  it('starts read-only if the host passes an unsupported plan mode', async () => {
    const { result, posts } = renderStart({ mode: 'plan' })
    await act(() => result.current.start('review the changes'))
    expect(posts()[0]?.body).toMatchObject({ permissionMode: 'read-only' })
  })

  it('omits an org allocation when starting on a personal provider', async () => {
    const { result, posts } = renderStart({
      model: 'carol:openai/gpt',
      allocation: 'research',
    })
    await act(() => result.current.start(''))
    expect(posts()[0]?.body).toEqual({
      workspace: '/home/carol/core',
      model: 'carol:openai/gpt',
      permissionMode: 'accept-edits',
    })
  })

  it('bills no allocation to a Claude model, and names the account only where Claude Code is allowed', async () => {
    const { result, posts } = renderStart({
      machine: claude,
      model: 'claude-code/sonnet',
      allocation: 'research',
      account: 'work',
    })
    await act(() => result.current.start(''))
    expect(posts()[0]?.body).toEqual({
      workspace: '/home/carol/core',
      model: 'claude-code/sonnet',
      claudeAccount: 'work',
      permissionMode: 'accept-edits',
    })
  })

  it('names the Antigravity account only to a machine that takes one', async () => {
    const start = async (on: typeof antigravity) => {
      const { result, posts } = renderStart({
        machine: on,
        model: NEON,
        antigravityAccount: 'work',
      })
      await act(() => result.current.start(''))
      return posts()[0]?.body
    }
    expect(await start(antigravity)).toMatchObject({
      model: NEON,
      antigravityAccount: 'work',
    })
    expect(
      await start({ ...antigravity, antigravityAccounts: false })
    ).not.toHaveProperty('antigravityAccount')
  })

  it("bills no allocation to the reader's own provider", async () => {
    const { result, posts } = renderStart({
      model: 'josh:local/qwen',
      allocation: 'research',
    })
    await act(() => result.current.start(''))
    expect(posts()[0]?.body).not.toHaveProperty('allocation')
  })

  it('labels the new session with what was sent until its machine lists it', async () => {
    const { result } = renderStart()
    await act(() => result.current.start('Fix the\nflaky build'))
    expect(sessionLabel({ machineId: 'm1', id: 'new-id' }, t)).toBe(
      'Fix the flaky build'
    )
  })

  it('sends and seeds the full first prompt the host makes of what was typed', async () => {
    const text = 'apply it\n\nthe chat so far'
    const { result, posts, api, onStarted } = renderStart(
      {
        firstPrompt: typed => `${typed}\n\nthe chat so far`,
      },
      call =>
        call.path === created
          ? { body: { id: 'new-id', turnId: 't1', history: [] } }
          : {}
    )
    const seed = vi.spyOn(api, 'seedSessionDetail')
    await act(async () => {
      expect(await result.current.start('apply it')).toBe(true)
    })
    expect(posts()[0]?.body).toMatchObject({ prompt: text })
    expect(seed).toHaveBeenCalledWith(
      'm1',
      'new-id',
      expect.objectContaining({
        history: [{ kind: 'user', text, turnId: 't1' }],
      }),
      { turnId: 't1', text, start: undefined }
    )
    expect(seed).toHaveBeenCalledBefore(onStarted)
  })

  it.each([
    ['without a machine', { machine: undefined }],
    // A relative path would root the agent wherever the daemon was started.
    ['on a relative path', { directory: 'core' }],
    ['while the first prompt waits on something', { waiting: true }],
  ])('cannot start %s', async (_, over) => {
    const { result, posts } = renderStart(over)
    expect(result.current.ready).toBe(false)
    await act(async () => {
      expect(await result.current.start('go')).toBe(false)
    })
    expect(posts()).toEqual([])
  })

  it('hands the prompt back with the refusal', async () => {
    const { result, onStarted } = renderStart({}, call =>
      call.path === created
        ? {
            status: 403,
            body: { error: true, code: 'forbidden', message: 'no' },
          }
        : {}
    )
    await act(async () => {
      expect(await result.current.start('go')).toBe(false)
    })
    expect(result.current.error).toMatchObject({ code: 'forbidden' })
    expect(result.current.starting).toBe(false)
    expect(result.current.progress).toBeNull()
    expect(onStarted).not.toHaveBeenCalled()
  })

  it('drops a refusal of its directory once another is chosen, but not any other refusal', async () => {
    const refusal = { code: 'agents_workspace_invalid' }
    const { result, rerender } = renderStart({}, call =>
      call.path === created ? { status: 422, body: refusal } : {}
    )
    await act(async () => {
      await result.current.start('go')
    })
    expect(result.current.error).toMatchObject(refusal)
    rerender({ directory: '/home/carol/docs' })
    expect(result.current.error).toBeNull()

    rerender({ directory: '/home/carol/core' })
    expect(result.current.error).toBeNull()

    refusal.code = 'agents_model_invalid'
    await act(async () => {
      await result.current.start('go')
    })
    rerender({ directory: '/home/carol/docs' })
    expect(result.current.error).toMatchObject(refusal)
  })

  it('keeps a refusal that arrives after the default directory moved on, with the directories it was of', async () => {
    const refusal = { code: 'agents_workspace_invalid' }
    const { held, answer: hold, release } = heldAnswers()
    const { result, rerender, answer } = renderStart({ addDirs: ['/docs'] })
    answer(call => (call.path === created ? hold() : { body: {} }))
    let begun: Promise<boolean> | undefined
    act(() => {
      begun = result.current.start('go')
    })
    await waitFor(() => expect(held).toHaveLength(1))
    rerender({ directory: '/home/carol/newer' })
    await act(async () => {
      release({ status: 422, body: refusal })
      expect(await begun).toBe(false)
    })
    expect(result.current.error).toMatchObject(refusal)
    expect(result.current.startedIn).toEqual(['/home/carol/core', '/docs'])
  })

  it('leaves the reader where they went once they have left before the session started', async () => {
    const held = heldAnswers()
    const { result, leave, onStarted, answer, listings } = renderStart()
    await waitFor(() => expect(listings()).toBe(1))
    answer(call =>
      call.method === 'POST'
        ? held.answer()
        : { body: { machines: [], sessions: [] } }
    )
    let started: Promise<boolean> = Promise.resolve(false)
    act(() => {
      started = result.current.start('run the tests')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    leave()
    await act(async () => held.release({ body: { id: 'new-id' } }))
    expect(await started).toBe(true)
    expect(onStarted).not.toHaveBeenCalled()
  })

  // The create is not cut short: the machine may make the session anyway, and would keep it.
  it('stops a start while the machine makes its session, and deletes the session once it answers', async () => {
    const held = heldAnswers()
    const { result, answer, listings, onStarted, deleted } = renderStart()
    await waitFor(() => expect(listings()).toBe(1))
    answer(call =>
      call.method === 'POST'
        ? held.answer()
        : call.method === 'DELETE'
          ? { status: 204 }
          : { body: { machines: [], sessions: [] } }
    )
    let started: Promise<boolean> = Promise.resolve(true)
    act(() => {
      started = result.current.start('run the tests')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    expect(result.current.cancel).toBeDefined()
    act(() => result.current.cancel?.())
    expect(await started).toBe(false)
    expect(result.current.progress).toBeNull()
    expect(result.current.starting).toBe(false)
    expect(deleted()).toEqual([])
    await act(async () => held.release({ body: { id: 'new-id' } }))
    await waitFor(() =>
      expect(deleted()).toEqual(['/api/code/machines/m1/sessions/new-id'])
    )
    expect(onStarted).not.toHaveBeenCalled()
    expect(result.current.error).toBeNull()
  })

  it('says nothing of a refusal that answers a start already stopped', async () => {
    const held = heldAnswers()
    const { result, answer, listings, deleted } = renderStart()
    await waitFor(() => expect(listings()).toBe(1))
    answer(call =>
      call.method === 'POST'
        ? held.answer()
        : { body: { machines: [], sessions: [] } }
    )
    let started: Promise<boolean> = Promise.resolve(true)
    act(() => {
      started = result.current.start('run the tests')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    act(() => result.current.cancel?.())
    expect(await started).toBe(false)
    await act(async () =>
      held.release({
        status: 403,
        body: { error: true, code: 'forbidden', message: 'no' },
      })
    )
    expect(result.current.error).toBeNull()
    expect(deleted()).toEqual([])
  })

  it('leaves a start made after a stop alone when the stopped one answers', async () => {
    const stoppedCreate = heldAnswers()
    const nextCreate = heldAnswers()
    const { result, answer, listings, onStarted, deleted } = renderStart()
    await waitFor(() => expect(listings()).toBe(1))
    answer(call =>
      call.method === 'POST'
        ? (call.body as { prompt?: string }).prompt === 'run the tests'
          ? stoppedCreate.answer()
          : nextCreate.answer()
        : call.method === 'DELETE'
          ? { status: 204 }
          : { body: { machines: [], sessions: [] } }
    )
    let first: Promise<boolean> = Promise.resolve(true)
    act(() => {
      first = result.current.start('run the tests')
    })
    await waitFor(() => expect(stoppedCreate.held).toHaveLength(1))
    act(() => result.current.cancel?.())
    expect(await first).toBe(false)
    let second: Promise<boolean> = Promise.resolve(false)
    act(() => {
      second = result.current.start('run them again')
    })
    await waitFor(() => expect(nextCreate.held).toHaveLength(1))
    await act(async () => stoppedCreate.release({ body: { id: 'old-id' } }))
    await waitFor(() =>
      expect(deleted()).toEqual(['/api/code/machines/m1/sessions/old-id'])
    )
    expect(result.current.starting).toBe(true)
    expect(result.current.progress?.text).toBe('run them again')
    expect(result.current.cancel).toBeDefined()
    await act(async () => nextCreate.release({ body: { id: 'new-id' } }))
    expect(await second).toBe(true)
    expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    expect(deleted()).toEqual(['/api/code/machines/m1/sessions/old-id'])
  })

  it('still hands the session to the host under StrictMode, which mounts twice', async () => {
    const { result, onStarted } = renderStart({}, undefined, {
      reactStrictMode: true,
    })
    await act(async () => {
      expect(await result.current.start('run the tests')).toBe(true)
    })
    expect(onStarted).toHaveBeenCalledTimes(1)
    expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
  })

  describe('in a group', () => {
    const grouped = '/api/code/machines/m1/sessions/new-id/group'

    it('puts the session in the group before handing it to the host', async () => {
      const { result, calls, onStarted } = renderStart({ group: 'g-1' })
      let groupedFirst = false
      onStarted.mockImplementation(() => {
        groupedFirst = calls.some(c => c.path === grouped)
      })
      await act(async () => {
        expect(await result.current.start('run the tests')).toBe(true)
      })
      expect(
        calls.filter(c => c.method !== 'GET').map(c => [c.method, c.path])
      ).toEqual([
        ['POST', created],
        ['PUT', grouped],
      ])
      expect(calls.find(c => c.path === grouped)?.body).toEqual({
        group: 'g-1',
      })
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
      expect(groupedFirst).toBe(true)
    })

    it('opens the session even when its machine refuses the group, and says so', async () => {
      const onGroupRefused = vi.fn()
      const { result, onStarted, deleted } = renderStart(
        { group: 'g-1', onGroupRefused },
        call =>
          call.path === grouped
            ? {
                status: 404,
                body: { error: true, code: 'not_found', message: 'no' },
              }
            : {}
      )
      await act(async () => {
        expect(await result.current.start('run the tests')).toBe(true)
      })
      expect(onGroupRefused).toHaveBeenCalledWith(
        expect.objectContaining({ code: 'not_found' })
      )
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
      expect(result.current.error).toBeNull()
      expect(deleted()).toEqual([])
    })

    it('puts in no group without one', async () => {
      const { result, calls } = renderStart()
      await act(() => result.current.start('run the tests'))
      expect(calls.some(c => c.path === grouped)).toBe(false)
    })
  })

  describe('with a typed /goal or /plan', () => {
    const empty = {
      workspace: '/home/carol/core',
      permissionMode: 'accept-edits',
    }
    const session = '/api/code/machines/m1/sessions/new-id'
    const goal = `${session}/goal`
    const plan = `${session}/plan`
    const refused = {
      status: 422,
      body: { error: true, code: 'invalid', message: 'too long' },
    }

    it('sets the goal once the session exists, which starts its first turn', async () => {
      const { result, posts, deleted, onStarted } = renderStart()
      await act(async () => {
        expect(await result.current.start('/goal the tests pass')).toBe(true)
      })
      expect(posts().map(c => [c.path, c.body])).toEqual([
        [created, empty],
        [goal, { args: 'the tests pass' }],
      ])
      expect(deleted()).toEqual([])
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
      expect(sessionLabel({ machineId: 'm1', id: 'new-id' }, t)).toBe(
        '/goal the tests pass'
      )
    })

    it('deletes the session when the goal is refused, and starts afresh on a retry', async () => {
      let refusals = 1
      const { result, posts, deleted, onStarted } = renderStart({}, call =>
        call.path === goal && refusals-- > 0 ? refused : {}
      )
      await act(async () => {
        expect(await result.current.start('/goal the tests pass')).toBe(false)
      })
      expect(result.current.error).toMatchObject({ code: 'invalid' })
      expect(deleted()).toEqual([session])
      expect(onStarted).not.toHaveBeenCalled()
      await act(async () => {
        expect(await result.current.start('/goal the build is green')).toBe(
          true
        )
      })
      expect(posts().map(c => [c.path, c.body])).toEqual([
        [created, empty],
        [goal, { args: 'the tests pass' }],
        [created, empty],
        [goal, { args: 'the build is green' }],
      ])
      expect(deleted()).toEqual([session])
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    })

    it('deletes the session when the goal never answers', async () => {
      const { result, deleted, onStarted } = renderStart({}, call => {
        if (call.path === goal) {
          throw new TypeError('Failed to fetch')
        }
        return {}
      })
      await act(async () => {
        expect(await result.current.start('/goal the tests pass')).toBe(false)
      })
      expect(result.current.error).toBeInstanceOf(TypeError)
      expect(deleted()).toEqual([session])
      expect(onStarted).not.toHaveBeenCalled()
    })

    it('starts the next session afresh once the goal is set', async () => {
      const { result, posts } = renderStart()
      await act(() => result.current.start('/goal the tests pass'))
      await act(() => result.current.start('run the tests'))
      expect(posts().map(c => c.path)).toEqual([created, goal, created])
    })

    it('plans in the new session, then sends the task as its first message', async () => {
      const { result, posts, deleted, onStarted } = renderStart({}, call =>
        call.path === plan ? { body: { action: 'turn' } } : {}
      )
      await act(async () => {
        expect(await result.current.start('/plan add a cache')).toBe(true)
      })
      expect(posts().map(c => [c.path, c.body])).toEqual([
        [created, empty],
        [plan, { args: 'add a cache' }],
        [messages, { text: 'add a cache', images: [] }],
      ])
      expect(deleted()).toEqual([])
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
      expect(sessionLabel({ machineId: 'm1', id: 'new-id' }, t)).toBe(
        'add a cache'
      )
    })

    it('opens the session in plan mode for a bare /plan', async () => {
      const { result, posts, onStarted } = renderStart({}, call =>
        call.path === plan ? { body: { action: 'quiet' } } : {}
      )
      await act(async () => {
        expect(await result.current.start('/plan')).toBe(true)
      })
      expect(posts().map(c => [c.path, c.body])).toEqual([
        [created, empty],
        [plan, { args: '' }],
      ])
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    })

    it('deletes the session when the task /plan hands back is refused', async () => {
      const { result, deleted, onStarted } = renderStart({}, call => {
        if (call.path === plan) {
          return { body: { action: 'turn' } }
        }
        return call.path === messages ? refused : {}
      })
      await act(async () => {
        expect(await result.current.start('/plan add a cache')).toBe(false)
      })
      expect(result.current.error).toMatchObject({ code: 'invalid' })
      expect(deleted()).toEqual([session])
      expect(onStarted).not.toHaveBeenCalled()
    })

    it.each([
      [
        '/goal with images',
        '/goal the page matches [Image #1]',
        { images: { count: 1, saveTo: async () => [] } },
      ],
      [
        '/plan with a chat',
        '/plan apply it',
        { firstPrompt: (typed: string) => `${typed}\n\nthe chat so far` },
      ],
    ])(
      'says why %s cannot start, before making a session',
      async (_, typed, over) => {
        const { result, posts } = renderStart(over)
        await act(async () => {
          expect(await result.current.start(typed)).toBe(false)
        })
        const command = typed.split(' ')[0]
        expect(result.current.blocked).toBe(
          `${command} can't bring images or a chat into a new session. Remove them, or start the session first and run ${command} there.`
        )
        expect(result.current.error).toBeNull()
        expect(posts()).toEqual([])
      }
    )

    it('clears what it said once a start is tried again', async () => {
      const { result, rerender } = renderStart({
        images: { count: 1, saveTo: async () => [] },
      })
      await act(() => result.current.start('/goal the tests pass'))
      expect(result.current.blocked).not.toBeNull()
      rerender({ images: undefined })
      await act(() => result.current.start('/goal the tests pass'))
      expect(result.current.blocked).toBeNull()
    })

    it('leaves any other built-in to the machine, which refuses it before keeping a session', async () => {
      const { result, posts, deleted } = renderStart()
      await act(() => result.current.start('/status'))
      expect(posts().map(c => [c.path, c.body])).toEqual([
        [created, { ...empty, prompt: '/status' }],
      ])
      expect(deleted()).toEqual([])
    })
  })

  describe('with images', () => {
    const session = '/api/code/machines/m1/sessions/new-id'
    const ref = (n: number): PwCodeImageRef => ({
      placeholder: `[Image #${n}]`,
      path: `/cache/new-id/image-${n}.png`,
      mime: 'image/png',
    })
    const saved = (n: number): PwCodeSavedImage => ({
      ref: ref(n),
      preview: { mime: 'image/png', data: btoa(`image-${n}`) },
    })

    it('stops a start whose images are going up: the prompt comes back at once, the upload stops and the session goes', async () => {
      let stopped: AbortSignal | undefined
      const saveTo = vi.fn(
        (_on: string, _id: string, _onSaving?: unknown, signal?: AbortSignal) =>
          new Promise<PwCodeSavedImage[] | null>(resolve => {
            stopped = signal
            signal?.addEventListener('abort', () => resolve(null))
          })
      )
      const { result, posts, deleted, onStarted } = renderStart({
        images: { count: 1, saveTo },
      })
      let started: Promise<boolean> = Promise.resolve(true)
      act(() => {
        started = result.current.start('look')
      })
      await waitFor(() => expect(saveTo).toHaveBeenCalled())
      expect(result.current.progress?.step).toBe('saving')
      act(() => result.current.cancel?.())
      expect(await started).toBe(false)
      expect(stopped?.aborted).toBe(true)
      expect(result.current.progress).toBeNull()
      await waitFor(() => expect(deleted()).toEqual([session]))
      expect(posts().map(c => c.path)).toEqual([created])
      expect(result.current.error).toBeNull()
      expect(onStarted).not.toHaveBeenCalled()
    })

    it('offers no stop once the message is on its way, which cannot be taken back', async () => {
      const creating = heldAnswers()
      const held = heldAnswers()
      const { result, answer, listings, onStarted, deleted, posts } =
        renderStart({
          images: { count: 1, saveTo: async () => [saved(1)] },
        })
      await waitFor(() => expect(listings()).toBe(1))
      answer(call =>
        call.path === messages
          ? held.answer()
          : call.path === created
            ? creating.answer()
            : { body: { machines: [], sessions: [] } }
      )
      let started: Promise<boolean> = Promise.resolve(false)
      act(() => {
        started = result.current.start('look')
      })
      await waitFor(() => expect(creating.held).toHaveLength(1))
      // As a stop the host drew before the message went would call it.
      const drawn = result.current.cancel
      expect(drawn).toBeDefined()
      await act(async () => creating.release({ body: { id: 'new-id' } }))
      await waitFor(() => expect(held.held).toHaveLength(1))
      expect(result.current.progress?.step).toBe('sending')
      expect(result.current.cancel).toBeUndefined()
      act(() => drawn?.())
      expect(result.current.progress?.step).toBe('sending')
      await act(async () =>
        held.release({ body: { queued: false, turnId: 't1' } })
      )
      expect(await started).toBe(true)
      expect(posts().map(c => c.path)).toEqual([created, messages])
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
      expect(deleted()).toEqual([])
    })

    it('creates the session, saves them with it, then sends the prompt naming them', async () => {
      const saveTo = vi.fn(async () => [saved(1), saved(2)])
      const { result, posts, deleted, onStarted } = renderStart({
        images: { count: 2, saveTo },
      })
      await act(() => result.current.start('Compare [Image #2] with this'))
      expect(saveTo).toHaveBeenCalledWith(
        'm1',
        'new-id',
        expect.any(Function),
        expect.any(AbortSignal)
      )
      expect(posts().map(c => [c.path, c.body])).toEqual([
        [
          created,
          { workspace: '/home/carol/core', permissionMode: 'accept-edits' },
        ],
        [
          messages,
          {
            text: 'Compare [Image #2] with this [Image #1]',
            images: [ref(1), ref(2)],
          },
        ],
      ])
      expect(deleted()).toEqual([])
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    })

    it('says how much of them has gone, then opens the session on the message naming them', async () => {
      let saving: (s: PwCodeImagesSaving) => void = () => {}
      let finish: (s: PwCodeSavedImage[]) => void = () => {}
      const saveTo = vi.fn(
        (
          _on: string,
          _id: string,
          onSaving?: (s: PwCodeImagesSaving) => void
        ) => {
          saving = onSaving ?? saving
          return new Promise<PwCodeSavedImage[] | null>(resolve => {
            finish = resolve
          })
        }
      )
      const shown = [
        {
          key: '[Image #1]',
          placeholder: '[Image #1]',
          previewUrl: 'blob:shot',
          mime: 'image/png',
          saved: true,
        },
      ]
      const { result, api } = renderStart({
        images: { count: 1, shown, saveTo },
      })
      const seed = vi.spyOn(api, 'seedSessionDetail')
      let started: Promise<boolean> = Promise.resolve(false)
      act(() => {
        started = result.current.start('look')
      })
      await waitFor(() => expect(saveTo).toHaveBeenCalled())
      // Named as the message will be sent, so it reads the same once the session opens.
      expect(result.current.progress).toMatchObject({
        step: 'saving',
        text: 'look [Image #1]',
        images: shown,
      })
      act(() => saving({ sent: 1024, total: 4096 }))
      expect(result.current.progress?.saving).toEqual({
        sent: 1024,
        total: 4096,
      })
      await act(async () => finish([saved(1)]))
      expect(await started).toBe(true)
      expect(seed).toHaveBeenCalledWith(
        'm1',
        'new-id',
        expect.objectContaining({
          history: [
            {
              kind: 'user',
              text: 'look [Image #1]',
              turnId: 't1',
              images: [{ mime: 'image/png', data: btoa('image-1') }],
            },
          ],
        }),
        {
          turnId: 't1',
          text: 'look [Image #1]',
          images: [ref(1)],
          previews: [saved(1).preview],
          start: expect.objectContaining({
            prompt: 'look',
            images: [{ placeholder: '[Image #1]', preview: saved(1).preview }],
          }),
        }
      )
    })

    it('does not use the active turn from creation when sending the image prompt returns no turn id', async () => {
      const { result, api } = renderStart(
        { images: { count: 1, saveTo: async () => [saved(1)] } },
        call =>
          call.path === created
            ? { body: { id: 'new-id', turnId: 'unrelated' } }
            : { body: { queued: false } }
      )
      const seed = vi.spyOn(api, 'seedSessionDetail')
      await act(async () => {
        expect(await result.current.start('look')).toBe(true)
      })
      expect(seed).toHaveBeenCalledWith(
        'm1',
        'new-id',
        expect.objectContaining({
          history: [
            {
              kind: 'user',
              text: 'look [Image #1]',
              images: [{ mime: 'image/png', data: btoa('image-1') }],
            },
          ],
        }),
        undefined
      )
    })

    it('counts the images going up for a host that does not show them', async () => {
      let finish: (s: PwCodeSavedImage[]) => void = () => {}
      const saveTo = vi.fn(
        () =>
          new Promise<PwCodeSavedImage[] | null>(resolve => {
            finish = resolve
          })
      )
      const { result } = renderStart({ images: { count: 2, saveTo } })
      let started: Promise<boolean> = Promise.resolve(false)
      act(() => {
        started = result.current.start('look')
      })
      await waitFor(() => expect(saveTo).toHaveBeenCalled())
      expect(result.current.progress).toMatchObject({
        step: 'saving',
        images: [],
        imageCount: 2,
      })
      await act(async () => finish([saved(1), saved(2)]))
      expect(await started).toBe(true)
    })

    it('deletes the session when they cannot be saved, and starts afresh on a retry', async () => {
      const saveTo = vi
        .fn<() => Promise<PwCodeSavedImage[] | null>>()
        .mockResolvedValueOnce(null)
        .mockResolvedValue([saved(1)])
      const { result, posts, deleted, onStarted } = renderStart({
        images: { count: 1, saveTo },
      })
      await act(async () => {
        expect(await result.current.start('look')).toBe(false)
      })
      expect(deleted()).toEqual([session])
      expect(onStarted).not.toHaveBeenCalled()
      await act(async () => {
        expect(await result.current.start('look again')).toBe(true)
      })
      expect(posts().map(c => c.path)).toEqual([created, created, messages])
      expect(posts()[2]?.body).toMatchObject({ text: 'look again [Image #1]' })
      expect(deleted()).toEqual([session])
    })

    it('deletes the session when the prompt they go with is refused', async () => {
      const { result, deleted, onStarted } = renderStart(
        { images: { count: 1, saveTo: async () => [saved(1)] } },
        call =>
          call.path === messages
            ? {
                status: 422,
                body: { error: true, code: 'invalid', message: 'no' },
              }
            : {}
      )
      await act(async () => {
        expect(await result.current.start('look')).toBe(false)
      })
      expect(result.current.error).toMatchObject({ code: 'invalid' })
      expect(deleted()).toEqual([session])
      expect(onStarted).not.toHaveBeenCalled()
    })

    it('sends the prompt in one step once the images are gone', async () => {
      const { result, posts, rerender, onStarted } = renderStart({
        images: { count: 1, saveTo: async () => null },
      })
      await act(() => result.current.start('look'))
      rerender({ images: undefined })
      await act(async () => {
        expect(await result.current.start('look again')).toBe(true)
      })
      expect(posts().map(c => [c.path, c.body])).toEqual([
        [
          created,
          { workspace: '/home/carol/core', permissionMode: 'accept-edits' },
        ],
        [
          created,
          {
            workspace: '/home/carol/core',
            permissionMode: 'accept-edits',
            prompt: 'look again',
          },
        ],
      ])
      expect(onStarted).toHaveBeenCalledWith('m1', 'new-id')
    })
  })
})
