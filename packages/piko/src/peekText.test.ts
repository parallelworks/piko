import type { Schemas } from './apiClient'
import { lastExchange, peekText } from './peekText'

type Item = Schemas['HistoryItem']

const detail = (
  history: Item[],
  over: Partial<Schemas['AgentSessionDetail']> = {}
) =>
  ({
    machineId: 'm1',
    id: 's1',
    status: 'idle',
    history,
    ...over,
  }) as Schemas['AgentSessionDetail']
const said = (text: string): Item => ({ kind: 'assistant', text })
const asked = (text: string): Item => ({ kind: 'user', text })
const ran = (command: string): Item[] => [
  {
    kind: 'tool_call',
    callId: command,
    toolName: 'Bash',
    toolArgs: JSON.stringify({ command }),
  },
  { kind: 'tool_result', callId: command, toolName: 'Bash', text: 'ok' },
]

describe('peekText', () => {
  it.each([
    ['## Done\n\nAll **214** tests _pass_.', 'Done\nAll 214 tests pass.'],
    [
      'Opened [#12](https://x.test/12), see <https://x.test>',
      'Opened #12, see https://x.test',
    ],
    ['![A chart](https://x.test/a.png)', 'A chart'],
    ['- one\n  * two\n- [x] three', '• one\n  • two\n• three'],
    ['> quoted\n> > twice', 'quoted\ntwice'],
    [
      'Run `a_b_c **x**` in snake_case_name',
      'Run a_b_c **x** in snake_case_name',
    ],
    ['Before\n```go\nx := *p * 2\n```\nAfter', 'Before\nx := *p * 2\nAfter'],
    ['````\n```\ninner\n```\n````', '```\ninner\n```'],
    [
      '| Step | Time |\n| --- | ---: |\n| Build | 2s |',
      'Step · Time\nBuild · 2s',
    ],
    ['One\n\n---\n\nTwo', 'One\nTwo'],
    ['2 * 3 * 4 = 24', '2 * 3 * 4 = 24'],
  ])('reads %j as %j', (markdown, text) => {
    expect(peekText(markdown)).toBe(text)
  })

  it.each([
    ['```npm test``` passes', 'npm test passes'],
    ['See [the page](https://x.test/a_(b)) now', 'See the page now'],
    ['```\n``` not the end\n```\nAfter', '``` not the end\nAfter'],
    ['***\nOne\n_ _ _\nTwo', 'One\nTwo'],
  ])('reads %j as %j, marks and all', (markdown, text) => {
    expect(peekText(markdown)).toBe(text)
  })

  // Each once took seconds, with the page held up meanwhile.
  it.each([
    ['dashes', `${'-'.repeat(50_000)}x`],
    ['spaces', `${' '.repeat(50_000)}x`],
    ['brackets', '['.repeat(50_000)],
    ['links left open', '[a]('.repeat(20_000)],
    ['stars', `${'**a '.repeat(20_000)}`],
    ['underscores', ' _a'.repeat(20_000)],
    ['backticks', '`'.repeat(50_000)],
    ['quotes', '>'.repeat(50_000)],
    ['pipes', `|${'-|'.repeat(20_000)}x`],
  ])('reads a long line of %s without holding up the page', (_, line) => {
    const start = performance.now()
    peekText(line)
    expect(performance.now() - start).toBeLessThan(500)
  })

  it('cuts off what a peek has no room for', () => {
    const text = peekText('word '.repeat(5000))
    expect(text.length).toBeLessThanOrEqual(601)
    expect(text.endsWith('word…')).toBe(true)
  })

  it('shows what hides or turns text around', () => {
    expect(peekText('safe\u202Etxt.exe')).not.toContain('\u202E')
  })
})

describe('lastExchange', () => {
  it('is the last prompt and the last thing said since', () => {
    expect(
      lastExchange(
        detail([
          asked('First'),
          said('Old reply'),
          asked('Open a PR'),
          said('Looking.'),
          ...ran('go test ./...'),
          said('Opened **#12**.'),
          { kind: 'turn_end' },
        ])
      )
    ).toEqual({ prompt: 'Open a PR', reply: 'Opened #12.', step: undefined })
  })

  it('names what was done after it last spoke', () => {
    expect(
      lastExchange(
        detail([asked('Test it'), said('Testing.'), ...ran('go test ./...')])
      )
    ).toEqual({
      prompt: 'Test it',
      reply: 'Testing.',
      step: 'Bash(go test ./...)',
    })
  })

  it('takes the prompt from before the end that was read', () => {
    expect(
      lastExchange(
        detail([said('Still going.')], {
          historyStart: 40,
          earlier: { prompt: 'Fix the build' },
        })
      )
    ).toMatchObject({ prompt: 'Fix the build', reply: 'Still going.' })
  })

  it('leaves the reply to an earlier prompt out', () => {
    expect(
      lastExchange(detail([asked('One'), said('Done one.'), asked('Two')]))
    ).toEqual({ prompt: 'Two', reply: undefined, step: undefined })
  })

  it('takes neither a ! command nor what stands in for compacted history for a prompt', () => {
    expect(
      lastExchange(
        detail([
          asked('Fix it'),
          said('Fixed.'),
          asked(
            '<shell-input>ls</shell-input>\n<shell-stdout>a.txt</shell-stdout>'
          ),
        ])
      )
    ).toMatchObject({ prompt: 'Fix it', reply: 'Fixed.' })
  })
})
