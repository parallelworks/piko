import { chatHandoffPrompt } from './chatHandoff'
import type { PwCodeTranslator } from './messages'

const t = ((key: string, vars?: Record<string, string | number>) =>
  vars
    ? `${key}(${Object.values(vars).join(',')})`
    : key) as unknown as PwCodeTranslator<'agents'>

const message = (role: string, content: string | null, id = role) => ({
  id,
  role,
  content,
  reasoning: '',
  reasoningDuration: 0,
  stopped: false,
  timestamp: '2026-10-09T00:00:00Z',
  toolCallId: '',
  author: { id: 'u1', name: 'Ada' },
})

const conversation = (messages: ReturnType<typeof message>[]) =>
  ({
    id: 'c1',
    title: 'Scaling plan',
    canCollaborate: true,
    isOwner: true,
    createdAt: '2026-10-09T00:00:00Z',
    messages,
  }) as Parameters<typeof chatHandoffPrompt>[0]

describe('chatHandoffPrompt', () => {
  it('puts the task first, then the conversation it continues', () => {
    const prompt = chatHandoffPrompt(
      conversation([
        message('user', 'How do I shard this?'),
        message('assistant', 'Split by tenant.'),
      ]),
      '  apply it to the jobs table ',
      t
    )
    expect(prompt).toBe(
      [
        'apply it to the jobs table',
        'start.handoffIntro(Scaling plan)',
        '## start.handoffUser\n\nHow do I shard this?',
        '## start.handoffAssistant\n\nSplit by tenant.',
      ].join('\n\n')
    )
  })

  it('asks the agent to carry on when no task is typed', () => {
    const prompt = chatHandoffPrompt(
      conversation([message('user', 'hi')]),
      '',
      t
    )
    expect(prompt.startsWith('start.handoffDefaultTask\n\n')).toBe(true)
  })

  it('leaves out tool, system and empty messages', () => {
    const prompt = chatHandoffPrompt(
      conversation([
        message('system', 'be terse'),
        message('user', 'run it'),
        message('tool', '{"ok":true}'),
        message('assistant', null),
      ]),
      'go',
      t
    )
    expect(prompt).not.toContain('be terse')
    expect(prompt).not.toContain('"ok"')
    expect(prompt.match(/## /g)).toHaveLength(1)
  })

  it('keeps the newest messages of a long conversation and says how many were left out', () => {
    const long = 'x'.repeat(30_000)
    const prompt = chatHandoffPrompt(
      conversation([
        message('user', `first ${long}`, 'a'),
        message('assistant', `second ${long}`, 'b'),
        message('user', 'third', 'c'),
      ]),
      'go',
      t
    )
    expect(prompt).not.toContain('first')
    expect(prompt).toContain('second')
    expect(prompt).toContain('third')
    expect(prompt).toContain('start.handoffOmitted(1)')
  })

  it('keeps the last message even when it alone is over the limit', () => {
    const prompt = chatHandoffPrompt(
      conversation([message('user', 'y'.repeat(60_000))]),
      'go',
      t
    )
    expect(prompt).toContain('y'.repeat(60_000))
    expect(prompt).not.toContain('handoffOmitted')
  })
})
