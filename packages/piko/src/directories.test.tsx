// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { createTranslator, IntlProvider } from 'use-intl'
import en from '../locales/en'
import { fakeApi } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'
import {
  browseStart,
  directoryChip,
  FOLDER_LIMIT,
  folderProblem,
  folderCommand,
  isUnlistedDirectory,
  joinDirectory,
  listedText,
  matchingFolders,
  type PwCodeDirectories,
  parentDirectory,
  pathCompletions,
  pathNote,
  pathSections,
  pickedOnClose,
  RECENT_LIMIT,
  splitTypedPath,
  typedDirectory,
  visibleFolders,
} from './directories'
import type { PwCodeTranslator } from './messages'
import type { RecentDirectory } from './session'

const t = createTranslator({
  locale: 'en',
  messages: en,
  namespace: 'agents',
}) as unknown as PwCodeTranslator<'agents'>

describe('additional folders', () => {
  it('keeps the launch shortcut separate from the bare picker command and other prompts', () => {
    expect(folderCommand('/add-dir')).toEqual({ args: '', path: '' })
    expect(folderCommand('/add-directory /docs')).toBeNull()
    expect(folderCommand('use /add-dir /docs')).toBeNull()
    expect(folderCommand(' /add-dir "/shared data" ')?.path).toBe(
      '/shared data'
    )
    expect(folderCommand('/add-dir ../docs')?.path).toBe('../docs')
    expect(folderCommand('\u0085/add-dir\u0085/docs')?.path).toBe('/docs')
    expect(folderCommand('/add-dir \uFEFF/docs')?.path).toBe('\uFEFF/docs')
    expect(folderCommand('/add-dir --remember /docs')?.path).toBe('')
    expect(folderCommand('/add-dir --ReMeMbEr /docs')?.path).toBe('')
    expect(folderCommand('/add-dir --remembered')?.path).toBe('--remembered')
  })

  it('rejects empty, unsafe or duplicate paths without closing the picker', () => {
    for (const path of [' ', '/data\nother', '/data\u0000']) {
      expect(folderProblem(path, [], t)).toBe(t('start.invalidFolder'))
    }
    expect(folderProblem('/docs', ['/docs'], t)).toBe(t('start.alreadyAdded'))
    expect(folderProblem('/data files', ['/docs'], t)).toBeNull()
  })
})

const describeError = (error: unknown) =>
  `refused: ${(error as { code?: string } | null)?.code}`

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

