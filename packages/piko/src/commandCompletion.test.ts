import { describe, expect, it } from 'vitest'
import { completeCommand } from './commandCompletion'

const commands = ['effort', 'allocation', 'skills', 'status'].map(name => ({
  name,
}))
const settings = {
  effort: { value: 'xhigh' },
  model: { value: 'org:lab/llama' },
  allocation: { value: 'lab' },
}
const allocation = (value: string) => ({
  value,
  label: value,
  description: '5 / 10 USD',
  disabled: false,
})
const sources: Parameters<typeof completeCommand>[1] = {
  commands,
  settings,
  allocations: [
    allocation('lab extra'),
    allocation('lab'),
    { ...allocation('blocked'), disabled: true },
  ],
  skills: {
    allowTrust: true,
    data: {
      skills: [
        { name: 'publish', disabled: true, trust: 'required' },
        { name: 'lint', trust: 'implicit', description: 'check' },
        { name: 'build', trust: 'saved' },
        { name: 'rebuild', command: true, trust: 'saved' },
        { name: 'deploy', command: true, trust: 'required' },
      ],
    },
  },
}
const complete = (input: string) => completeCommand(input, sources)
const names = (input: string) => complete(input)?.matches.map(m => m.name)

describe('completeCommand', () => {
  it('only completes single-line arguments of known and enabled commands', () => {
    for (const input of [
      '/effort',
      'try /effort ',
      '/effort h\n',
      '/skills d\ri',
      '/status ',
      '/unknown ',
    ]) {
      expect(complete(input)).toBeUndefined()
    }
    const disabled = { disabled: true, value: '' }
    for (const input of ['/effort ', '/allocation ', '/skills ']) {
      expect(
        completeCommand(input, { ...sources, commands: [] })
      ).toBeUndefined()
      expect(
        completeCommand(input, {
          ...sources,
          settings: { ...settings, effort: disabled, allocation: disabled },
          skills: { disabled: true },
        })
      ).toBeUndefined()
    }
  })

  it('leaves empty and unmatched queries to Enter and ignores Tab without a match', () => {
    for (const input of [
      '/effort\t ',
      '/effort unknown',
      '/skills ',
      '/skills enable ',
      '/allocation ',
    ]) {
      expect(complete(input)?.accept('Enter')).toEqual({
        kind: 'submit',
        text: input,
      })
    }
    expect(complete('/effort unknown')?.accept('Tab')).toBeUndefined()
  })

  it('marks the current effort, fills on Tab, and accepts a partial on Enter', () => {
    expect(names('/effort ')).toEqual([
      'effort low',
      'effort medium',
      'effort high',
      'effort xhigh',
      'effort max',
    ])
    const effort = complete('/effort\t iGh')
    expect(effort?.matches).toEqual([
      { name: 'effort high', current: false },
      { name: 'effort xhigh', current: true },
    ])
    expect(effort?.accept('Enter')).toEqual({
      kind: 'submit',
      text: '/effort high',
    })
    expect(effort?.accept('Tab', 'effort xhigh')).toEqual({
      kind: 'fill',
      text: '/effort xhigh ',
    })
    expect(complete('/effort xhigh ')).toBeUndefined()
    expect(complete('/effort h ')).toBeDefined()
  })

  it('only offers billable choices on an organization model, preserving typed allocations', () => {
    expect(
      completeCommand('/allocation ', {
        ...sources,
        settings: { ...settings, model: { value: 'claude-code/opus' } },
      })
    ).toBeUndefined()
    expect(
      completeCommand('/allocation ', { commands, settings })
    ).toMatchObject({ loading: true, matches: [], submitTyped: true })
    expect(names('/allocation ')).toEqual([
      'allocation lab extra',
      'allocation lab',
    ])
    expect(names('/allocation USD')).toEqual([])
    expect(complete('/allocation lab')?.matches[0]).toEqual({
      name: 'allocation lab',
      description: '5 / 10 USD',
      current: true,
    })
    const partial = complete('/allocation AB')
    expect(partial?.accept('Enter')).toEqual({
      kind: 'submit',
      text: '/allocation AB',
    })
    expect(partial?.accept('Enter', 'allocation lab')).toEqual({
      kind: 'submit',
      text: '/allocation lab',
    })
    expect(partial?.accept('Tab')).toEqual({
      kind: 'fill',
      text: '/allocation lab extra ',
    })
    expect(complete('/allocation lab extra ')).toBeUndefined()
  })

  it('never offers an empty, padded, hidden or multiline value for insertion', () => {
    const unsafe = [
      '',
      ' space',
      'space ',
      'a\tb',
      'a\n/skills reload',
      'a\rb',
      'a\u2028b',
      'a\u202eb',
    ]
    expect(
      completeCommand('/allocation ', {
        commands,
        settings,
        allocations: unsafe.map(allocation),
      })?.matches
    ).toEqual([])
  })

  it('matches verbs by prefix and advances to a name without submitting', () => {
    expect(names('/skills ')).toEqual([
      'skills reload',
      'skills enable',
      'skills disable',
      'skills trust',
      'skills untrust',
    ])
    expect(complete('/skills r')?.accept('Enter')).toEqual({
      kind: 'submit',
      text: '/skills reload',
    })
    expect(complete('/skills e')?.accept('Enter')).toEqual({
      kind: 'fill',
      text: '/skills enable ',
    })
    expect(complete('/skills D')?.accept('Tab')).toEqual({
      kind: 'fill',
      text: '/skills disable ',
    })
    expect(complete('/skills ')?.accept('Enter', 'skills trust')).toEqual({
      kind: 'fill',
      text: '/skills trust ',
    })
    for (const input of [
      '/skills reload ',
      '/skills d ',
      '/skills unknown lint',
    ]) {
      expect(complete(input)).toBeUndefined()
    }
  })

  it('offers only applicable skills and custom commands, including disabled skills', () => {
    expect(names('/skills enable ')).toEqual(['skills enable publish'])
    expect(names('/skills disable ')).toEqual([
      'skills disable lint',
      'skills disable build',
    ])
    expect(names('/skills disable check')).toEqual([])
    expect(names('/skills trust ')).toEqual([
      'skills trust publish',
      'skills trust deploy',
    ])
    expect(names('/skills untrust\t')).toEqual([
      'skills untrust build',
      'skills untrust rebuild',
    ])
    expect(
      completeCommand('/skills enable ', {
        commands,
        skills: { isLoading: true },
      })
    ).toMatchObject({ loading: true, matches: [] })
  })

  it('keeps trust verbs and names out of remote completions by default', () => {
    const remote = { commands, skills: { data: sources.skills?.data } }
    expect(
      completeCommand('/skills ', remote)?.matches.map(m => m.name)
    ).toEqual(['skills reload', 'skills enable', 'skills disable'])
    expect(completeCommand('/skills trust ', remote)).toBeUndefined()
    expect(completeCommand('/skills untrust ', remote)).toBeUndefined()
  })

  it('never expands a partial skill name on Enter without an explicit selection', () => {
    const match = complete('/skills trust PLO')
    expect(match?.accept('Enter')).toEqual({
      kind: 'submit',
      text: '/skills trust PLO',
    })
    expect(match?.accept('Enter', 'skills trust publish')?.text).toBe(
      '/skills trust PLO'
    )
    expect(match?.accept('Enter', 'skills trust deploy')).toEqual({
      kind: 'submit',
      text: '/skills trust deploy',
    })
    expect(match?.accept('Tab')).toEqual({
      kind: 'fill',
      text: '/skills trust deploy ',
    })
    expect(complete('/skills trust deploy ')).toBeUndefined()
    expect(complete('/skills trust deploy')?.accept('Enter')?.text).toBe(
      '/skills trust deploy'
    )
    expect(complete('/skills disable li')?.accept('Enter')?.text).toBe(
      '/skills disable li'
    )
  })
})
