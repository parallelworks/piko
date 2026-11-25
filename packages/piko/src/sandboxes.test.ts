// @vitest-environment jsdom
import { renderHook } from '@testing-library/react'
import { createTranslator } from 'use-intl'
import agents from '../locales/en/agents.json'
import { isSandbox, isUnreachableError } from './machine'
import {
  type PwCodeSandboxStatus,
  sandboxFilesPath,
  sandboxActions,
  sandboxClustersDown,
  sandboxGone,
  sandboxPage,
  sandboxSettled,
  sandboxStep,
  sandboxTargetKey,
  sandboxComposerLock,
  sandboxTargets,
  sandboxUploadPath,
  sourceReadOnly,
  useSandboxStep,
} from './sandboxes'
import { sessionBanner } from './sessionScreen'

const english = createTranslator({
  locale: 'en',
  messages: { agents },
  namespace: 'agents',
})

const base = {
  unreachable: true,
  liveElsewhere: false,
  machineName: 'team-a',
  staleFor: '5m',
  liveHost: undefined,
}

describe('sessionBanner for a sandbox', () => {
  it('offers to start a stopped sandbox again, saying when it is deleted', () => {
    expect(
      sessionBanner(
        {
          ...base,
          sandbox: {
            state: 'stopped',
            deleteWhen: 'Nov 30, 2026',
            resumable: true,
          },
        },
        english
      )
    ).toEqual({
      kind: 'sandboxStopped',
      tone: 'info',
      title: "This session's sandbox is stopped",
      body: 'It keeps its files and sessions, and is deleted on Nov 30, 2026 unless it starts again.',
      action: 'Start again',
    })
  })

  it('offers to retry a sandbox that failed to start', () => {
    const banner = sessionBanner(
      { ...base, sandbox: { state: 'failed', resumable: true } },
      english
    )
    expect(banner?.kind).toBe('sandboxStopped')
    expect(banner?.tone).toBe('danger')
    expect(banner?.action).toBe('Start again')
  })

  it('offers to check again where the host cannot start it', () => {
    expect(
      sessionBanner({ ...base, sandbox: { state: 'stopped' } }, english)?.action
    ).toBe('Check again')
  })

  it('says a starting sandbox is starting rather than unreachable', () => {
    expect(
      sessionBanner({ ...base, sandbox: { state: 'starting' } }, english)?.kind
    ).toBe('sandboxStarting')
  })

  it('reads a running sandbox like any other machine', () => {
    expect(
      sessionBanner({ ...base, sandbox: { state: 'running' } }, english)?.kind
    ).toBe('unreachable')
    expect(
      sessionBanner(
        { ...base, unreachable: false, sandbox: { state: 'running' } },
        english
      )
    ).toBeNull()
  })
})

describe('sandbox targets', () => {
  it('lists one per cluster and namespace, with its sizes, shared volumes and who else reaches it', () => {
    const targets = sandboxTargets([
      {
        name: 'kind-dev',
        namespaces: [
          {
            name: 'team-a',
            sizes: [{ name: 'small', cpu: '500m', memory: '512Mi' }],
            permissionCeiling: 'auto',
            idleMinutes: 30,
            retentionDays: 7,
            sharedVolumes: [{ claimName: 'datasets', writable: false }],
            groups: ['ml', 'ops'],
            others: true,
          },
          {
            name: 'ml',
            sizes: null,
            permissionCeiling: 'auto',
            idleMinutes: 30,
            retentionDays: 7,
            sharedVolumes: null,
            groups: null,
            others: false,
          },
        ],
      },
      {
        name: 'unreachable',
        namespaces: null,
        error: "The cluster didn't answer",
      },
    ])
    expect(targets).toEqual([
      {
        cluster: 'kind-dev',
        namespace: 'team-a',
        sizes: [{ name: 'small', cpu: '500m', memory: '512Mi' }],
        permissionCeiling: 'auto',
        sharedVolumes: [{ claimName: 'datasets', writable: false }],
        groups: ['ml', 'ops'],
        others: true,
      },
      {
        cluster: 'kind-dev',
        namespace: 'ml',
        sizes: [],
        permissionCeiling: 'auto',
        sharedVolumes: [],
        groups: undefined,
        others: false,
      },
    ])
    expect(sandboxTargetKey(targets[0]!)).toBe('sandbox:kind-dev/team-a')
  })

  it('names the clusters that did not answer', () => {
    expect(
      sandboxClustersDown([
        { name: 'kind-dev', namespaces: [] },
        { name: 'eks-prod', namespaces: null, error: 'i/o timeout' },
      ])
    ).toEqual(['eks-prod'])
    expect(sandboxClustersDown(undefined)).toEqual([])
  })
})

