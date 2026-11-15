import { createTranslator } from 'use-intl'
import agents from '../locales/en/agents.json'
import type { PwCodeTranslator } from './messages'
import {
  donePullRequestsToFold,
  foldPullRequests,
  isPullRequestState,
  type LabeledPullRequest,
  labeledPullRequests,
  orderPullRequests,
  pullRequestFoldGroups,
  pullRequestGroupState,
  pullRequestStateBreaks,
  pullRequestStateOf,
  pullRequestTone,
  pullRequestWords,
} from './pullRequestList'

const pr = (n: number) => `https://github.com/parallelworks/core/pull/${n}`

const labeled = (...ns: number[]): LabeledPullRequest[] =>
  ns.map(n => ({ url: pr(n), pr: `parallelworks/core#${n}` }))

const statesOf =
  (states: Record<number, string | undefined>) => (url: string) =>
    states[Number(url.split('/').pop())]

const numbers = (prs: LabeledPullRequest[]) =>
  prs.map(({ url }) => Number(url.split('/').pop()))

describe('isPullRequestState', () => {
  it.each(['open', 'draft', 'merged', 'closed'])('knows %s', state => {
    expect(isPullRequestState(state)).toBe(true)
  })

  it.each([undefined, '', 'unknown', 'toString', 'constructor'])(
    'refuses %s',
    state => {
      expect(isPullRequestState(state)).toBe(false)
    }
  )
})

describe('labeledPullRequests', () => {
  it('keeps the pull and merge requests, each with its label', () => {
    expect(
      labeledPullRequests([
        pr(1),
        'https://github.com/parallelworks/core/issues/2',
        'https://gitlab.com/hpc/mesh/-/merge_requests/7',
      ])
    ).toEqual([
      { url: pr(1), pr: 'parallelworks/core#1' },
      {
        url: 'https://gitlab.com/hpc/mesh/-/merge_requests/7',
        pr: 'hpc/mesh!7',
      },
    ])
  })

  it.each([null, undefined])('is empty for %s', urls => {
    expect(labeledPullRequests(urls)).toEqual([])
  })
})

describe('pullRequestStateOf', () => {
  it('reads a session’s own reads', () => {
    const stateOf = pullRequestStateOf([
      { url: pr(1), state: 'merged' },
      { url: pr(2), state: undefined },
    ])
    expect([stateOf(pr(1)), stateOf(pr(2)), stateOf(pr(3))]).toEqual([
      'merged',
      undefined,
      undefined,
    ])
  })

  it('reads the states a listed session carries', () => {
    const stateOf = pullRequestStateOf({ [pr(1)]: 'draft' })
    expect([stateOf(pr(1)), stateOf(pr(2))]).toEqual(['draft', undefined])
  })

  it.each([null, undefined])('knows no state from %s', states => {
    expect(pullRequestStateOf(states)(pr(1))).toBeUndefined()
  })
})

describe('orderPullRequests', () => {
  it('puts drafts first, then open, merged and closed, the newest first within each', () => {
    const stateOf = statesOf({
      1: 'closed',
      2: 'merged',
      3: 'open',
      4: 'draft',
      5: 'open',
      6: 'merged',
    })
    expect(
      numbers(orderPullRequests(labeled(1, 2, 3, 4, 5, 6), stateOf))
    ).toEqual([4, 5, 3, 6, 2, 1])
  })

  it('counts a pull request whose state is unknown as open', () => {
    const stateOf = statesOf({
      1: 'open',
      2: undefined,
      3: 'draft',
      4: 'merged',
    })
    expect(numbers(orderPullRequests(labeled(1, 2, 3, 4), stateOf))).toEqual([
      3, 2, 1, 4,
    ])
  })
})

describe('donePullRequestsToFold', () => {
  const stateOf =
    (...states: (string | undefined)[]) =>
    (url: string) =>
      states[Number(url.split('/').pop()) - 1]
  const ordered = (n: number) =>
    labeled(...Array.from({ length: n }, (_, i) => i + 1))

  it.each([
    { states: ['open', 'merged', 'closed'], fold: 2 },
    { states: ['draft', 'open', 'merged'], fold: 0 },
    { states: ['open', 'merged', 'merged', 'closed'], fold: 3 },
    { states: ['merged', 'merged', 'closed'], fold: 2 },
    { states: ['merged', 'closed'], fold: 0 },
    { states: [undefined, 'merged', 'closed'], fold: 2 },
    { states: ['open', 'draft'], fold: 0 },
  ])('folds $fold of $states, from two', ({ states, fold }) => {
    expect(
      donePullRequestsToFold(ordered(states.length), stateOf(...states))
    ).toBe(fold)
  })

  it('folds from as many as it is given', () => {
    const states = stateOf('open', 'merged', 'closed')
    expect(donePullRequestsToFold(ordered(3), states, 3)).toBe(0)
    expect(donePullRequestsToFold(ordered(3), states, 1)).toBe(2)
  })
})

