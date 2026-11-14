// @vitest-environment jsdom
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { fakeApi } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'
import {
  FOLDER_LIMIT,
  isUnlistedDirectory,
  joinDirectory,
  listedText,
  matchingFolders,
  type PwCodeDirectories,
  parentDirectory,
  pathCompletions,
  RECENT_LIMIT,
  splitTypedPath,
  typedDirectory,
} from './directories'
import type { RecentDirectory } from './session'

const dev: PwCodeDirectories = {
  path: '/home/carol/dev',
  home: '/home/carol',
  entries: [
    { name: '.cache' },
    { name: 'conda' },
    { name: 'core', repository: true },
    { name: 'Core-docs', repository: true },
    { name: 'encore' },
  ],
}

const recent = (path: string): RecentDirectory => ({
  path,
  name: path.slice(path.lastIndexOf('/') + 1),
  sessions: 1,
  updatedAt: '2026-11-12T10:00:00Z',
})

const recents = [recent('/home/carol/dev/core'), recent('/srv/app')]

describe('splitTypedPath', () => {
  it.each([
    ['/home/carol/dev/co', '/home/carol/dev', 'co'],
    ['/home/carol/dev/', '/home/carol/dev', ''],
    ['/', '/', ''],
    ['/ho', '/', 'ho'],
    ['~', '~', ''],
    ['~/', '~', ''],
    ['~/dev/co', '~/dev', 'co'],
  ])('reads %s as a name in a directory', (typed, parent, partial) => {
    expect(splitTypedPath(typed)).toEqual({ parent, partial })
  })

  it('reads text that starts nowhere from the home directory', () => {
    expect(splitTypedPath('')).toEqual({ parent: '~', partial: '' })
    expect(splitTypedPath('core')).toEqual({ parent: '~', partial: 'core' })
    expect(splitTypedPath('dev/co')).toEqual({ parent: '~/dev', partial: 'co' })
    expect(splitTypedPath('  /srv')).toEqual({ parent: '/', partial: 'srv' })
  })
})

describe('typedDirectory', () => {
  it('names an absolute path without the separator it ends at', () => {
    expect(typedDirectory(' /home/carol/dev/ ', undefined)).toBe(
      '/home/carol/dev'
    )
    expect(typedDirectory('/', undefined)).toBe('/')
  })

  it('reads ~ as the home directory once it is known', () => {
    expect(typedDirectory('~/dev/', '/home/carol')).toBe('/home/carol/dev')
    expect(typedDirectory('~', '/home/carol')).toBe('/home/carol')
    expect(typedDirectory('~/dev', undefined)).toBeNull()
  })

  // A relative path would root the agent wherever the daemon was started.
  it('names nothing for a relative path', () => {
    expect(typedDirectory('core', '/home/carol')).toBeNull()
    expect(typedDirectory('', '/home/carol')).toBeNull()
  })
})

describe('the path helpers', () => {
  it('join a folder to the directory that holds it', () => {
    expect(joinDirectory('/home/carol', 'dev')).toBe('/home/carol/dev')
    expect(joinDirectory('/', 'srv')).toBe('/srv')
  })

  it('find the directory that holds a path, up to the root', () => {
    expect(parentDirectory('/home/carol/dev')).toBe('/home/carol')
    expect(parentDirectory('/home/')).toBe('/')
    expect(parentDirectory('/')).toBeNull()
  })

  it('end a listed path at a separator', () => {
    expect(listedText('/home/carol')).toBe('/home/carol/')
    expect(listedText('/')).toBe('/')
  })
})

describe('matchingFolders', () => {
  const names = (partial: string) =>
    matchingFolders(dev, partial).map(entry => entry.name)

  it('lists every folder but the hidden ones before a name is typed', () => {
    expect(names('')).toEqual(['conda', 'core', 'Core-docs', 'encore'])
  })

  it('puts the name typed first, then names that start with it, in any case', () => {
    expect(names('core')).toEqual(['core', 'Core-docs', 'encore'])
    expect(names('CO')).toEqual(['conda', 'core', 'Core-docs', 'encore'])
    expect(names('Core-docs')).toEqual(['Core-docs'])
  })

  it('shows hidden folders once the name starts with a dot', () => {
    expect(names('.')).toEqual(['.cache'])
    expect(names('ca')).toEqual([])
  })
})

