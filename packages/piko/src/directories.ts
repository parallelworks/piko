// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import { useEffect, useRef, useState } from 'react'
import useSWR from 'swr'
import type {
  PwCodeClient,
  PwCodeQuery,
  PwCodeResult,
  Schemas,
} from './apiClient'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { createQuery } from './query'
import { pathBasename, type RecentDirectory } from './session'

type Translate = PwCodeTranslator<'agents'>

/** The folders in one directory of a machine. */
export type PwCodeDirectories = Schemas['AgentDirectories']

/** What typed text points at: the directory to list, and the start of a folder's name in it. */
export interface TypedPath {
  parent: string
  partial: string
}

/** Text that starts at neither the root nor ~ is read from the home directory, so a bare name finds a folder there. */
export function splitTypedPath(typed: string): TypedPath {
  const text = typed.trimStart()
  const path =
    text.startsWith('/') || text === '~' || text.startsWith('~/')
      ? text
      : `~/${text}`
  if (path === '~') {
    return { parent: '~', partial: '' }
  }
  const cut = path.lastIndexOf('/')
  return { parent: path.slice(0, cut) || '/', partial: path.slice(cut + 1) }
}

const withoutTrailingSlashes = (path: string) => path.replace(/\/+$/, '') || '/'

/** The absolute path typed text names, with ~ read as `home`; null while it names none. */
export function typedDirectory(
  typed: string,
  home: string | undefined
): string | null {
  const text = typed.trim()
  if (text.startsWith('/')) {
    return withoutTrailingSlashes(text)
  }
  if (home && (text === '~' || text.startsWith('~/'))) {
    return withoutTrailingSlashes(`${home}${text.slice(1)}`)
  }
  return null
}

// v7.140 supported remote --add-dir and /add-dir one release before folder listings.
export function supportsAddDir(
  machine:
    | { directories?: boolean | undefined; pwVersion?: string | undefined }
    | undefined
): boolean {
  return (
    machine?.directories === true ||
    /^v?7\.140\.\d+\b/.test(machine?.pwVersion ?? '')
  )
}