describe('pullRequestFoldGroups', () => {
  it('marks the merged and closed ones', () => {
    const stateOf = statesOf({
      1: 'draft',
      2: 'open',
      3: 'merged',
      4: 'closed',
    })
    expect(pullRequestFoldGroups(labeled(1, 2, 5, 3, 4), stateOf)).toEqual([
      false,
      false,
      false,
      true,
      true,
    ])
  })
})

describe('foldPullRequests', () => {
  const stateOf = statesOf({ 1: 'draft', 2: 'open', 3: 'merged', 4: 'closed' })

  it('folds the last ones into an open count and a merged-or-closed one', () => {
    const { shown, groups } = foldPullRequests(labeled(1, 2, 3, 4), 3, stateOf)
    expect(numbers(shown)).toEqual([1])
    expect(
      groups.map(({ group, pullRequests }) => [group, numbers(pullRequests)])
    ).toEqual([
      ['open', [2]],
      ['done', [3, 4]],
    ])
  })

  it('leaves out a group with nothing folded into it', () => {
    const { shown, groups } = foldPullRequests(labeled(1, 2, 3, 4), 2, stateOf)
    expect(numbers(shown)).toEqual([1, 2])
    expect(groups.map(({ group }) => group)).toEqual(['done'])
  })

  it('shows every one with nothing folded', () => {
    expect(foldPullRequests(labeled(1, 2), 0, stateOf)).toEqual({
      shown: labeled(1, 2),
      groups: [],
    })
  })
})

describe('pullRequestGroupState', () => {
  const stateOf = statesOf({ 1: 'draft', 2: 'open', 3: 'merged', 4: 'closed' })

  it.each([
    { group: [1, 2], state: 'open' },
    { group: [1], state: 'draft' },
    { group: [4, 3], state: 'merged' },
    { group: [4], state: 'closed' },
    { group: [5], state: undefined },
  ])('shows $state for $group', ({ group, state }) => {
    expect(pullRequestGroupState(labeled(...group), stateOf)).toBe(state)
  })
})

describe('pullRequestStateBreaks', () => {
  it('marks each change of state, counting an unknown one as open', () => {
    const stateOf = statesOf({
      1: 'draft',
      2: 'open',
      4: 'merged',
      5: 'merged',
    })
    expect(pullRequestStateBreaks(labeled(1, 2, 3, 4, 5), stateOf)).toEqual([
      false,
      true,
      false,
      true,
      false,
    ])
  })
})

describe('pullRequestTone', () => {
  it('colors each state as the forges do', () => {
    expect(
      (['open', 'draft', 'merged', 'closed'] as const).map(pullRequestTone)
    ).toEqual(['success', 'muted', 'done', 'error'])
  })
})

describe('pullRequestWords', () => {
  const words = pullRequestWords(
    createTranslator({
      locale: 'en',
      messages: { agents },
      namespace: 'agents',
    }) as unknown as PwCodeTranslator<'agents'>
  )

  it('names a pull request’s state once it is known', () => {
    expect(words.title('parallelworks/core#1', 'merged')).toBe(
      'Pull request parallelworks/core#1 from this session is merged'
    )
    expect(words.title('hpc/mesh!7', 'draft')).toBe(
      'Merge request hpc/mesh!7 from this session is a draft'
    )
    expect(words.title('parallelworks/core#2', 'open')).toBe(
      'Pull request parallelworks/core#2 from this session is open'
    )
    expect(words.title('parallelworks/core#3', 'closed')).toBe(
      'Pull request parallelworks/core#3 from this session is closed'
    )
    expect(words.title('parallelworks/core#1', undefined)).toBe(
      'Pull request parallelworks/core#1, opened by this session'
    )
    expect(words.title('parallelworks/core#1', 'unknown')).toBe(
      'Pull request parallelworks/core#1, opened by this session'
    )
  })

  it('words the states and the folded counts', () => {
    expect(words.state('closed')).toBe('Closed')
    expect(words.more(3)).toBe('+3')
    expect(words.groupTitle('done', 2)).toBe(
      '2 more merged or closed pull requests'
    )
    expect(words.groupTitle('open', 3)).toBe('3 more open pull requests')
    expect(words.groupTitle('all', 1)).toBe('1 more pull request')
    expect(words.showGroup('open', 1)).toBe('Show 1 more open pull request')
    expect(words.showGroup('done', 2)).toBe(
      'Show 2 more merged or closed pull requests'
    )
  })
})
