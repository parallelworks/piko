import { describe, expect, it } from 'vitest'
import {
  pastedPullRequestLabel,
  pullRequestKind,
  pullRequestLabel,
  pullRequestShortLabel,
} from './pullRequest'

describe('pullRequestShortLabel', () => {
  it('drops the owner', () => {
    expect(pullRequestShortLabel('example/repo#23375')).toBe('repo#23375')
  })

  it("drops a GitLab project's groups", () => {
    expect(pullRequestShortLabel('hpc/solvers/mesh!7')).toBe('mesh!7')
  })
})

describe('pullRequestLabel', () => {
  it('shortens a GitHub pull request URL', () => {
    expect(pullRequestLabel('https://github.com/example/repo/pull/23375')).toBe(
      'example/repo#23375'
    )
  })

  it.each([
    ['https://gitlab.com/example/repo/-/merge_requests/12', 'example/repo!12'],
    [
      'https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7',
      'hpc/solvers/mesh!7',
    ],
    ['http://gitlab.internal:8929/hpc/mesh/-/merge_requests/7', 'hpc/mesh!7'],
  ])('shortens the GitLab merge request URL %s', (url, label) => {
    expect(pullRequestLabel(url)).toBe(label)
  })

  it.each([
    undefined,
    '',
    'https://github.com/example/repo',
    'javascript:alert(1)//https://github.com/o/r/pull/1',
    'https://github.com/o/r/pull/1/files',
    'https://gitlab.com/example/repo/-/merge_requests',
    'https://gitlab.com/core/-/merge_requests/1',
    'javascript:alert(1)//https://gitlab.com/o/r/-/merge_requests/1',
    'https://gitlab.com/o/r/-/merge_requests/1/diffs',
  ])('shows nothing for %s', url => {
    expect(pullRequestLabel(url)).toBeNull()
  })
})

describe('pastedPullRequestLabel', () => {
  it.each([
    [
      'https://gitlab.com/example/repo/-/merge_requests/12/diffs',
      'example/repo!12',
    ],
    [
      ' gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7#note_41 ',
      'hpc/solvers/mesh!7',
    ],
  ])('reads the GitLab merge request of %s', (text, label) => {
    expect(pastedPullRequestLabel(text)).toBe(label)
  })

  it.each([
    'https://github.com/example/repo/issues/23375',
    'https://gitlab.com/example/repo/pull/23375',
    'see https://github.com/example/repo/pull/23375',
    'https://gitlab.com/example/repo/-/issues/12',
    'see https://gitlab.com/example/repo/-/merge_requests/12',
  ])('reads %s as no pull request', text => {
    expect(pastedPullRequestLabel(text)).toBeNull()
  })
})

describe('pullRequestKind', () => {
  it('names a merge request by the ! GitLab writes it with', () => {
    expect(pullRequestKind('example/repo#23375')).toBe('pullRequest')
    expect(pullRequestKind('hpc/solvers/mesh!7')).toBe('mergeRequest')
  })
})
