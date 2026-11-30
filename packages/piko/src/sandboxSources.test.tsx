// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { createTranslator, IntlProvider } from 'use-intl'
import agents from '../locales/en/agents.json'
import { fakeApi } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import en from './locales/en'
import {
  PwCodeSourceSetupFailed,
  pickedSourceRow,
  repositorySource,
  sandboxSourceRow,
  sourceFolder,
  sourcePickRefusal,
  sourceReachWords,
  sourceRowWords,
  useSandboxSources,
  useSandboxUpload,
  useSourceList,
} from './sandboxSources'

const english = createTranslator({
  locale: 'en',
  messages: { agents },
  namespace: 'agents',
})

const format = { list: (values: Iterable<string>) => [...values].join(', ') }

function wrapper({ children }: { children: ReactNode }) {
  return (
    <IntlProvider locale='en' timeZone='UTC' messages={en}>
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

const repository = (url: string, folder?: string) => ({
  kind: 'repository' as const,
  url,
  ...(folder ? { folder } : {}),
})

describe('sourceFolder', () => {
  it('names a source’s folder as the platform does', () => {
    expect(sourceFolder(repository('https://github.com/acme/app.git/'))).toBe(
      'app'
    )
    expect(sourceFolder(repository('acme/app', './lib//src/'))).toBe('lib/src')
    expect(sourceFolder({ kind: 'bucket', owner: 'data', name: 'raw' })).toBe(
      'raw'
    )
    // A volume goes in its claim's folder, whatever was asked.
    expect(
      sourceFolder({ kind: 'volume', volume: 'datasets', folder: 'other' })
    ).toBe('datasets')
  })
})

describe('sourcePickRefusal', () => {
  it('takes a source whose folder and GitHub account fit those picked', () => {
    const picked = [repository('https://github.com/acme/app.git')]
    expect(
      sourcePickRefusal(picked, repository('acme/lib'), english)
    ).toBeUndefined()
    expect(
      sourcePickRefusal(
        picked,
        repository('https://gitlab.example.com/x/tool'),
        english
      )
    ).toBeUndefined()
    expect(
      sourcePickRefusal(
        picked,
        { kind: 'bucket', owner: 'data', name: 'results', folder: 'appdata' },
        english
      )
    ).toBeUndefined()
  })

  it('refuses one picked already, in a folder taken, or inside one, or around one', () => {
    const picked = [
      repository('acme/app'),
      { kind: 'bucket' as const, owner: 'data', name: 'results' },
    ]
    expect(sourcePickRefusal(picked, repository('acme/app'), english)).toBe(
      english('sources.alreadyPicked')
    )
    expect(
      sourcePickRefusal(
        picked,
        repository('https://github.com/acme/app/'),
        english
      )
    ).toBe(english('sources.folderTaken', { folder: 'app' }))
    expect(
      sourcePickRefusal(picked, repository('acme/lib', './app/lib/'), english)
    ).toBe(english('sources.folderTaken', { folder: 'app' }))
    expect(
      sourcePickRefusal(
        [repository('acme/lib', 'results/lib')],
        { kind: 'bucket', owner: 'data', name: 'results' },
        english
      )
    ).toBe(english('sources.folderTaken', { folder: 'results/lib' }))
  })

  it('refuses a GitHub repository of another account, whatever its case', () => {
    expect(
      sourcePickRefusal(
        [repository('acme/app')],
        repository('https://github.com/Other/lib.git'),
        english
      )
    ).toBe(english('sources.githubOwner', { owner: 'acme' }))
    expect(
      sourcePickRefusal(
        [repository('acme/app')],
        repository('ACME/lib'),
        english
      )
    ).toBeUndefined()
  })
})

describe('a source’s row', () => {
  it('says what the session may do with what a sandbox holds, and why not', () => {
    const app = sandboxSourceRow({
      id: 'r1',
      kind: 'repository',
      folder: 'app',
      url: 'https://github.com/acme/app.git',
      branch: 'main',
      writable: false,
      readOnlyReason: 'github_personal_token',
    })
    expect(sourceRowWords(app, english)).toEqual({
      access: english('sources.readOnly'),
      detail: english('sources.detailBranch', {
        detail: 'https://github.com/acme/app.git',
        branch: 'main',
      }),
      readOnly: english('sources.readOnlyReason', {
        reason: 'github_personal_token',
      }),
    })
    const results = sandboxSourceRow({
      id: 'b1',
      kind: 'bucket',
      folder: 'results',
      bucket: 'pw://data/results',
      writable: true,
      // A source writable after all has no reason not to be.
      readOnlyReason: 'bucket_read_only',
    })
    expect(results.readOnlyReason).toBeUndefined()
    expect(sourceRowWords(results, english).access).toBe(
      english('sources.canWrite')
    )
  })

  it('promises pushing or writing to a pick only once the platform has checked', () => {
    const pushable = pickedSourceRow(repository('acme/app'), 0)
    expect(sourceRowWords(pushable, english).access).toBeNull()
    const writable = pickedSourceRow(
      { kind: 'bucket', owner: 'data', name: 'results', writable: true },
      1
    )
    expect(writable.detail).toBe('pw://data/results')
    expect(sourceRowWords(writable, english).access).toBeNull()
    const volume = pickedSourceRow(
      { kind: 'volume', volume: 'datasets', writable: true },
      2
    )
    expect(sourceRowWords(volume, english)).toMatchObject({
      access: english('sources.canWrite'),
      detail: english('sources.volumeDetail'),
    })
  })
})

describe('sourceReachWords', () => {
  it('warns who else reaches what’s added, or that the platform couldn’t check', () => {
    expect(
      sourceReachWords({ groups: undefined, others: false }, english, format)
    ).toEqual({
      title: english('sources.uncheckedTitle'),
      lines: [english('sources.uncheckedBody')],
    })
    expect(
      sourceReachWords({ groups: [], others: false }, english, format)
    ).toBeNull()
    expect(
      sourceReachWords({ groups: ['ml', 'ops'], others: true }, english, format)
    ).toEqual({
      title: english('sources.sharedTitle'),
      lines: [
        english('sources.sharedBody', { groups: 'ml, ops' }),
        english('sources.sharedOthers'),
      ],
    })
  })
})

describe('repositorySource', () => {
  it('sends the repository as typed, without empty fields', () => {
    expect(
      repositorySource({ url: ' acme/app ', branch: ' ', folder: '' })
    ).toEqual({ kind: 'repository', url: 'acme/app' })
    expect(
      repositorySource({ url: 'acme/app', branch: 'dev ', folder: ' src' })
    ).toEqual({
      kind: 'repository',
      url: 'acme/app',
      branch: 'dev',
      folder: 'src',
    })
  })
})

describe('useSourceList', () => {
  const host = () => ({
    confirm: vi.fn(async (request: { onConfirm: () => Promise<void> }) => {
      await request.onConfirm()
    }),
    notify: vi.fn(),
  })

  it('offers volumes only with some to pick, and files only in a running sandbox', () => {
    const { result } = renderHook(
      () =>
        useSourceList({
          rows: [],
          onAdd: async () => undefined,
          onRemove: async () => undefined,
          volumes: [{ claimName: 'datasets', writable: true }],
          machine: 'm1',
          ...host(),
        }),
      { wrapper }
    )
    expect(result.current.addOptions.map(o => o.view)).toEqual([
      'repository',
      'bucket',
      'volume',
      'upload',
    ])
    const none = renderHook(
      () =>
        useSourceList({ rows: [], onRemove: async () => undefined, ...host() }),
      { wrapper }
    )
    expect(none.result.current.addOptions).toEqual([])
  })

  it('drops a refusal that answers after its form was left', async () => {
    let refuse: (refusal: unknown) => void = () => {}
    const onAdd = () => new Promise<unknown>(resolve => (refuse = resolve))
    const { result } = renderHook(
      () =>
        useSourceList({
          rows: [],
          onAdd,
          onRemove: async () => undefined,
          machine: 'm1',
          ...host(),
        }),
      { wrapper }
    )
    act(() => result.current.show('repository'))
    let added: Promise<void> | undefined
    act(() => {
      added = result.current.add(repository('acme/app'))
    })
    expect(result.current.pending).toBe(true)
    act(() => result.current.leave())
    await act(async () => {
      refuse({ code: 'forbidden' })
      await added
    })
    expect(result.current.view).toBe('list')
    expect(result.current.error).toBeNull()
  })

  it('takes a pick off without asking, and asks before a source comes off a sandbox', async () => {
    const { confirm, notify } = host()
    const onRemove = vi.fn(async () => undefined)
    const live = sandboxSourceRow({
      id: 'r1',
      kind: 'repository',
      folder: 'app',
      url: 'acme/app',
      writable: true,
    })
    const pick = pickedSourceRow(repository('acme/lib'), 0)
    const { result } = renderHook(
      () =>
        useSourceList({
          rows: [live, pick],
          onRemove,
          machine: 'm1',
          confirm,
          notify,
        }),
      { wrapper }
    )
    act(() => result.current.remove(pick))
    expect(confirm).not.toHaveBeenCalled()
    expect(onRemove).toHaveBeenCalledWith(pick)
    await act(async () => result.current.remove(live))
    expect(confirm).toHaveBeenCalledWith(
      expect.objectContaining({
        title: english('sources.removeTitle', { folder: 'app' }),
        destructive: true,
      })
    )
    expect(notify).toHaveBeenCalledWith(
      english('sources.removed', { folder: 'app' })
    )
    expect(result.current.items.map(i => i.download)).toEqual([
      '/api/code/sandboxes/m1/files?path=app',
      undefined,
    ])
  })
})

describe('useSandboxSources', () => {
  const sandbox = (
    state: 'running' | 'stopped',
    sources: Schemas['AgentSandboxSource'][] = []
  ): Schemas['AgentMachine'] => ({
    id: 'm1',
    name: 'live test',
    kind: 'pod',
    owner: 'carol',
    status: 'connected',
    claudeCodeAllowed: false,
    sandbox: {
      cluster: 'kind-dev',
      namespace: 'team-a',
      size: 'small',
      state,
      sources,
    },
  })

  it('is nothing for a machine that isn’t a sandbox', () => {
    const api = createPwCodeApi(fakeApi().client)
    const { result } = renderHook(
      () =>
        useSandboxSources({
          api,
          machine: { ...sandbox('running'), kind: 'cloud' },
          open: true,
          recheck: vi.fn(),
          update: vi.fn(),
        }),
      { wrapper }
    )
    expect(result.current).toBeNull()
  })

  it('adds only to a running sandbox, once the platform says who else reaches it', async () => {
    const targets = held()
    const failed = sandbox('running', [
      {
        id: 'r9',
        kind: 'repository',
        folder: 'lib',
        url: 'https://github.com/acme/lib.git',
        writable: false,
        error: 'fatal: repository not found',
      },
    ])
    const fake = fakeApi(call =>
      call.path === '/api/code/sandbox-targets'
        ? targets.promise.then(() => ({ body: { clusters: [] } }))
        : { body: failed }
    )
    const api = createPwCodeApi(fake.client)
    const update = vi.fn()
    const { result } = renderHook(
      () =>
        useSandboxSources({
          api,
          machine: sandbox('running'),
          open: true,
          recheck: vi.fn(),
          update,
        }),
      { wrapper }
    )
    expect(result.current?.add).toBeUndefined()
    expect(result.current?.addLoading).toBe(true)
    targets.settle()
    await waitFor(() => expect(result.current?.add).toBeDefined())
    const refused = await result.current?.add?.(repository('acme/lib'))
    expect(refused).toEqual(
      new PwCodeSourceSetupFailed('lib', 'fatal: repository not found')
    )
    expect(update).toHaveBeenCalledWith(failed)

    const stopped = renderHook(
      () =>
        useSandboxSources({
          api,
          machine: sandbox('stopped'),
          open: false,
          recheck: vi.fn(),
          update,
        }),
      { wrapper }
    )
    expect(stopped.result.current).toMatchObject({
      add: undefined,
      addLoading: false,
      addHint: english('sources.addWhileRunning'),
    })
  })
})

describe('useSandboxUpload', () => {
  it('sends each file in turn into the folder asked, saying how many arrived', async () => {
    const notify = vi.fn()
    const put = vi.fn(async (_url: string, file: { name: string }) => {
      if (file.name === 'bad.bin') {
        throw new Error('too large')
      }
    })
    const { result } = renderHook(
      () => useSandboxUpload({ machine: 'm1', put, notify }),
      { wrapper }
    )
    act(() => result.current.setFolder('/notes/'))
    await act(() =>
      result.current.upload([{ name: 'a.txt' }, { name: 'bad.bin' }])
    )
    expect(put.mock.calls.map(c => c[0])).toEqual([
      '/api/code/sandboxes/m1/files?path=notes%2Fa.txt',
      '/api/code/sandboxes/m1/files?path=notes%2Fbad.bin',
    ])
    expect(result.current.uploads.map(u => [u.name, u.text])).toEqual([
      ['a.txt', english('sources.uploadDone')],
      ['bad.bin', undefined],
    ])
    expect(notify).toHaveBeenCalledWith(
      english('sources.uploaded', { count: 1 })
    )
  })
})

/** A promise the test settles. */
function held() {
  let settle: () => void = () => {}
  const promise = new Promise<void>(resolve => {
    settle = resolve
  })
  return { promise, settle }
}
