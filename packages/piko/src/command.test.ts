import { describe, expect, it } from 'vitest'
import {
  type PwCodePalette,
  paletteOptions,
  slashAction,
  steerMayHaveLanded,
} from './command'

const palette: PwCodePalette = {
  commands: [
    { name: 'status', description: 'Show session status' },
    { name: 'model', usage: '/model [model-name]' },
    { name: 'clear' },
    { name: 'review' },
  ],
  mcpPrompts: [{ name: 'mcp__github__pr', description: 'Summarize a PR' }],
  prompts: ['review'],
}

describe('slashAction', () => {
  it('runs built-ins as commands, with what follows as args', () => {
    expect(slashAction('/model gpt-5', palette)).toEqual({
      kind: 'command',
      name: 'model',
      args: 'gpt-5',
    })
    expect(slashAction('  /status  ', palette)).toEqual({
      kind: 'command',
      name: 'status',
      args: '',
    })
  })

  it('sends the five commands with routes of their own there', () => {
    expect(slashAction('/clear', palette)).toEqual({ kind: 'clear' })
    expect(slashAction('/archive', palette)).toEqual({ kind: 'archive' })
    expect(slashAction('/compact the tests', palette)).toEqual({
      kind: 'compact',
      focus: 'the tests',
    })
    expect(slashAction('/goal tests pass', palette)).toEqual({
      kind: 'goal',
      args: 'tests pass',
    })
    expect(slashAction('/plan', palette)).toEqual({ kind: 'plan', args: '' })
  })

  it('sends skills, custom commands, MCP prompts, and prose as messages', () => {
    for (const text of [
      '/review the diff',
      '/mcp__github__pr 42',
      '/etc/hosts has a bad line',
      'what does /status show?',
      '/typo',
    ]) {
      expect(slashAction(text, palette)).toEqual({ kind: 'message' })
    }
  })

  it('leaves everything to the daemon while the palette is unknown', () => {
    expect(slashAction('/status', null)).toEqual({ kind: 'message' })
  })
})

describe('steerMayHaveLanded', () => {
  it.each([
    ['ingress got no answer', { code: 'upstream_no_answer', status: 504 }],
    ['a gateway timed out', { status: 504 }],
    ['a gateway lost the server', { status: 502 }],
  ])('is true when %s', (_case, error) => {
    expect(steerMayHaveLanded(error)).toBe(true)
  })

  it.each([
    ['a gateway had no server to take it', { status: 503 }],
    [
      'ingress refused it with a bare status',
      { type: 'about:blank', status: 502 },
    ],
    [
      'ingress could not reach the machine',
      { code: 'agents_unreachable', status: 502 },
    ],
    ['the session is gone', { code: 'not_found', status: 404 }],
  ])('is false when %s, so it runs as a turn', (_case, error) => {
    expect(steerMayHaveLanded(error)).toBe(false)
  })
})

describe('paletteOptions', () => {
  it('lists a single bare branch even when the machine advertises a branch command with arguments', () => {
    const advertised = { name: 'branch', usage: '/branch <name>' }
    for (const palette of [null, { commands: [advertised] }]) {
      expect(
        paletteOptions(
          palette,
          undefined,
          undefined,
          'Continue in a new session'
        )
      ).toEqual([
        {
          name: 'branch',
          usage: '/branch',
          description: 'Continue in a new session',
        },
      ])
    }
  })

  it('offers the local Claude account command before a session has a palette', () => {
    expect(paletteOptions(null, 'Choose a Claude account')).toEqual([
      { name: 'claude-code', description: 'Choose a Claude account' },
    ])
  })

  it('hides cached Claude entries when policy disables them and avoids duplicates when enabled', () => {
    const cached = {
      ...palette,
      commands: [...(palette.commands ?? []), { name: 'claude-code' }],
    }
    expect(paletteOptions(cached).some(c => c.name === 'claude-code')).toBe(
      false
    )
    expect(
      paletteOptions(cached, 'Choose a Claude account').filter(
        c => c.name === 'claude-code'
      )
    ).toHaveLength(1)
  })

  it('offers commands then MCP prompts', () => {
    expect(paletteOptions(palette).map(o => o.name)).toEqual([
      'status',
      'model',
      'clear',
      'review',
      'mcp__github__pr',
    ])
    expect(paletteOptions(null)).toEqual([])
  })

  it('says what each command takes after its name', () => {
    const hints = paletteOptions({
      commands: [
        { name: 'goal', usage: '/goal [condition|edit|clear|pause|resume]' },
        { name: 'clear', usage: '/clear' },
        { name: 'goals', usage: '/goal [condition]' },
      ],
      mcpPrompts: [{ name: 'mcp__github__pr', usage: '/mcp__github__pr <pr>' }],
    }).map(o => [o.name, o.argumentHint])
    expect(hints).toEqual([
      ['goal', '[condition|edit|clear|pause|resume]'],
      ['clear', undefined],
      ['goals', undefined],
      ['mcp__github__pr', '<pr>'],
    ])
  })

  it('lists /archive, which the page runs itself, where a pw too old to know it leaves it out', () => {
    expect(
      paletteOptions(palette, undefined, 'Archive this session').map(
        o => o.name
      )
    ).toEqual([
      'archive',
      'status',
      'model',
      'clear',
      'review',
      'mcp__github__pr',
    ])
    expect(paletteOptions(null, undefined, 'Archive this session')).toEqual([
      {
        name: 'archive',
        description: 'Archive this session',
        usage: '/archive',
      },
    ])
    const listed = {
      ...palette,
      commands: [
        { name: 'archive', description: 'From pw' },
        ...(palette.commands ?? []),
      ],
    }
    expect(
      paletteOptions(listed, undefined, 'Archive this session').filter(
        c => c.name === 'archive'
      )
    ).toEqual([{ name: 'archive', description: 'From pw' }])
  })
})