describe('pathCompletions', () => {
  const rows = (
    typed: string,
    over: Partial<Parameters<typeof pathCompletions>[0]> = {}
  ) =>
    pathCompletions({
      typed,
      untouched: false,
      listing: dev,
      recents,
      ...over,
    }).rows

  it('offers the listed directory itself first, then the way up and its folders', () => {
    expect(rows('/home/carol/dev/')).toEqual([
      { kind: 'use', path: '/home/carol/dev', listed: true },
      { kind: 'up', path: '/home/carol' },
      {
        kind: 'folder',
        path: '/home/carol/dev/conda',
        name: 'conda',
        repository: false,
      },
      {
        kind: 'folder',
        path: '/home/carol/dev/core',
        name: 'core',
        repository: true,
      },
      {
        kind: 'folder',
        path: '/home/carol/dev/Core-docs',
        name: 'Core-docs',
        repository: true,
      },
      {
        kind: 'folder',
        path: '/home/carol/dev/encore',
        name: 'encore',
        repository: false,
      },
    ])
  })

  it('offers only the folders a typed name matches', () => {
    expect(rows('/home/carol/dev/enc')).toEqual([
      {
        kind: 'folder',
        path: '/home/carol/dev/encore',
        name: 'encore',
        repository: false,
      },
    ])
    expect(rows('/home/carol/dev/zzz')).toEqual([])
  })

  it('has no way up from the root', () => {
    const root = { path: '/', entries: [{ name: 'srv' }] }
    expect(rows('/', { listing: root }).map(row => row.kind)).toEqual([
      'use',
      'folder',
    ])
  })

  it('leads with the recent directories until the text is edited', () => {
    const untouched = rows('/home/carol/dev/', { untouched: true })
    expect(untouched.slice(0, 3)).toEqual([
      { kind: 'use', path: '/home/carol/dev', listed: true },
      { kind: 'recent', path: '/home/carol/dev/core', name: 'core' },
      { kind: 'recent', path: '/srv/app', name: 'app' },
    ])
    expect(rows('/home/carol/dev/').some(row => row.kind === 'recent')).toBe(
      false
    )
  })

  it('does not repeat the directory it already offers among the recent ones', () => {
    const listing = { ...dev, path: '/home/carol/dev/core', entries: [] }
    expect(
      rows('/home/carol/dev/core/', { untouched: true, listing })
        .filter(row => row.kind === 'recent')
        .map(row => row.path)
    ).toEqual(['/srv/app'])
  })

  it('leads with no more recent directories than fit above the folders', () => {
    const many = Array.from({ length: RECENT_LIMIT + 3 }, (_, i) =>
      recent(`/work/run-${i}`)
    )
    expect(
      rows('/home/carol/dev/', { untouched: true, recents: many }).filter(
        row => row.kind === 'recent'
      )
    ).toHaveLength(RECENT_LIMIT)
  })

  it('finds a recent directory by any part of its path once a name is typed', () => {
    const home = { ...dev, path: '/home/carol', entries: [{ name: 'apps' }] }
    expect(rows('APP', { listing: home })).toEqual([
      { kind: 'recent', path: '/srv/app', name: 'app' },
      {
        kind: 'folder',
        path: '/home/carol/apps',
        name: 'apps',
        repository: false,
      },
    ])
  })

  it('puts a recent directory named as typed ahead of one only its path matches', () => {
    const under = [recent('/work/core/docs'), recent('/srv/core')]
    expect(
      rows('core', { listing: undefined, recents: under }).map(row => row.path)
    ).toEqual(['/srv/core', '/work/core/docs'])
  })

  it('offers an absolute path as typed while nothing lists it', () => {
    expect(rows('/scratch/run/', { listing: undefined })).toEqual([
      { kind: 'use', path: '/scratch/run', listed: false },
    ])
    expect(rows('~/dev', { listing: undefined })).toEqual([])
    expect(rows('run', { listing: undefined })).toEqual([])
  })

  it('says when it leaves folders out', () => {
    const crowded = {
      path: '/data',
      entries: Array.from({ length: FOLDER_LIMIT + 1 }, (_, i) => ({
        name: `run-${i}`,
      })),
    }
    const all = pathCompletions({
      typed: '/data/',
      untouched: false,
      listing: crowded,
      recents: [],
    })
    expect(all.cut).toBe(true)
    expect(all.rows.filter(row => row.kind === 'folder')).toHaveLength(
      FOLDER_LIMIT
    )
    expect(
      pathCompletions({
        typed: '/data/run-10',
        untouched: false,
        listing: crowded,
        recents: [],
      }).cut
    ).toBe(false)
    expect(
      pathCompletions({
        typed: '/home/carol/dev/',
        untouched: false,
        listing: { ...dev, truncated: true },
        recents: [],
      }).cut
    ).toBe(true)
  })
})

