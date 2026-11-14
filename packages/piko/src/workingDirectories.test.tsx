// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { createTranslator } from 'use-intl'
import agents from '../locales/en/agents.json'
import { fakeApi, heldAnswers } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'
import type { PwCodeTranslator } from './messages'
import {
  allowedAccess,
  cutSpacing,
  cutToFit,
  directoryScopes,
  isSavedDirectory,
  pathSegments,
  sessionDirectories,
  shortestPath,
  useRemoveSessionDirectory,
  workingDirectoryText,
} from './workingDirectories'

const t = createTranslator({
  locale: 'en',
  messages: { agents },
  namespace: 'agents',
}) as unknown as PwCodeTranslator<'agents'>

describe('pathSegments', () => {
  it('ends each segment with its separator', () => {
    expect(pathSegments('/private/pw-add-dir/run-07')).toEqual([
      '/',
      'private/',
      'pw-add-dir/',
      'run-07',
    ])
    expect(pathSegments('C:\\data\\era5-x\\')).toEqual([
      'C:\\',
      'data\\',
      'era5-x\\',
    ])
    expect(pathSegments('/')).toEqual(['/'])
  })
})

describe('shortestPath', () => {
  it('keeps the prefix and the last segment, and an ellipsis for what leads to it', () => {
    expect(shortestPath('/home/me/climate-model', 'lab:')).toBe(
      'lab:…/climate-model'
    )
    expect(shortestPath('C:\\data\\era5', '')).toBe('…\\era5')
  })

  it('has no ellipsis for a path with nothing before its last segment', () => {
    expect(shortestPath('/data', 'lab:')).toBe('lab:/data')
    expect(shortestPath('data')).toBe('data')
  })
})

describe('cutToFit', () => {
  const head = '/private/tmp'

  it('leaves a head that fits whole', () => {
    expect(cutToFit(head, 72, 72)).toBeNull()
  })

  it('cuts to the whole characters that fit with an ellipsis, so nothing is left blank before the last segment', () => {
    expect(cutToFit(head, 72, 71)).toBe('/private/t…')
    expect(cutToFit(head, 72, 30.5)).toBe('/pri…')
    expect(cutToFit(head, 72, 6)).toBe('…')
  })

  it('shows nothing where not even the ellipsis fits', () => {
    expect(cutToFit(head, 72, 5)).toBe('')
  })
})

describe('cutSpacing', () => {
  const head = '/private/tmp'

  it('spreads the sliver a whole-character cut leaves between the characters shown', () => {
    // Six pixels a character: five shown fill 30 of 30.5, so 0.5 spreads over 4 gaps.
    expect(cutSpacing(head, 72, 30.5, '/pri…')).toBe(0.125)
    expect(cutSpacing(head, 72, 71, '/private/t…')).toBe(0.5)
  })

  it('adds none where the cut fills its room exactly, or shows one character', () => {
    expect(cutSpacing(head, 72, 30, '/pri…')).toBe(0)
    expect(cutSpacing(head, 72, 11, '…')).toBe(0)
    expect(cutSpacing(head, 72, 5, '')).toBe(0)
  })
})

describe('the directories added to a session', () => {
  it('are saved in settings only when a settings file lists them', () => {
    expect(isSavedDirectory({ path: '/data' })).toBe(false)
    expect(isSavedDirectory({ path: '/data', scopes: [] })).toBe(false)
    expect(isSavedDirectory({ path: '/data', scopes: ['user'] })).toBe(true)
  })

  it('name only the settings this package knows', () => {
    expect(
      directoryScopes({ path: '/data', scopes: ['user', 'policy', 'local'] })
    ).toEqual(['user', 'local'])
  })
})

describe('allowedAccess', () => {
  it.each([
    [{ edit: true, subtree: true }, 'edit'],
    [{ subtree: true }, 'read'],
    [{ edit: true }, 'editFolder'],
    [{}, 'readFolder'],
  ])('%o is %s', (access, expected) => {
    expect(allowedAccess({ path: '/data', ...access })).toBe(expected)
  })
})

describe('workingDirectoryText', () => {
  it('writes the directory on its machine', () => {
    expect(workingDirectoryText('lab', '/home/me/climate-model', t)).toEqual({
      prefix: 'lab:',
      text: 'lab:/home/me/climate-model',
      label: 'Working directory: lab:/home/me/climate-model',
    })
  })
})

describe('sessionDirectories', () => {
  it('lets the session remove only what was added for it alone', () => {
    const { added, savedNote } = sessionDirectories(
      [{ path: '/scratch' }, { path: '/data', scopes: ['user', 'project'] }],
      [],
      t
    )
    expect(added).toEqual([
      {
        path: '/scratch',
        scopes: ['This session'],
        removable: true,
        removeLabel: 'Remove /scratch from this session',
      },
      {
        path: '/data',
        scopes: ['Saved in user settings', 'Saved in project settings'],
        removable: false,
        removeLabel: 'Remove /data from this session',
      },
    ])
    expect(savedNote).toBe(
      'Directories saved in settings are removed on the computer running this session, with /permissions.'
    )
  })

  it('says how saved ones are removed only while one is listed', () => {
    expect(
      sessionDirectories([{ path: '/scratch', scopes: [] }], [], t).savedNote
    ).toBeUndefined()
  })

  it('names only the settings this package knows', () => {
    const [policy] = sessionDirectories(
      [{ path: '/data', scopes: ['policy'] }],
      [],
      t
    ).added
    expect(policy).toMatchObject({ scopes: [], removable: false })
  })

  it('says what each approval allows', () => {
    expect(
      sessionDirectories(
        [],
        [
          { path: '/data', subtree: true },
          { path: '/out', edit: true },
        ],
        t
      ).allowed
    ).toEqual([
      { path: '/data', access: 'Read' },
      { path: '/out', access: 'Read and edit, this folder only' },
    ])
  })
})

describe('useRemoveSessionDirectory', () => {
  const commands = '/api/code/machines/m1/sessions/s1/commands'

  function renderRemove(answer = heldAnswers()) {
    const fake = fakeApi(answer.answer)
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(() => useRemoveSessionDirectory(api, 'm1', 's1'))
    return { ...fake, ...hook, release: answer.release }
  }

  it('closes the directory, quoting its path, once at a time', async () => {
    const { result, calls, release } = renderRemove()
    let removed: Promise<void> = Promise.resolve()
    act(() => {
      removed = result.current.remove('/x y')
    })
    expect(result.current.pending.has('/x y')).toBe(true)
    await act(() => result.current.remove('/x y'))
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls.map(c => [c.path, c.body])).toEqual([
      [commands, { name: 'permissions', args: 'remove dir "/x y"' }],
    ])
    await act(async () => {
      release({ body: { output: '' } })
      await removed
    })
    expect(result.current.error).toBeNull()
    expect(result.current.pending.has('/x y')).toBe(true)
  })

  it('says why a removal was refused, and lets it be tried again', async () => {
    const { result, calls, release } = renderRemove()
    let removed: Promise<void> = Promise.resolve()
    act(() => {
      removed = result.current.remove('/data/shared')
    })
    await waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => {
      release({
        status: 502,
        body: { error: true, code: 'agents_unreachable', message: 'down' },
      })
      await removed
    })
    expect(result.current.error).toMatchObject({ code: 'agents_unreachable' })
    expect(result.current.pending.has('/data/shared')).toBe(false)
  })
})