describe('sandboxActions', () => {
  it('stops one that runs or starts, and starts one that stopped or failed again', () => {
    expect(sandboxActions('running')).toEqual({ stop: true, resume: false })
    expect(sandboxActions('starting')).toEqual({ stop: true, resume: false })
    expect(sandboxActions('stopped')).toEqual({ stop: false, resume: true })
    expect(sandboxActions('failed')).toEqual({ stop: false, resume: true })
  })
})

describe('sandboxGone', () => {
  it('is a refusal for a sandbox the reader has none of', () => {
    expect(sandboxGone({ code: 'agents_machine_not_found' })).toBe(true)
    expect(sandboxGone({ code: 'forbidden' })).toBe(false)
    expect(sandboxGone(undefined)).toBe(false)
  })
})

describe('sandboxStep', () => {
  it('follows its pod, and keeps the step it was on when the phase says none', () => {
    expect(sandboxStep('scheduling', 2)).toBe(0)
    expect(sandboxStep('pulling', 0)).toBe(1)
    expect(sandboxStep('starting', 0)).toBe(2)
    expect(sandboxStep('running', 0)).toBe(3)
    expect(sandboxStep(undefined, 1)).toBe(1)
    expect(sandboxStep('failed', 2)).toBe(2)
    expect(sandboxStep('stopped', 1)).toBe(1)
  })

  it('remembers the step across reads of the sandbox', () => {
    const { result, rerender } = renderHook(
      (status: Pick<PwCodeSandboxStatus, 'progress'>) => useSandboxStep(status),
      { initialProps: { progress: { phase: 'starting' } } }
    )
    expect(result.current).toBe(2)
    rerender({})
    expect(result.current).toBe(2)
    rerender({ progress: { phase: 'failed' } })
    expect(result.current).toBe(2)
  })
})

describe('sandboxPage', () => {
  const status = (
    sandbox: Partial<NonNullable<PwCodeSandboxStatus['machine']['sandbox']>>,
    progress?: PwCodeSandboxStatus['progress'],
    error?: string
  ): PwCodeSandboxStatus => ({
    machine: {
      id: 'm',
      name: 'team-a',
      kind: 'pod',
      owner: 'me',
      status: 'starting',
      claudeCodeAllowed: false,
      sandbox: {
        cluster: 'kind-dev',
        namespace: 'team-a',
        size: 'small',
        state: 'starting',
        sources: [],
        ...sandbox,
      },
    },
    ...(progress ? { progress } : {}),
    ...(error ? { error } : {}),
  })
  const unschedulable = {
    phase: 'scheduling' as const,
    reason: 'Unschedulable',
    message: '0/3 nodes are available: 3 Insufficient memory.',
  }

  it('names the step a starting sandbox is on, with Kubernetes’ own words', () => {
    expect(sandboxPage(status({}, unschedulable), 0, english)).toMatchObject({
      kind: 'starting',
      title: 'Starting a sandbox',
      reason: 'Unschedulable',
      detail: '0/3 nodes are available: 3 Insufficient memory.',
      unanswered: undefined,
      announcement: 'Waiting for a node',
    })
  })

  it('says its cluster did not answer in the reader’s words, not the platform’s', () => {
    const page = sandboxPage(
      status({}, undefined, 'reading the sandbox: i/o timeout'),
      1,
      english
    )
    expect(page).toMatchObject({
      kind: 'starting',
      detail: undefined,
      unanswered: agents.sandbox.clusterUnanswered,
      announcement: 'Pulling images',
    })
  })

  it('gives the scheduler’s reason for a start that timed out, over the timeout', () => {
    expect(
      sandboxPage(
        status(
          { state: 'failed', error: 'context deadline exceeded' },
          unschedulable
        ),
        0,
        english
      )
    ).toMatchObject({
      kind: 'failed',
      tone: 'danger',
      reason: 'Unschedulable',
      detail: '0/3 nodes are available: 3 Insufficient memory.',
      announcement: "The sandbox didn't start",
      resumable: true,
    })
    expect(
      sandboxPage(
        status(
          { state: 'failed', error: 'ImagePullBackOff' },
          { phase: 'failed' }
        ),
        0,
        english
      )
    ).toMatchObject({ reason: undefined, detail: 'ImagePullBackOff' })
  })

  it('opens a running sandbox’s session, and says one that has none why', () => {
    expect(
      sandboxPage(status({ state: 'running', sessionId: 's-1' }), 3, english)
        .kind
    ).toBe('opening')
    expect(
      sandboxPage(status({ state: 'running', error: 'no model' }), 3, english)
    ).toMatchObject({ kind: 'sessionFailed', detail: 'no model' })
    expect(sandboxPage(status({ state: 'running' }), 3, english).kind).toBe(
      'ready'
    )
  })

  it('offers to start a stopped one again, and nothing for one that is gone', () => {
    expect(sandboxPage(status({ state: 'stopped' }), 0, english)).toMatchObject(
      { kind: 'stopped', resumable: true }
    )
    expect(
      sandboxPage(status({}, { phase: 'gone' }), 0, english)
    ).toMatchObject({ kind: 'gone', resumable: false })
  })
})