export function folderCommand(
  typed: string
): { args: string; path: string } | null {
  // Go's unicode.IsSpace includes U+0085 but not U+FEFF, which can be part of a name.
  const match = /^[\s\u0085]*\/add-dir(?:\p{White_Space}+([\s\S]*))?$/u.exec(
    typed
  )
  if (!match) {
    return null
  }
  const args = match[1]?.replace(/\p{White_Space}+$/u, '') ?? ''
  // Match the daemon's unquotePath: paired quotes only, with no shell expansion.
  const path = /^--remember(?:\p{White_Space}|$)/iu.test(args)
    ? ''
    : args.replace(/^(["'])([\s\S]*)\1$/, '$2')
  return { args, path }
}

const invalidFolder = (path: string) => !path.trim() || /\p{Cc}/u.test(path)

export function folderProblem(
  path: string,
  present: readonly string[],
  t: Translate
): string | null {
  if (invalidFolder(path)) {
    return t('start.invalidFolder')
  }
  return present.includes(path) ? t('start.alreadyAdded') : null
}

export const joinDirectory = (parent: string, name: string): string =>
  parent.endsWith('/') ? `${parent}${name}` : `${parent}/${name}`

// Bind relative grants when chosen, before a different recent workspace can become the default.
export function folderPath(path: string, workspace: string): string {
  if (invalidFolder(path)) {
    return ''
  }
  if (path.startsWith('/') || path === '~' || path.startsWith('~/')) {
    return path
  }
  if (!workspace.startsWith('/')) {
    return ''
  }
  const parts: string[] = []
  for (const part of joinDirectory(workspace, path).split('/')) {
    if (part === '..') {
      parts.pop()
    } else if (part && part !== '.') {
      parts.push(part)
    }
  }
  return `/${parts.join('/')}`
}

function folderCompletion(input: string, workspace: string): string {
  const text = input.trimStart()
  const path = folderPath(text, workspace)
  if (!path) {
    return text
  }
  return text.endsWith('/') || /^(?:.*\/)?\.{1,2}$/.test(text)
    ? listedText(path)
    : path
}

/** The directory that holds `path`; null at the root. */
export function parentDirectory(path: string): string | null {
  const trimmed = withoutTrailingSlashes(path)
  if (trimmed === '/') {
    return null
  }
  return trimmed.slice(0, trimmed.lastIndexOf('/')) || '/'
}

/** A path as the field holds it while its folders are listed: it ends at a separator. */
export const listedText = (path: string): string =>
  path.endsWith('/') ? path : `${path}/`

/** One row a path field offers under what is typed. */
export type PathCompletion =
  /** The directory the text names itself. Unlisted, nothing has confirmed it exists. */
  | { kind: 'use'; path: string; listed: boolean }
  /** A directory one of the machine's sessions worked in. */
  | { kind: 'recent'; path: string; name: string }
  /** The directory that holds the one listed. */
  | { kind: 'up'; path: string }
  | { kind: 'folder'; path: string; name: string; repository: boolean }

/** How many recent directories lead the rows before anything is typed. */
export const RECENT_LIMIT = 5
/** How many folders the rows list at once; typing narrows to the rest. */
export const FOLDER_LIMIT = 100

const rank = (name: string, partial: string): number => {
  if (name === partial) {
    return 0
  }
  const lower = name.toLowerCase()
  const wanted = partial.toLowerCase()
  if (lower === wanted) {
    return 1
  }
  return lower.startsWith(wanted) ? 2 : 3
}

/** The folders of `listing` to show: a hidden one, named from a dot, only once hidden folders are asked for. */
export function visibleFolders(
  listing: PwCodeDirectories,
  showHidden: boolean
): Schemas['AgentDirectory'][] {
  return (listing.entries ?? []).filter(
    entry => showHidden || !entry.name.startsWith('.')
  )
}

/** The folders of `listing` whose names hold `partial`, the closest first. A hidden folder shows once the name typed starts with a dot. */
export function matchingFolders(
  listing: PwCodeDirectories,
  partial: string
): Schemas['AgentDirectory'][] {
  const wanted = partial.toLowerCase()
  const matches = visibleFolders(listing, partial.startsWith('.')).filter(
    entry => entry.name.toLowerCase().includes(wanted)
  )
  if (!partial) {
    return matches
  }
  return matches
    .map((entry, index) => ({ entry, index, rank: rank(entry.name, partial) }))
    .sort((a, b) => a.rank - b.rank || a.index - b.index)
    .map(({ entry }) => entry)
}

/** The text starts at the root or at ~, rather than being a name to look for. */
export const isPathText = (typed: string): boolean => /^\s*[/~]/.test(typed)

/** The rows under a path field, and whether they leave folders out, which
 *  typing a name reaches. `listing` is the listing of the directory `typed`
 *  points at, once loaded. `recentQuery` is the text before resolving a
 *  relative path against the workspace. */
export function pathCompletions({
  typed,
  recentQuery = typed,
  untouched,
  listing,
  recents,
}: {
  typed: string
  recentQuery?: string
  untouched: boolean
  listing: PwCodeDirectories | undefined
  recents: readonly RecentDirectory[]
}): { rows: PathCompletion[]; cut: boolean } {
  const { partial } = splitTypedPath(typed)
  const rows: PathCompletion[] = []
  const unlisted = listing ? null : typedDirectory(typed, undefined)
  if (listing && !partial) {
    rows.push({ kind: 'use', path: listing.path, listed: true })
  } else if (unlisted) {
    rows.push({ kind: 'use', path: unlisted, listed: false })
  }
  const offered = rows[0]?.path
  const wanted = recentQuery.trim().toLowerCase()
  if (untouched || !wanted) {
    rows.push(
      ...recents
        .filter(recent => recent.path !== offered)
        .slice(0, RECENT_LIMIT)
        .map(recent => ({ kind: 'recent' as const, ...named(recent) }))
    )
  } else if (!isPathText(recentQuery)) {
    const found = recents.filter(
      recent =>
        recent.path !== offered && recent.path.toLowerCase().includes(wanted)
    )
    const byName = (recent: RecentDirectory) =>
      recent.name.toLowerCase().includes(wanted)
    rows.push(
      ...[...found.filter(byName), ...found.filter(r => !byName(r))].map(
        recent => ({ kind: 'recent' as const, ...named(recent) })
      )
    )
  }
  if (!listing) {
    return { rows, cut: false }
  }
  const up = partial ? null : parentDirectory(listing.path)
  if (up) {
    rows.push({ kind: 'up', path: up })
  }
  const folders = matchingFolders(listing, partial)
  rows.push(
    ...folders.slice(0, FOLDER_LIMIT).map(entry => ({
      kind: 'folder' as const,
      path: joinDirectory(listing.path, entry.name),
      name: entry.name,
      repository: entry.repository === true,
    }))
  )
  return {
    rows,
    cut: folders.length > FOLDER_LIMIT || listing.truncated === true,
  }
}

const named = ({ path, name }: RecentDirectory) => ({ path, name })

/** The listing was refused because the path is no directory the machine's account can read. */
export function isUnlistedDirectory(error: unknown): boolean {
  return (
    (error as { code?: unknown } | null)?.code === 'agents_workspace_invalid'
  )
}

/** A directory chosen for a new session that its machine cannot start in or add. */
export interface PwCodeDirectoryProblem {
  path: string
  /** What is wrong with it, naming it. */
  text: string
}

/** A row under a path field as it is shown. */
export type PwCodePathRow = PathCompletion & {
  /** Choosing the row lists its folders in the field rather than picking it. */
  opens: boolean
  /** The line beside its name: what choosing it does, or where it is. */
  detail: string | undefined
}

/** A run of a path field's rows, under its heading where it has one. */
export interface PwCodePathSection {
  key: 'named' | 'recent' | 'folders'
  label: string | undefined
  rows: PwCodePathRow[]
}

function pathRow(row: PathCompletion, t: Translate): PwCodePathRow {
  switch (row.kind) {
    case 'use':
      return {
        ...row,
        opens: false,
        detail: row.listed ? t('start.useDirectory') : t('start.useTypedPath'),
      }
    case 'recent':
      return {
        ...row,
        opens: false,
        detail: parentDirectory(row.path) ?? row.path,
      }
    case 'up':
      return { ...row, opens: true, detail: row.path }
    case 'folder':
      return { ...row, opens: false, detail: undefined }
  }
}

/** `rows`, in the order `pathCompletions` gives them, as the sections a path
 *  field shows: the directory the text names, the recent ones, then the
 *  folders listed, which are headed only below recent ones. Empty sections
 *  are left out. */
export function pathSections(
  rows: readonly PathCompletion[],
  { typed, untouched }: { typed: string; untouched: boolean },
  t: Translate
): PwCodePathSection[] {
  const shown = rows.map(row => pathRow(row, t))
  const recent = shown.filter(row => row.kind === 'recent')
  const sections: PwCodePathSection[] = [
    {
      key: 'named',
      label: undefined,
      rows: shown.filter(row => row.kind === 'use'),
    },
    { key: 'recent', label: t('start.recentDirectories'), rows: recent },
    {
      key: 'folders',
      label:
        recent.length > 0
          ? untouched || !typed.trim() || isPathText(typed)
            ? t('start.inThisDirectory')
            : t('start.inHomeDirectory')
          : undefined,
      rows: shown.filter(row => row.kind === 'up' || row.kind === 'folder'),
    },
  ]
  return sections.filter(section => section.rows.length > 0)
}

/** The one line under a path field's rows: why there are none, or what they
 *  leave out; null for none. */
export function pathNote(
  {
    typed,
    listable,
    loading,
    error,
    listing,
    rows,
    cut,
  }: {
    typed: string
    listable: boolean
    loading: boolean
    error: unknown
    listing: PwCodeDirectories | undefined
    rows: readonly PathCompletion[]
    cut: boolean
  },
  t: Translate,
  describeError: (error: unknown) => string
): string | null {
  if (!listable) {
    return t('start.directoriesUnsupported')
  }
  if (loading) {
    return null
  }
  const { parent, partial } = splitTypedPath(typed)
  if (error) {
    return isUnlistedDirectory(error)
      ? t('start.directoryUnlisted', { path: parent })
      : describeError(error)
  }
  if (!listing) {
    return null
  }
  if (cut) {
    return t('start.directoriesCut')
  }
  if (rows.some(row => row.kind === 'folder')) {
    return null
  }
  return partial
    ? t('start.noDirectoryMatches', { name: partial })
    : t('start.noDirectories')
}

/** Where browsing from a path field opens: the directory listed, else the one
 *  the text names; empty for the home directory. */
export function browseStart(
  typed: string,
  listing: PwCodeDirectories | undefined
): string {
  return listing?.path ?? typedDirectory(typed, undefined) ?? ''
}

/** The directory a path field picks as it closes, from what it was left
 *  holding: the one an edited text names, unless that is `chosen` already;
 *  null for none. A field closed to cancel picks nothing; the host does not
 *  ask this of it. */
export function pickedOnClose(
  left: { typed: string; home: string | undefined; edited: boolean },
  chosen: string
): string | null {
  if (!left.edited) {
    return null
  }
  const path = typedDirectory(left.typed, left.home)
  return path && path !== chosen ? path : null
}

/** The chip naming the directory a session starts in: its last segment, with
 *  the whole path as its label; both ask for one while `directory` is empty. */
export function directoryChip(
  directory: string,
  t: Translate
): { text: string; label: string } {
  if (!directory) {
    const choose = t('start.chooseDirectory')
    return { text: choose, label: choose }
  }
  return {
    text: pathBasename(directory),
    label: t('detail.workingDirectory', { path: directory }),
  }
}

export function directoriesApi(client: PwCodeClient) {
  const useQuery = createQuery(client)

  const query = (path: string, filter: string) => ({
    ...(path ? { path } : {}),
    ...(filter ? { filter } : {}),
  })

  /** Lists the folders in `path` on the machine: absolute, or from ~, which an empty path lists. */
  function listDirectories(
    machine: string,
    path: string,
    filter = ''
  ): Promise<PwCodeResult<PwCodeDirectories>> {
    return client.GET('/api/code/machines/{machine}/directories', {
      params: { path: { machine }, query: query(path, filter) },
    })
  }

  /** The folders in `path` on the machine, kept while the visit lasts; a null path asks nothing. */
  function useDirectories(
    machine: string | undefined,
    path: string | null,
    filter = ''
  ): PwCodeQuery<PwCodeDirectories> {
    return useQuery(
      '/api/code/machines/{machine}/directories',
      machine && path !== null
        ? { params: { path: { machine }, query: query(path, filter) } }
        : null,
      { shouldRetryOnError: false }
    )
  }

  /** What a path field offers under `typed`: the machine's folders there, and
   *  the directories its sessions worked in. A machine that cannot list its
   *  folders, an older one, still offers those, and the path as typed. */
  function usePathCompletion({
    machine,
    typed: input,
    untouched,
    recents,
    describeError,
    addingTo,
  }: {
    machine:
      | Pick<Schemas['AgentMachine'], 'id' | 'directories' | 'remoteStart'>
      | undefined
    addingTo?: string | undefined
    typed: string
    untouched: boolean
    recents: readonly RecentDirectory[]
    /** Words a failed listing for the reader. */
    describeError: (error: unknown) => string
  }): {
    /** The sections' rows, in order. */
    rows: PwCodePathRow[]
    sections: PwCodePathSection[]
    /** The line under the rows (`pathNote`). */
    note: string | null
    /** The machine lists its folders, so the field offers to browse them. */
    canBrowse: boolean
    /** Where browsing opens (`browseStart`). */
    browseFrom: string
    /** The rows leave folders out; typing a name reaches them. */
    cut: boolean
    /** The directory whose folders the rows list, once it answered. */
    listing: PwCodeDirectories | undefined
    loading: boolean
    /** Why the directory could not be listed. */
    error: unknown
  } {
    const t = usePwCodeTranslations('agents')
    const typed =
      addingTo === undefined ? input : folderCompletion(input, addingTo)
    const { parent, partial } = splitTypedPath(typed)
    const startOff = addingTo !== undefined && !machine?.remoteStart
    const listable = machine?.directories === true && !startOff
    const whole = useDirectories(machine?.id, listable ? parent : null)
    // Past what one answer lists, only the machine can find a name.
    const narrowed = useDirectories(
      machine?.id,
      whole.data?.truncated && partial ? parent : null,
      partial
    )
    const listing = narrowed.data ?? whole.data
    const loading = listable && whole.isLoading
    const error = whole.error
    const { rows, cut } = pathCompletions({
      typed,
      recentQuery: input,
      untouched,
      listing,
      recents,
    })
    const sections = pathSections(rows, { typed, untouched }, t)
    return {
      rows: sections.flatMap(section => section.rows),
      sections,
      note: startOff
        ? t('start.browseUnavailable')
        : pathNote(
            { typed, listable, loading, error, listing, rows, cut },
            t,
            describeError
          ),
      canBrowse: listable,
      browseFrom: browseStart(typed, listing),
      cut,
      listing,
      loading,
      error,
    }
  }

  /** A folder tree of the machine: where it opens, at `from` or else the home
   *  directory, and its moves up from there. */
  function useDirectoryTree(
    machine: Pick<Schemas['AgentMachine'], 'id' | 'name'>,
    from: string
  ): {
    /** The directory the tree lists; undefined until the home directory is found. */
    root: string | undefined
    /** The tree's name: its directory's, or the machine's until that is known. */
    title: string
    /** The directory above `root`; null at the root. */
    above: string | null
    /** Moves the tree to `above`. */
    goUp: () => void
    /** Why the home directory could not be found. */
    error: unknown
  } {
    const home = useDirectories(machine.id, from ? null : '~')
    const [moved, setMoved] = useState<string | null>(null)
    // At the directory itself rather than the root above it, whose folders can run to thousands and may not be listable at all.
    const root = moved ?? (from || home.data?.path)
    const above = root ? parentDirectory(root) : null
    return {
      root,
      title: root ? pathBasename(root) || root : machine.name,
      above,
      goUp: () => {
        if (above) {
          setMoved(above)
        }
      },
      error: root ? undefined : home.error,
    }
  }

  async function refusesDirectory(
    machine: string,
    path: string
  ): Promise<boolean> {
    const { error } = await listDirectories(machine, path)
    if (error && !isUnlistedDirectory(error)) {
      throw error
    }
    return !!error
  }

  type StartCheckKey = [name: string, machine: string, ...paths: string[]]

  type StartCheck = { machine: string; refused: string[] }

  async function checkStart(
    [, machine, ...paths]: StartCheckKey,
    previous: StartCheck | undefined
  ): Promise<StartCheck> {
    const answers = await Promise.allSettled(
      paths.map(path => refusesDirectory(machine, path))
    )
    const [first] = answers
    if (
      first?.status === 'rejected' &&
      answers.every(answer => answer.status === 'rejected')
    ) {
      throw first.reason
    }
    const known = previous?.machine === machine ? previous.refused : []
    // One that did not answer, such as a hung mount, hides nothing about the rest, and stays as it was last known.
    return {
      machine,
      refused: paths.filter((path, i) => {
        const answer = answers[i]
        return answer?.status === 'fulfilled'
          ? answer.value
          : known.includes(path)
      }),
    }
  }

  /** Checks the directories chosen for a new session before it starts, and
   *  again once its start is refused over one, so each that is wrong is named.
   *  A machine that cannot list its folders, an older one, is asked nothing. */
  function useStartDirectories({
    machine,
    directory,
    addDirs = [],
    start,
  }: {
    machine: Pick<Schemas['AgentMachine'], 'id' | 'directories'> | undefined
    directory: string
    addDirs?: readonly string[] | undefined
    /** The last start, as `useStartSession` gives it. */
    start: { error: unknown; startedIn: readonly string[] }
  }): {
    problems: PwCodeDirectoryProblem[]
    /** The start's error, unless `problems` said it. */
    error: unknown
  } {
    const t = usePwCodeTranslations('agents')
    const { error, startedIn } = start
    const startRefused = isUnlistedDirectory(error)
    const paths = [
      ...new Set([directory, ...addDirs, ...(startRefused ? startedIn : [])]),
    ].filter(path => path !== '')
    const lists = machine?.directories === true
    const key: StartCheckKey | null =
      lists && paths.length > 0
        ? ['pw-code-start-directories', machine.id, ...paths]
        : null
    const latest = useRef<StartCheck | undefined>(undefined)
    const { data, mutate } = useSWR(
      key,
      (asked: StartCheckKey) => checkStart(asked, latest.current),
      // Adding a folder keeps what is known of the others while it is checked.
      { keepPreviousData: true, shouldRetryOnError: false }
    )
    latest.current = data
    // biome-ignore lint/correctness/useExhaustiveDependencies: each refused start is an error of its own, and calls for a check of its own
    useEffect(() => {
      if (startRefused) {
        void mutate()
      }
    }, [error, startRefused, mutate])
    const refused = data && data.machine === machine?.id ? data.refused : []
    // With nothing to ask, a start in one directory can only be refused over that one.
    const wrong =
      !lists && startRefused && startedIn.length === 1
        ? startedIn
        : paths.filter(path => refused.includes(path))
    const said = startRefused && wrong.length > 0
    // Once named, a refusal stays said: a later check can find the directory made since.
    const [explained, setExplained] = useState<unknown>(null)
    if (said && explained !== error) {
      setExplained(error)
    }
    return {
      problems: wrong.map(path => ({
        path,
        text: t('start.directoryUnlisted', { path }),
      })),
      error: said || (startRefused && explained === error) ? null : error,
    }
  }

  return {
    listDirectories,
    useDirectories,
    usePathCompletion,
    useDirectoryTree,
    useStartDirectories,
  }
}