describe('visibleFolders', () => {
  it('leaves hidden folders out until they are asked for', () => {
    const names = (showHidden: boolean) =>
      visibleFolders(dev, showHidden).map(entry => entry.name)
    expect(names(false)).toEqual(['conda', 'core', 'Core-docs', 'encore'])
    expect(names(true)).toEqual([
      '.cache',
      'conda',
      'core',
      'Core-docs',
      'encore',
    ])
    expect(visibleFolders({ path: '/empty', entries: null }, true)).toEqual([])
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

describe('pathSections', () => {
  const sections = (
    typed: string,
    over: Partial<Parameters<typeof pathCompletions>[0]> = {}
  ) => {
    const untouched = over.untouched ?? false
    const { rows } = pathCompletions({
      typed,
      untouched,
      listing: dev,
      recents,
      ...over,
    })
    return pathSections(rows, { typed, untouched }, t)
  }
  const outline = (typed: string, over = {}) =>
    sections(typed, over).map(section => ({
      label: section.label,
      rows: section.rows.map(row => row.path),
    }))

  it('heads the folders as the directory listed below the recent directories', () => {
    expect(outline('/home/carol/dev/', { untouched: true })).toEqual([
      { label: undefined, rows: ['/home/carol/dev'] },
      { label: 'Recent', rows: ['/home/carol/dev/core', '/srv/app'] },
      {
        label: 'In this directory',
        rows: [
          '/home/carol',
          '/home/carol/dev/conda',
          '/home/carol/dev/core',
          '/home/carol/dev/Core-docs',
          '/home/carol/dev/encore',
        ],
      },
    ])
  })

  it('restores the initial sections when the field is cleared', () => {
    expect(outline('')).toEqual(outline('', { untouched: true }))
  })

  it('heads the folders as the home directory below recent directories found by name', () => {
    const home = { ...dev, path: '/home/carol', entries: [{ name: 'apps' }] }
    expect(outline('app', { listing: home })).toEqual([
      { label: 'Recent', rows: ['/srv/app'] },
      { label: 'In the home directory', rows: ['/home/carol/apps'] },
    ])
  })

  it('leaves the folders unheaded with no recent directory above them', () => {
    expect(outline('/home/carol/dev/co')).toEqual([
      {
        label: undefined,
        rows: [
          '/home/carol/dev/conda',
          '/home/carol/dev/core',
          '/home/carol/dev/Core-docs',
          '/home/carol/dev/encore',
        ],
      },
    ])
    expect(outline('/home/carol/dev/zzz')).toEqual([])
  })

  it('says what choosing each row does, and where a recent one is', () => {
    const rows = sections('/home/carol/dev/', { untouched: true }).flatMap(
      section => section.rows
    )
    expect(
      rows.map(({ kind, opens, detail }) => ({ kind, opens, detail }))
    ).toEqual([
      { kind: 'use', opens: false, detail: 'Use this directory' },
      { kind: 'recent', opens: false, detail: '/home/carol/dev' },
      { kind: 'recent', opens: false, detail: '/srv' },
      { kind: 'up', opens: true, detail: '/home/carol' },
      { kind: 'folder', opens: false, detail: undefined },
      { kind: 'folder', opens: false, detail: undefined },
      { kind: 'folder', opens: false, detail: undefined },
      { kind: 'folder', opens: false, detail: undefined },
    ])
    expect(
      sections('/scratch/run/', { listing: undefined })[0]?.rows[0]?.detail
    ).toBe('Use this path as typed')
  })
})

describe('pathNote', () => {
  const note = (over: Partial<Parameters<typeof pathNote>[0]> = {}) => {
    const typed = over.typed ?? '/home/carol/dev/'
    const listing = 'listing' in over ? over.listing : dev
    return pathNote(
      {
        typed,
        listable: true,
        loading: false,
        error: undefined,
        listing,
        cut: false,
        rows: pathCompletions({ typed, untouched: false, listing, recents })
          .rows,
        ...over,
      },
      t,
      describeError
    )
  }

  it('says when the machine cannot list its directories, whatever else holds', () => {
    expect(note({ listable: false, loading: true })).toBe(
      'piko on this machine is too old to list its directories. Type a path, or update pw there.'
    )
  })

  it('says nothing while the directory is listed, or once it lists folders', () => {
    expect(note({ loading: true, listing: undefined })).toBeNull()
    expect(note()).toBeNull()
    expect(note({ listing: undefined })).toBeNull()
  })

  it('names the directory that could not be listed, and words any other failure', () => {
    const unlisted = { code: 'agents_workspace_invalid' }
    expect(
      note({ typed: '/scratch/run/', listing: undefined, error: unlisted })
    ).toBe('No directory at /scratch/run, or this account cannot read it.')
    expect(
      note({ listing: undefined, error: { code: 'agents_unreachable' } })
    ).toBe('refused: agents_unreachable')
  })

  it('says when folders are left out', () => {
    expect(note({ cut: true })).toBe(
      'More directories than fit here. Type a name to narrow them.'
    )
  })

  it('says why no folder is listed', () => {
    expect(note({ typed: '/home/carol/dev/zzz' })).toBe(
      'No directory here matches “zzz”.'
    )
    expect(note({ listing: { path: '/home/carol/dev', entries: [] } })).toBe(
      'No directories in here.'
    )
  })
})

describe('browseStart', () => {
  it('opens at the directory listed, else at the one typed, else at home', () => {
    expect(browseStart('/home/carol/dev/co', dev)).toBe('/home/carol/dev')
    expect(browseStart('/scratch/run/', undefined)).toBe('/scratch/run')
    expect(browseStart('~/nope/', undefined)).toBe('')
    expect(browseStart('core', undefined)).toBe('')
  })
})

describe('pickedOnClose', () => {
  const left = (typed: string, edited = true) => ({
    typed,
    home: '/home/carol',
    edited,
  })

  it('picks the directory an edited path names', () => {
    expect(pickedOnClose(left('/srv/app/'), '/home/carol/dev')).toBe('/srv/app')
    expect(pickedOnClose(left('~/dev/'), '')).toBe('/home/carol/dev')
  })

  it('picks nothing unedited, already chosen, or not absolute', () => {
    expect(pickedOnClose(left('/srv/app', false), '/home/carol/dev')).toBeNull()
    expect(
      pickedOnClose(left('/home/carol/dev/'), '/home/carol/dev')
    ).toBeNull()
    expect(pickedOnClose(left('core'), '/home/carol/dev')).toBeNull()
    expect(
      pickedOnClose({ typed: '~/dev', home: undefined, edited: true }, '')
    ).toBeNull()
  })
})

describe('directoryChip', () => {
  it('names the directory by its last segment, and asks for one while there is none', () => {
    expect(directoryChip('/home/carol/dev/core', t)).toEqual({
      text: 'core',
      label: 'Working directory: /home/carol/dev/core',
    })
    expect(directoryChip('', t)).toEqual({
      text: 'Choose a directory',
      label: 'Choose a directory',
    })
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
      <IntlProvider locale='en' timeZone='UTC' messages={en}>
        {children}
      </IntlProvider>
    </SWRConfig>
  )
}

describe('usePathCompletion', () => {
  const listings = '/api/code/machines/m1/directories'

  function renderCompletion(
    typed: string,
    answer: Parameters<typeof fakeApi>[0] = () => ({ body: dev }),
    machine: { id: string; directories?: boolean; remoteStart?: boolean } = {
      id: 'm1',
      directories: true,
    },
    addingTo?: string
  ) {
    const fake = fakeApi(answer)
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(
      ({ typed }: { typed: string }) =>
        api.usePathCompletion({
          machine,
          addingTo,
          typed,
          untouched: false,
          recents,
          describeError,
        }),
      { wrapper, initialProps: { typed } }
    )
    return { ...fake, ...hook }
  }

  it('filters recent directories by name alongside folders in the workspace', async () => {
    const { result, calls } = renderCompletion(
      'APP',
      () => ({ body: { path: '/work', entries: [{ name: 'apps' }] } }),
      { id: 'm1', directories: true, remoteStart: true },
      '/work'
    )
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(calls[0]?.query).toEqual({ path: '/work' })
    expect(result.current.rows.map(row => [row.kind, row.path])).toEqual([
      ['recent', '/srv/app'],
      ['folder', '/work/apps'],
    ])
  })

  it('brings recent directories back when the additional path is cleared', () => {
    const { result, rerender } = renderCompletion(
      'missing',
      undefined,
      { id: 'm1' },
      '/work'
    )
    expect(result.current.rows.map(row => row.path)).toEqual(['/work/missing'])
    rerender({ typed: '' })
    expect(result.current.rows.map(row => row.path)).toEqual([
      '/home/carol/dev/core',
      '/srv/app',
    ])
  })

  it('completes an additional relative path from the workspace rather than home', async () => {
    const { result, calls, rerender } = renderCompletion(
      '../core',
      undefined,
      { id: 'm1', directories: true, remoteStart: true },
      '/home/carol/dev/app'
    )
    await waitFor(() => expect(result.current.listing).toEqual(dev))
    expect(calls[0]?.query).toEqual({ path: '/home/carol/dev' })
    expect(result.current.rows[0]?.path).toBe('/home/carol/dev/core')
    rerender({ typed: '../' })
    expect(result.current.rows[0]?.path).toBe('/home/carol/dev')
  })

  it('lists the directory the text points at, once for every name typed in it', async () => {
    const { result, rerender, calls } = renderCompletion('/home/carol/dev/')
    expect(result.current.loading).toBe(true)
    expect(result.current.rows).toEqual([
      {
        kind: 'use',
        path: '/home/carol/dev',
        listed: false,
        opens: false,
        detail: 'Use this path as typed',
      },
    ])
    expect(result.current.note).toBeNull()
    expect(result.current.canBrowse).toBe(true)
    expect(result.current.browseFrom).toBe('/home/carol/dev')
    await waitFor(() => expect(result.current.listing).toEqual(dev))
    expect(result.current.loading).toBe(false)
    expect(result.current.rows).toEqual(
      result.current.sections.flatMap(section => section.rows)
    )
    expect(result.current.rows.map(row => row.kind)).toEqual([
      'use',
      'up',
      'folder',
      'folder',
      'folder',
      'folder',
    ])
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
    expect(result.current.note).toBe(
      'More directories than fit here. Type a name to narrow them.'
    )
    rerender({ typed: '/data/res' })
    await waitFor(() =>
      expect(result.current.rows).toEqual([
        {
          kind: 'folder',
          path: '/data/zz-results',
          name: 'zz-results',
          repository: false,
          opens: false,
          detail: undefined,
        },
      ])
    )
    expect(calls.at(-1)?.query).toEqual({ path: '/data', filter: 'res' })
    expect(result.current.cut).toBe(false)
    expect(result.current.note).toBeNull()
  })

  it('keeps the typed path on offer when the directory cannot be listed', async () => {
    const { result } = renderCompletion('/home/', () => ({
      status: 422,
      body: { code: 'agents_workspace_invalid', message: 'not readable' },
    }))
    await waitFor(() =>
      expect(isUnlistedDirectory(result.current.error)).toBe(true)
    )
    expect(result.current.rows.map(row => [row.kind, row.path])).toEqual([
      ['use', '/home'],
    ])
    expect(result.current.note).toBe(
      'No directory at /home, or this account cannot read it.'
    )
    expect(result.current.browseFrom).toBe('/home')
  })

  it('asks nothing of a machine that cannot list its folders, nor offers to browse them', () => {
    const older = renderCompletion('core', undefined, { id: 'm1' })
    expect(older.result.current.canBrowse).toBe(false)
    expect(older.calls).toHaveLength(0)
    older.unmount()
    const { result, calls } = renderCompletion('core', undefined, {
      id: 'm1',
      directories: false,
    })
    expect(result.current.canBrowse).toBe(false)
    expect(calls).toHaveLength(0)
    expect(result.current.loading).toBe(false)
    expect(result.current.sections).toEqual([
      {
        key: 'recent',
        label: 'Recent',
        rows: [
          {
            kind: 'recent',
            path: '/home/carol/dev/core',
            name: 'core',
            opens: false,
            detail: '/home/carol/dev',
          },
        ],
      },
    ])
    expect(result.current.note).toBe(
      'piko on this machine is too old to list its directories. Type a path, or update pw there.'
    )
  })
})

describe('useStartDirectories', () => {
  const listings = '/api/code/machines/m1/directories'
  const invalid = { code: 'agents_workspace_invalid', message: 'invalid' }
  type Options = Parameters<
    ReturnType<typeof createPwCodeApi>['useStartDirectories']
  >[0]
  const unlisted = (path: string) => ({
    path,
    text: `No directory at ${path}, or this account cannot read it.`,
  })

  const refusedIn = (...startedIn: string[]) => ({
    start: { error: invalid, startedIn },
  })

  function renderChecks(
    options: Partial<Options>,
    /** The directories the machine has, which a test adds to and removes from. */
    has: Set<string> = new Set()
  ) {
    const fake = fakeApi(({ query }) =>
      has.has(query['path'] ?? '')
        ? { body: { path: query['path'], entries: [] } }
        : { status: 422, body: invalid }
    )
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(
      (over: Partial<Options>) =>
        api.useStartDirectories({
          machine: { id: 'm1', directories: true },
          directory: '/work',
          start: { error: null, startedIn: [] },
          ...options,
          ...over,
        }),
      { wrapper, initialProps: {} }
    )
    return { ...fake, ...hook }
  }

  it('names each directory the machine has none at before anything is sent', async () => {
    const { result, calls } = renderChecks(
      { directory: '/gone', addDirs: ['/docs', '/lost'] },
      new Set(['/docs'])
    )
    expect(result.current.problems).toEqual([])
    await waitFor(() =>
      expect(result.current.problems).toEqual([
        unlisted('/gone'),
        unlisted('/lost'),
      ])
    )
    expect(calls.map(call => [call.path, call.query])).toEqual([
      [listings, { path: '/gone' }],
      [listings, { path: '/docs' }],
      [listings, { path: '/lost' }],
    ])
  })

  it('keeps a known problem while a folder added is checked, and drops it once another directory is chosen', async () => {
    const { result, rerender } = renderChecks(
      { directory: '/gone' },
      new Set(['/docs', '/work'])
    )
    await waitFor(() =>
      expect(result.current.problems).toEqual([unlisted('/gone')])
    )
    rerender({ addDirs: ['/docs'] })
    expect(result.current.problems).toEqual([unlisted('/gone')])
    rerender({ directory: '/work' })
    expect(result.current.problems).toEqual([])
  })

  it('does not hold what one machine lacks against another', async () => {
    const { result, rerender } = renderChecks({ directory: '/gone' })
    await waitFor(() => expect(result.current.problems).toHaveLength(1))
    rerender({ machine: { id: 'm2', directories: false } })
    expect(result.current.problems).toEqual([])
  })

  it('finds the directory at fault when a start is refused over one that has gone since', async () => {
    const has = new Set(['/work', '/docs'])
    const { result, rerender, calls } = renderChecks(
      { addDirs: ['/docs'] },
      has
    )
    await waitFor(() => expect(calls).toHaveLength(2))
    expect(result.current.problems).toEqual([])
    has.delete('/docs')
    rerender(refusedIn('/work', '/docs'))
    expect(result.current.error).toBe(invalid)
    await waitFor(() =>
      expect(result.current.problems).toEqual([unlisted('/docs')])
    )
    expect(result.current.error).toBeNull()
  })

  it('names the only directory of a refused start on a machine that cannot list its folders', () => {
    const { result, calls } = renderChecks({
      machine: { id: 'm1' },
      directory: '/gone',
      ...refusedIn('/gone'),
    })
    expect(result.current).toEqual({
      problems: [unlisted('/gone')],
      error: null,
    })
    expect(calls).toHaveLength(0)
  })

  it('leaves any other failure of the start to be shown, and finds no fault when the machine does not answer', async () => {
    const offline = { code: 'agents_unreachable' }
    const { result, answer, rerender, calls } = renderChecks({
      start: { error: offline, startedIn: ['/work'] },
    })
    answer(() => ({ status: 502, body: offline }))
    rerender({ directory: '/other' })
    await waitFor(() => expect(calls).toHaveLength(2))
    await waitFor(() => expect(result.current.problems).toEqual([]))
    expect(result.current.error).toBe(offline)
  })

  it('names the directory a start was refused over though another is chosen by then', async () => {
    const { result } = renderChecks(
      { directory: '/newer', ...refusedIn('/gone') },
      new Set(['/newer'])
    )
    await waitFor(() =>
      expect(result.current).toEqual({
        problems: [unlisted('/gone')],
        error: null,
      })
    )
    const older = renderChecks({
      machine: { id: 'm1' },
      directory: '/newer',
      ...refusedIn('/gone'),
    })
    expect(older.result.current.problems).toEqual([unlisted('/gone')])
  })

  it('takes back what it said of a refused start once the directory is made', async () => {
    const has = new Set<string>()
    const { result, rerender } = renderChecks(
      { directory: '/gone', ...refusedIn('/gone') },
      has
    )
    await waitFor(() =>
      expect(result.current.problems).toEqual([unlisted('/gone')])
    )
    has.add('/gone')
    act(() => {
      window.dispatchEvent(new Event('online'))
    })
    await waitFor(() => expect(result.current.problems).toEqual([]))
    expect(result.current.error).toBeNull()

    rerender(refusedIn('/gone'))
    expect(result.current.error).toBeNull()
  })

  it('still shows a refusal that no directory explains', async () => {
    const { result, calls } = renderChecks(
      refusedIn('/work'),
      new Set(['/work'])
    )
    await waitFor(() => expect(calls.length).toBeGreaterThan(0))
    await waitFor(() => expect(result.current.problems).toEqual([]))
    expect(result.current.error).toBe(invalid)
  })

  it('names a missing directory though another never answers', async () => {
    const { result, answer, rerender } = renderChecks({ directory: '' })
    answer(({ query }) =>
      query['path'] === '/gone'
        ? { status: 422, body: invalid }
        : { status: 502, body: { code: 'agents_unreachable' } }
    )
    rerender({ directory: '/gone', addDirs: ['/hung'] })
    await waitFor(() =>
      expect(result.current.problems).toEqual([unlisted('/gone')])
    )
  })

  it('keeps naming a missing directory that does not answer when checked again', async () => {
    const { result, answer, rerender, calls } = renderChecks(
      { directory: '/gone', addDirs: ['/docs'] },
      new Set(['/docs'])
    )
    await waitFor(() =>
      expect(result.current.problems).toEqual([unlisted('/gone')])
    )
    const before = calls.length
    answer(({ query }) =>
      query['path'] === '/gone'
        ? { status: 502, body: { code: 'agents_unreachable' } }
        : { body: { path: query['path'], entries: [] } }
    )
    rerender(refusedIn('/gone', '/docs'))
    await waitFor(() => expect(calls).toHaveLength(before + 2))
    await act(() => new Promise(resolve => setTimeout(resolve, 0)))
    expect(result.current).toEqual({
      problems: [unlisted('/gone')],
      error: null,
    })
  })

  it('asks nothing until a machine and directory are chosen', () => {
    const { calls } = renderChecks({ machine: undefined })
    const none = renderChecks({ directory: '' })
    expect([...calls, ...none.calls]).toHaveLength(0)
  })
})

describe('useDirectoryTree', () => {
  const machine = { id: 'm1', name: 'Workstation' }
  const home = { path: '/home/carol', home: '/home/carol', entries: [] }

  function renderTree(from: string, answer: Parameters<typeof fakeApi>[0]) {
    const fake = fakeApi(answer)
    const api = createPwCodeApi(fake.client)
    return {
      ...fake,
      ...renderHook(() => api.useDirectoryTree(machine, from), { wrapper }),
    }
  }

  it('opens at the directory given, asking nothing, and moves up a directory at a time', () => {
    const { result, calls } = renderTree('/home/carol/dev', () => ({
      body: dev,
    }))
    expect(calls).toHaveLength(0)
    expect(result.current).toMatchObject({
      root: '/home/carol/dev',
      title: 'dev',
      above: '/home/carol',
      error: undefined,
    })
    act(() => result.current.goUp())
    expect(result.current).toMatchObject({
      root: '/home/carol',
      title: 'carol',
      above: '/home',
    })
    act(() => result.current.goUp())
    act(() => result.current.goUp())
    expect(result.current).toMatchObject({ root: '/', title: '/', above: null })
    act(() => result.current.goUp())
    expect(result.current.root).toBe('/')
  })

  it('opens at the home directory when given none, named for the machine until it is found', async () => {
    const { result, calls } = renderTree('', () => ({ body: home }))
    expect(result.current).toMatchObject({
      root: undefined,
      title: 'Workstation',
      above: null,
    })
    await waitFor(() => expect(result.current.root).toBe('/home/carol'))
    expect(result.current.title).toBe('carol')
    expect(calls[0]?.query).toEqual({ path: '~' })
  })

  it('says why the home directory could not be found', async () => {
    const { result } = renderTree('', () => ({
      status: 422,
      body: { code: 'agents_workspace_invalid', message: 'not readable' },
    }))
    await waitFor(() =>
      expect(isUnlistedDirectory(result.current.error)).toBe(true)
    )
    expect(result.current.root).toBeUndefined()
  })
})
