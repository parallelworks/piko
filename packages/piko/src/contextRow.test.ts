import { sessionContextRow } from './contextRow'

const pr = (n: number) => `https://github.com/parallelworks/core/pull/${n}`

describe('sessionContextRow', () => {
  it('orders the session’s pull requests by the states read for them', () => {
    const row = sessionContextRow({
      added: [{ path: '/data/shared' }],
      allowed: [{ path: '/scratch', subtree: true }],
      pullRequests: [
        pr(1),
        'https://github.com/parallelworks/core/issues/9',
        pr(2),
        pr(3),
      ],
      states: [
        { url: pr(1), state: 'merged' },
        { url: pr(2), state: 'open' },
        { url: pr(3), state: 'draft' },
      ],
    })
    expect(row.added).toEqual([{ path: '/data/shared' }])
    expect(row.allowed).toEqual([{ path: '/scratch', subtree: true }])
    expect(row.pullRequests.map(({ pr }) => pr)).toEqual([
      'parallelworks/core#3',
      'parallelworks/core#2',
      'parallelworks/core#1',
    ])
    expect(row.pullRequests.map(({ url }) => row.stateOf(url))).toEqual([
      'draft',
      'open',
      'merged',
    ])
    expect(row.foldGroups).toEqual([false, false, true])
  })

  it('counts every pull request as open before any state is read', () => {
    const row = sessionContextRow({
      added: null,
      allowed: undefined,
      pullRequests: [pr(1), pr(2)],
      states: undefined,
    })
    expect(row.added).toEqual([])
    expect(row.allowed).toEqual([])
    expect(row.pullRequests.map(({ url }) => url)).toEqual([pr(2), pr(1)])
    expect(row.foldGroups).toEqual([false, false])
  })

  it('keeps the directories the session has', () => {
    const added = [{ path: '/data/shared', scopes: ['project'] }]
    expect(
      sessionContextRow({
        added,
        allowed: [],
        pullRequests: null,
        states: undefined,
      }).added
    ).toBe(added)
  })
})