describe('sandboxSettled', () => {
  const status = (
    sandbox: Partial<NonNullable<PwCodeSandboxStatus['machine']['sandbox']>>,
    phase?: string
  ) =>
    ({
      machine: {
        id: 'm',
        name: 'team-a',
        kind: 'pod',
        owner: 'me',
        status: 'starting',
        claudeCodeAllowed: false,
        sandbox: {
          cluster: 'kind-dev',
          namespace: 'team-a',
          size: 'small',
          state: 'starting',
          ...sandbox,
        },
      },
      ...(phase ? { progress: { phase } } : {}),
    }) as PwCodeSandboxStatus

  it('waits until the platform marks it running', () => {
    expect(sandboxSettled(status({ state: 'starting' }, 'pulling'))).toBe(false)
    expect(sandboxSettled(status({ state: 'starting' }, 'running'))).toBe(false)
    expect(sandboxSettled(status({ state: 'running' }))).toBe(true)
    expect(sandboxSettled(status({ state: 'running', sessionId: 's-1' }))).toBe(
      true
    )
    expect(
      sandboxSettled(status({ state: 'running', error: 'no model' }))
    ).toBe(true)
  })

  it('stops asking once it failed, stopped or is gone', () => {
    expect(sandboxSettled(status({ state: 'failed' }))).toBe(true)
    expect(sandboxSettled(status({ state: 'stopped' }))).toBe(true)
    expect(sandboxSettled(status({ state: 'starting' }, 'gone'))).toBe(true)
  })
})

describe('sandbox machines', () => {
  it('knows a sandbox by its kind', () => {
    expect(isSandbox({ kind: 'pod' })).toBe(true)
    expect(isSandbox({ kind: 'cloud' })).toBe(false)
  })

  // A message sent while the sandbox stops is retried once it answers again.
  it("counts a sandbox that isn't running as not answering", () => {
    expect(isUnreachableError({ code: 'agents_sandbox_stopped' })).toBe(true)
    expect(isUnreachableError({ code: 'agents_sandbox_starting' })).toBe(true)
  })
})

describe('sandbox files', () => {
  it('addresses a path of the work directory, the whole of it when empty', () => {
    expect(sandboxFilesPath('6b04', 'app/src/main.go')).toBe(
      '/api/code/sandboxes/6b04/files?path=app%2Fsrc%2Fmain.go'
    )
    expect(sandboxFilesPath('6b04', '/notes')).toBe(
      '/api/code/sandboxes/6b04/files?path=notes'
    )
    expect(sandboxFilesPath('6b04', '')).toBe(
      '/api/code/sandboxes/6b04/files?path='
    )
  })

  it('puts an upload in its folder, or at the top of the work directory', () => {
    expect(sandboxUploadPath('data/', 'input.csv')).toBe('data/input.csv')
    expect(sandboxUploadPath(' /data/in ', 'a.txt')).toBe('data/in/a.txt')
    expect(sandboxUploadPath('', 'a.txt')).toBe('a.txt')
  })

  it('calls a source read-only only when there is a reason', () => {
    const repo = {
      id: 'r1',
      kind: 'repository' as const,
      folder: 'app',
      writable: false,
    }
    expect(sourceReadOnly(repo)).toBe(false)
    expect(
      sourceReadOnly({ ...repo, readOnlyReason: 'github_not_connected' })
    ).toBe(true)
    expect(
      sourceReadOnly({
        ...repo,
        writable: true,
      })
    ).toBe(false)
  })
})

describe('sandboxComposerLock', () => {
  it("says a sandbox that isn't running starts, stopped or didn't start, rather than unreachable", () => {
    expect(sandboxComposerLock('starting', 'team-a', english)).toBe(
      "team-a is starting, so messages can't be delivered yet"
    )
    expect(sandboxComposerLock('stopped', 'team-a', english)).toBe(
      'team-a is stopped. Start it again to send messages'
    )
    expect(sandboxComposerLock('failed', 'team-a', english)).toBe(
      "team-a didn't start, so messages can't be delivered"
    )
    expect(sandboxComposerLock('running', 'team-a', english)).toBeNull()
    expect(sandboxComposerLock(undefined, 'team-a', english)).toBeNull()
  })
})