describe('isUnlistedDirectory', () => {
  it('tells a path that is no readable directory from any other failure', () => {
    expect(isUnlistedDirectory({ code: 'agents_workspace_invalid' })).toBe(true)
    expect(isUnlistedDirectory({ code: 'agents_unreachable' })).toBe(false)
    expect(isUnlistedDirectory(null)).toBe(false)
  })
})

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

describe('usePathCompletion', () => {
  const listings = '/api/code/machines/m1/directories'

  function renderCompletion(
    typed: string,
    answer: Parameters<typeof fakeApi>[0] = () => ({ body: dev }),
    listable = true
  ) {
    const fake = fakeApi(answer)
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(
      ({ typed }: { typed: string }) =>
        api.usePathCompletion({
          machine: 'm1',
          listable,
          typed,
          untouched: false,
          recents,
        }),
      { wrapper, initialProps: { typed } }
    )
    return { ...fake, ...hook }
  }

  it('lists the directory the text points at, once for every name typed in it', async () => {
    const { result, rerender, calls } = renderCompletion('/home/carol/dev/')
    expect(result.current.loading).toBe(true)
    expect(result.current.rows).toEqual([
      { kind: 'use', path: '/home/carol/dev', listed: false },
    ])
    await waitFor(() => expect(result.current.listing).toEqual(dev))
    expect(result.current.loading).toBe(false)
    rerender({ typed: '/home/carol/dev/co' })
    rerender({ typed: '/home/carol/dev/core' })
    expect(result.current.rows[0]).toMatchObject({
      kind: 'folder',
      path: '/home/carol/dev/core',
    })
    expect(calls).toHaveLength(1)
    expect(calls[0]).toMatchObject({
      path: listings,
      query: { path: '/home/carol/dev' },
    })
  })

  it('asks the machine for a name past what one answer lists', async () => {
    const { result, rerender, calls } = renderCompletion('/data/', call =>
      'filter' in call.query
        ? { body: { path: '/data', entries: [{ name: 'zz-results' }] } }
        : {
            body: {
              path: '/data',
              entries: [{ name: 'run-1' }],
              truncated: true,
            },
          }
    )
    await waitFor(() => expect(result.current.cut).toBe(true))
    rerender({ typed: '/data/res' })
    await waitFor(() =>
      expect(result.current.rows).toEqual([
        {
          kind: 'folder',
          path: '/data/zz-results',
          name: 'zz-results',
          repository: false,
        },
      ])
    )
    expect(calls.at(-1)?.query).toEqual({ path: '/data', filter: 'res' })
    expect(result.current.cut).toBe(false)
  })

  it('keeps the typed path on offer when the directory cannot be listed', async () => {
    const { result } = renderCompletion('/home/', () => ({
      status: 422,
      body: { code: 'agents_workspace_invalid', message: 'not readable' },
    }))
    await waitFor(() =>
      expect(isUnlistedDirectory(result.current.error)).toBe(true)
    )
    expect(result.current.rows).toEqual([
      { kind: 'use', path: '/home', listed: false },
    ])
  })

  it('asks nothing of a machine that cannot list its folders', () => {
    const { result, calls } = renderCompletion('core', undefined, false)
    expect(calls).toHaveLength(0)
    expect(result.current.loading).toBe(false)
    expect(result.current.rows).toEqual([
      { kind: 'recent', path: '/home/carol/dev/core', name: 'core' },
    ])
  })
})
