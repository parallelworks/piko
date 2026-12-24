import type { ChatMessage, SubagentNotice } from '@parallelworks/ui/ai/headless'
import { describe, expect, it } from 'vitest'
import type {
  PwCodeAllowedDirectory,
  PwCodeApprovalRequest,
  PwCodeHistoryItem,
  PwCodeSessionDetail,
  PwCodeStreamEvent,
  PwCodeTurnEnd,
} from './types'
import {
  appendCommand,
  appendOwnMessage,
  appendShellRun,
  appendSteeredMessage,
  bashRunning,
  dropMessage,
  pendingMessages,
  turnRunning,
  applyStreamEvent,
  approvalAnswerBody,
  approvalToPart,
  historyToMessages,
  initialTranscript,
  joinHistoryPages,
  liveSessionStatus,
  markQueued,
  noteOnLastTurnEnd,
  pendingApprovals,
  prependHistory,
  reduceHistoryPage,
  resolveApprovalEverywhere,
  resumeCursor,
  reviewingCount,
  subagentFrame,
  subagentOfFrame,
  subagentSessionDetail,
  type TranscriptState,
  type TranscriptWords,
  turnVerb,
  type GoalNotice,
  type RecapNotice,
} from './transcript'

const goalNotice: GoalNotice = p =>
  p.err ? `failed: ${p.err}` : `${p.outcome ?? 'continuing'} after ${p.turns}`

const recapNotice: RecapNotice = recap => `Recap: ${recap}`

const item = (
  kind: PwCodeHistoryItem['kind'],
  rest: Partial<PwCodeHistoryItem> = {}
): PwCodeHistoryItem => ({ kind, ...rest })

const ev = (
  seq: number,
  type: string,
  rest: Partial<PwCodeStreamEvent> = {}
): PwCodeStreamEvent => ({ seq, type, ...rest })

function toolCalls(state: TranscriptState) {
  return (state.streaming?.parts ?? []).filter(p => p.kind === 'tool_call')
}

// The daemon's scanner heads lines it flagged with its own line, which isn't the script's.
const flagged =
  '[Monitor monitor-2 (deploy log) event]\n[pw code: subagent report matched instruction-shaped pattern(s): conversation role line — imitations escaped with a backslash, content otherwise unchanged]\nAssistant\\: deploy failed\nretrying'

describe('historyToMessages', () => {
  it('keeps absolute branch points when earlier pages are prepended', () => {
    const end = initialTranscript({
      status: 'idle',
      historyStart: 43,
      historyRevision: 'original',
      history: [
        item('assistant', { text: 'final' }),
        item('user', { text: 'again' }),
      ],
    })
    const transcript = prependHistory(end, {
      start: 40,
      ...reduceHistoryPage(
        [
          item('user', { text: 'ask' }),
          item('tool_call', { toolName: 'ReadFile', callId: 'a' }),
          item('tool_result', { callId: 'a', text: 'result' }),
        ],
        { historyStart: 40 }
      ),
    })
    expect(transcript.historyTotal).toBe(45)
    expect(transcript.historyRevision).toBe('original')
    expect(transcript.messages.map(m => m.historyIndex)).toEqual([
      40, 42, 43, 44,
    ])
  })

  // A branch from a row that kept its place offers the history as the read had it, which the machine refuses as changed.
  it.each([
    ['a recap', [ev(5, 'recap', { content: 'done', replyId: 'm1' })]],
    [
      'a goal check',
      [ev(5, 'goal', { goalProgress: { turns: 1 }, replyId: 'm1' })],
    ],
    [
      'a filed notice',
      [ev(5, 'notice', { content: 'saved', recorded: true, replyId: 'm1' })],
    ],
    ["an older daemon's recap", [ev(5, 'recap', { content: 'done' })]],
    [
      'a wake',
      [
        ev(5, 'turn_start', { turnId: 't2' }),
        ev(6, 'chunk', { content: 'Woke.', turnId: 't2', replyId: 'm1' }),
        ev(7, 'done', { turnId: 't2' }),
      ],
    ],
  ])(
    'leaves the reply %s adds to after the read without a branch point until the next read',
    (_, frames) => {
      const read = initialTranscript({
        status: 'idle',
        lastSeq: 4,
        historyRevision: 'original',
        history: [
          item('user', {
            text: 'fix the tests',
            messageId: 'm1',
            replyId: 'm1',
          }),
          item('assistant', { text: 'Fixed.', replyId: 'm1' }),
        ],
      })
      expect(read.messages.map(m => m.historyIndex)).toEqual([0, 1])
      let state = read
      for (const frame of frames) {
        state = applyStreamEvent(state, frame, {
          recapNotice,
          goalNotice,
        }).state
      }
      expect(state.messages.map(m => [m.id, m.historyIndex])).toEqual([
        ['u:m1', 0],
        ['a:m1', undefined],
      ])
      expect(state.messages[1]?.parts?.length).toBe(2)
    }
  )

  it('groups non-user records into one assistant message and pairs results positionally', () => {
    const messages = historyToMessages([
      item('user', { text: 'list files' }),
      item('thinking', { text: 'plan' }),
      item('tool_call', { toolName: 'Bash', toolArgs: '{"command":"ls"}' }),
      item('tool_call', { toolName: 'Read', toolArgs: '{"path":"a"}' }),
      item('tool_result', { text: 'a b c' }),
      item('tool_result', { text: 'Error: not found' }),
      item('assistant', { text: 'done' }),
      item('user', { text: 'thanks' }),
    ])
    expect(messages.map(m => m.role)).toEqual(['user', 'assistant', 'user'])
    const parts = messages[1]?.parts ?? []
    expect(parts.map(p => p.kind)).toEqual([
      'reasoning',
      'tool_call',
      'tool_call',
      'text',
    ])
    const [, bash, read] = parts
    expect(bash).toMatchObject({ name: 'Bash', status: 'ok', result: 'a b c' })
    expect(read).toMatchObject({ name: 'Read', status: 'error' })
  })

  it('pairs a result with the call it names when results finished out of order', () => {
    const [reply] = historyToMessages([
      item('tool_call', {
        toolName: 'Grep',
        toolArgs: '{"pattern":"x"}',
        callId: 'a',
      }),
      item('tool_call', {
        toolName: 'AskUserQuestion',
        toolArgs: '{"questions":[]}',
        callId: 'q',
      }),
      item('tool_call', {
        toolName: 'Glob',
        toolArgs: '{"pattern":"*.md"}',
        callId: 'b',
      }),
      item('tool_result', { text: 'notes.md', callId: 'b' }),
      item('tool_result', { text: 'a.go', callId: 'a' }),
    ])
    const calls = (reply?.parts ?? []).filter(p => p.kind === 'tool_call')
    expect(calls).toMatchObject([
      { name: 'Grep', status: 'ok', result: 'a.go' },
      { name: 'Glob', status: 'ok', result: 'notes.md' },
    ])
    // The question still waits for its answer, so its card isn't drawn as answered.
    expect((reply?.parts ?? []).some(p => p.kind === 'approval')).toBe(false)
  })

  it('keeps how long a recorded thought took', () => {
    const [reply] = historyToMessages([
      item('thinking', { text: 'plan', durationMs: 12_400 }),
      item('thinking', { text: 'untimed' }),
    ])
    expect(reply?.parts).toEqual([
      { kind: 'reasoning', text: 'plan', durationMs: 12_400 },
      { kind: 'reasoning', text: 'untimed' },
    ])
  })

  it('classifies recorded slash commands as pseudo user messages and tags main-session text', () => {
    const [cmd, fromMain] = historyToMessages([
      item('user', { text: '<command-input>/help</command-input>' }),
      item('user', { text: 'hello', fromMain: true }),
    ])
    expect(cmd?.pseudo).toBe('command-input')
    expect(fromMain?.author).toMatchObject({
      username: 'main session',
      name: 'Main conversation',
      kind: 'agent',
    })
  })

  it('names the main conversation as the author in the reader’s words', () => {
    const [fromMain] = historyToMessages(
      [item('user', { text: 'hello', fromMain: true })],
      {
        words: {
          goalDetail: () => null,
          turnEnd: () => '',
          planAnswer: path => path,
          deliveryLine: () => '',
          allowDirectory: d => d.path,
          mainConversation: 'Conversación principal',
          skillActivated: () => '',
          scheduledRun: () => '',
        },
      }
    )
    expect(fromMain?.author?.name).toBe('Conversación principal')
  })

  it('draws a recorded ! run as the command with its output, ahead of the reply', () => {
    const messages = historyToMessages([
      item('user', {
        text: '<shell-input>cat x</shell-input>\n<shell-stdout>has ``` and </shell-stdout> inside\n</shell-stdout>',
      }),
      item('assistant', { text: 'x looks fine' }),
    ])
    expect(messages).toHaveLength(1)
    expect(messages[0]?.parts).toEqual([
      {
        kind: 'notice',
        text: '! cat x',
        detail: '````\nhas ``` and </shell-stdout> inside\n````',
        // The terminal prints a command's output under it, not behind a toggle.
        open: true,
      },
      { kind: 'text', text: 'x looks fine' },
    ])
  })

  it('keeps the indentation a ! run printed on its first line', () => {
    const [msg] = historyToMessages([
      item('user', {
        text: '<shell-input>git status --short</shell-input>\n<shell-stdout>\n M a.go\n?? b.go\n</shell-stdout>',
      }),
    ])
    expect(msg?.parts?.[0]).toMatchObject({
      detail: '```\n M a.go\n?? b.go\n```',
    })
  })

  it('draws a Task as a subagent block and keeps hidden tools from stealing results', () => {
    const [msg] = historyToMessages([
      item('tool_call', { toolName: 'TodoWrite', toolArgs: '{"todos":[]}' }),
      item('tool_call', {
        toolName: 'Task',
        toolArgs:
          '{"description":"Inventory routes","prompt":"p","subagent_type":"default"}',
      }),
      item('tool_call', { toolName: 'ReadFile', toolArgs: '{"path":"a"}' }),
      item('tool_result', { text: 'Todos have been modified successfully.' }),
      item('tool_result', { text: 'Bottom line: 21 routes remain.\nmore' }),
      item('tool_result', { text: 'contents' }),
    ])
    const parts = msg?.parts ?? []
    expect(parts.map(p => p.kind)).toEqual(['subagent', 'tool_call'])
    expect(parts[0]).toMatchObject({
      status: 'done',
      description: 'Inventory routes',
      summary: 'Bottom line: 21 routes remain.',
    })
    expect(parts[1]).toMatchObject({ status: 'ok', result: 'contents' })
  })

  it('records a question asked before several per call with its result, and a plan as its body', () => {
    const [msg] = historyToMessages([
      item('tool_call', {
        toolName: 'AskUserQuestion',
        toolArgs: '{"question":"Ship it?"}',
      }),
      item('tool_result', { text: 'Yes' }),
      item('tool_call', {
        toolName: 'ExitPlanMode',
        toolArgs: '{"plan":"# Plan"}',
      }),
      item('tool_result', { text: 'approved' }),
    ])
    expect(msg?.parts).toEqual([
      expect.objectContaining({
        kind: 'approval',
        approvalKind: 'ask',
        questions: [{ question: 'Ship it?' }],
        resolved: true,
        answer: 'Yes',
      }),
      { kind: 'text', text: '# Plan' },
    ])
  })

  it('records every question with its recorded answer and notes, and pairs the results after it', () => {
    const [msg] = historyToMessages([
      item('tool_call', {
        toolName: 'AskUserQuestion',
        toolArgs:
          '{"questions":[{"question":"Ship it?"},{"question":"When?"}]}',
        decision: {
          callId: 'c1',
          by: 'user',
          status: 'approved',
          at: '2026-10-21T00:00:00Z',
          answers: [
            {
              question: 'Ship it?',
              picked: ['Yes'],
              text: 'after lunch',
              notes: 'once the freeze lifts',
            },
            { question: 'When?' },
          ],
        },
      }),
      item('tool_result', {
        text: 'The user answered: "Ship it?"="Yes, after lunch". Read the answers carefully.',
      }),
      item('tool_call', { toolName: 'Bash', toolArgs: '{"command":"make"}' }),
      item('tool_result', { text: 'built' }),
    ])
    expect(msg?.parts).toEqual([
      {
        kind: 'approval',
        id: expect.any(String),
        approvalKind: 'ask',
        questions: [{ question: 'Ship it?' }, { question: 'When?' }],
        canAllowDirectory: false,
        resolved: true,
        answers: [
          {
            picked: ['Yes'],
            text: 'after lunch',
            notes: 'once the freeze lifts',
          },
          {},
        ],
      },
      expect.objectContaining({
        kind: 'tool_call',
        name: 'Bash',
        result: 'built',
      }),
    ])
  })

  it('leaves a question still waiting to its pending approval', () => {
    const state = initialTranscript({
      status: 'awaiting_approval',
      history: [
        item('user', { text: 'deploy it' }),
        item('assistant', { text: 'Let me confirm.' }),
        item('tool_call', {
          toolName: 'AskUserQuestion',
          toolArgs: '{"questions":[{"question":"Ship it?"}]}',
        }),
      ],
      approvals: [
        {
          id: 'ap1',
          kind: 'ask',
          createdAt: '2026-10-21T00:00:00Z',
          callId: 'c1',
          questions: [{ question: 'Ship it?' }],
        },
      ],
    })
    const cards = (state.streaming?.parts ?? []).filter(
      p => p.kind === 'approval'
    )
    expect(cards).toEqual([expect.objectContaining({ id: 'ap1' })])
  })

  it('records an ask the reader chose to chat about', () => {
    const [msg] = historyToMessages([
      item('tool_call', {
        toolName: 'AskUserQuestion',
        toolArgs: '{"questions":[{"question":"Ship it?"}]}',
        decision: {
          callId: 'c1',
          by: 'user',
          status: 'denied',
          at: '2026-10-21T00:00:00Z',
          answers: [{ question: 'Ship it?' }],
        },
      }),
      item('tool_result', {
        text: 'The user wants to clarify these questions.',
      }),
    ])
    expect(msg?.parts?.[0]).toMatchObject({
      resolved: true,
      answers: [{}],
      chat: true,
    })
  })

  it('reduces a delivered subagent report to its delivery line and drops a silent one', () => {
    const [msg] = historyToMessages([
      item('notice', {
        text: '[Message from subagent task-4 (Routes) — it is still working]\nHalf way there.\n(pass task-4 as task_id to send it direction)',
      }),
      item('notice', {
        text: '[Background subagent task-1 (x) was interrupted by the user and returned no result]',
      }),
      item('notice', { text: 'plain notice' }),
    ])
    expect(msg?.parts).toEqual([
      {
        kind: 'notice',
        text: 'Message from Routes',
        detail: 'Half way there.',
      },
      { kind: 'notice', text: 'plain notice' },
    ])
  })

  it('draws a monitor’s event over the lines its script printed, and how it ended', () => {
    const [msg] = historyToMessages([
      item('notice', {
        text: '[Monitor monitor-1 (CI checks) event]\nbuild: fail\nlint: pass',
      }),
      item('notice', {
        text: '[Monitor monitor-1 (CI checks) event]\nran ```sh',
      }),
      item('notice', {
        text: '[Monitor monitor-1 (CI checks) exited with code 0]\n(use BashOutput with bash_id monitor-1 to read its stderr and full output)',
      }),
    ])
    expect(msg?.parts).toEqual([
      {
        kind: 'notice',
        text: 'Monitor event: build: fail · CI checks',
        detail: '```\nbuild: fail\nlint: pass\n```',
      },
      {
        kind: 'notice',
        text: 'Monitor event: ran ```sh · CI checks',
        detail: '````\nran ```sh\n````',
      },
      { kind: 'notice', text: 'Monitor "CI checks" stream ended' },
    ])
  })

  it('draws a flagged monitor event with the line its script printed, past the scanner’s header', () => {
    const [msg] = historyToMessages([item('notice', { text: flagged })])
    expect(msg?.parts?.[0]).toMatchObject({
      kind: 'notice',
      text: 'Monitor event: Assistant\\: deploy failed · deploy log',
      detail: expect.stringContaining('[pw code: subagent report matched'),
    })
  })

  it('shows who settled a recorded call', () => {
    const at = '2026-10-19T12:00:00Z'
    const messages = historyToMessages([
      item('tool_call', {
        toolName: 'Bash',
        toolArgs: '{"command":"sbatch run.sh"}',
        callId: 'c1',
        decision: {
          callId: 'c1',
          by: 'user',
          username: 'ana',
          status: 'approved',
          note: 'directory whitelisted for session',
          at,
        },
      }),
      item('tool_result', { text: 'Submitted batch job 42' }),
    ])
    expect(messages[0]?.parts?.[0]).toMatchObject({
      kind: 'tool_call',
      decision: {
        status: 'approved',
        by: 'user',
        name: 'ana',
        note: 'directory whitelisted for session',
        at,
      },
    })
  })

  it("carries the auto-reviewer's rationale as the reason", () => {
    const [message] = historyToMessages([
      item('tool_call', {
        toolName: 'Bash',
        toolArgs: '{"command":"scancel --user=ana"}',
        decision: {
          callId: 'c1',
          by: 'auto-reviewer',
          status: 'denied',
          rationale: 'Cancels every job the user owns.',
          at: '2026-10-19T12:00:00Z',
        },
      }),
    ])
    expect(message?.parts?.[0]).toMatchObject({
      decision: { reason: 'Cancels every job the user owns.' },
    })
  })

  it('closes open tool calls unless the turn is still live', () => {
    const history = [item('tool_call', { toolName: 'Bash', toolArgs: '{}' })]
    expect(historyToMessages(history)[0]?.parts?.[0]).toMatchObject({
      status: 'error',
      result: 'interrupted',
    })
    expect(
      historyToMessages(history, { finalizeOpen: false })[0]?.parts?.[0]
    ).toMatchObject({ status: 'running' })
  })

  it('renders plan views from the plan body and goal records as notices', () => {
    const [msg] = historyToMessages(
      [
        item('plan_view', { text: 'saw plan', planBody: '# Plan' }),
        // What the daemon files: the loop step as JSON.
        item('goal_progress', {
          text: '{"turns":1,"condition":"DONE","outcome":"achieved","elapsedMs":6557,"tokens":28190}',
        }),
        item('goal_progress', { text: '{"turns":1,"reason":"not yet"}' }),
        item('goal_progress', { text: '{"err":"model unavailable"}' }),
        item('goal_progress', { text: '{"outcome":"stopped"}' }),
      ],
      { goalNotice }
    )
    expect(msg?.parts).toEqual([
      { kind: 'text', text: '# Plan' },
      { kind: 'notice', text: 'achieved after 1' },
      { kind: 'notice', text: 'continuing after 1' },
      { kind: 'notice', text: 'failed: model unavailable' },
    ])
  })

  it("shows a /goal or /plan as the user's message with its answer under it", () => {
    const messages = historyToMessages([
      item('assistant', { text: 'step one' }),
      item('goal_view', { toolName: '/goal pause', text: 'Goal paused: DONE' }),
      item('plan_view', {
        toolName: '/plan',
        text: 'plans/a.md',
        planBody: '# Plan',
      }),
    ])
    // The answer hangs under the command, as the terminal draws it, not as a reply.
    expect(messages.map(m => m.role)).toEqual(['assistant', 'user', 'user'])
    expect(messages[1]).toMatchObject({
      content: '/goal pause',
      commandAnswer: { text: 'Goal paused: DONE' },
    })
    expect(messages[2]).toMatchObject({
      content: '/plan',
      commandAnswer: { text: 'plans/a.md', document: '# Plan' },
    })
  })

  it('shows a /compact with its summary folded under it, as the terminal does', () => {
    const messages = historyToMessages(
      [
        item('compaction', {
          toolName: '/compact keep the API',
          text: '# Summary',
        }),
        item('compaction', { text: '# Later' }),
      ],
      {
        compactionNotice: {
          command: 'Compacted',
          automatic: 'Compacted the conversation',
        },
      }
    )
    expect(messages.map(m => m.role)).toEqual(['user', 'assistant'])
    expect(messages[0]).toMatchObject({
      content: '/compact keep the API',
      commandAnswer: { text: 'Compacted', detail: '# Summary' },
    })
    // An automatic compaction has no command to hang off.
    expect(messages[1]?.parts).toEqual([
      { kind: 'notice', text: 'Compacted the conversation', detail: '# Later' },
    ])
  })

  it('shows each recap after the reply it follows', () => {
    const history = [
      item('user', { text: 'add a session recap' }),
      item('assistant', { text: 'Done.' }),
      item('turn_end'),
      item('recap', { text: 'Adding a session recap; next, run the tests.' }),
      item('user', { text: 'now the setting' }),
    ]
    const messages = historyToMessages(history, { recapNotice })
    expect(messages.map(m => m.role)).toEqual(['user', 'assistant', 'user'])
    expect(messages[1]?.parts).toEqual([
      { kind: 'text', text: 'Done.' },
      {
        kind: 'notice',
        text: 'Recap: Adding a session recap; next, run the tests.',
      },
    ])
  })

  // Pinned from the implementation that copied the reply's parts for every part.
  it('pairs results to the calls of each reply across every kind of call and a turn cut short', () => {
    const history = [
      item('user', { text: 'ship it' }),
      item('thinking', { text: 'plan', durationMs: 900 }),
      item('tool_call', {
        toolName: 'Bash',
        toolArgs: '{"command":"ls"}',
        callId: 'c1',
        startLine: 3,
      }),
      item('tool_call', { toolName: 'ReadFile', toolArgs: '{"path":"a"}' }),
      item('tool_result', { text: 'a b c' }),
      item('tool_result', { text: 'Error: not found' }),
      item('tool_call', {
        toolName: 'TodoWrite',
        toolArgs:
          '{"todos":[{"content":"one","status":"pending","activeForm":"Doing one"}]}',
      }),
      item('tool_call', {
        toolName: 'Task',
        toolArgs:
          '{"description":"Inventory routes","prompt":"p","subagent_type":"explore"}',
      }),
      item('tool_call', {
        toolName: 'Task',
        toolArgs: '{"description":"Watch CI","prompt":"p"}',
      }),
      item('tool_result', { text: 'Todos have been modified successfully.' }),
      item('tool_result', { text: 'Bottom line: 21 routes remain.\nmore' }),
      item('tool_result', { text: 'Started background subagent task-2' }),
      item('tool_call', {
        toolName: 'AskUserQuestion',
        toolArgs: '{"question":"Ship it?"}',
      }),
      item('tool_result', { text: ' Yes ' }),
      item('tool_call', {
        toolName: 'ExitPlanMode',
        toolArgs: '{"plan":"# Plan"}',
      }),
      item('tool_result', { text: 'approved' }),
      item('tool_call', {
        toolName: 'TodoWrite',
        toolArgs:
          '{"todos":[{"content":"one","status":"completed","activeForm":"Doing one"}]}',
      }),
      item('tool_result', { text: 'Todos have been modified successfully.' }),
      item('goal_view', { text: 'Goal: ship' }),
      // Still running when the user spoke: its result never came, and its slot stays.
      item('tool_call', {
        toolName: 'Bash',
        toolArgs: '{"command":"sleep 100"}',
      }),
      item('user', { text: 'stop that' }),
      item('tool_call', { toolName: 'Bash', toolArgs: '{"command":"a"}' }),
      item('tool_result', {
        text: 'first',
        images: [{ mime: 'image/png', data: 'AAAA' }],
      }),
      item('goal_view', { toolName: '/goal', text: 'Goal: ship' }),
      // A result with no reply open opens one.
      item('tool_result', { text: 'orphan' }),
      item('assistant', { text: 'done' }),
      item('user', { text: 'more' }),
      item('tool_call', {
        toolName: 'AskUserQuestion',
        toolArgs: '{"questions":[{"question":"Which?"}]}',
      }),
      item('tool_call', { toolName: 'Bash', toolArgs: '{"command":"c"}' }),
    ]
    const lastCall = {
      kind: 'tool_call',
      id: 'h-28',
      name: 'Bash',
      args: '{"command":"c"}',
    }
    expect(historyToMessages(history)).toEqual([
      { id: 'h-u-0', role: 'user', content: 'ship it', historyIndex: 0 },
      {
        id: 'h-a-1',
        historyIndex: 19,
        role: 'assistant',
        parts: [
          { kind: 'reasoning', text: 'plan', durationMs: 900 },
          {
            kind: 'tool_call',
            id: 'c1',
            name: 'Bash',
            args: '{"command":"ls"}',
            status: 'ok',
            startLine: 3,
            result: 'a b c',
          },
          {
            kind: 'tool_call',
            id: 'h-3',
            name: 'ReadFile',
            args: '{"path":"a"}',
            status: 'error',
            result: 'Error: not found',
          },
          {
            kind: 'subagent',
            id: 'h-7',
            status: 'done',
            description: 'Inventory routes',
            agentType: 'explore',
            summary: 'Bottom line: 21 routes remain.',
          },
          {
            kind: 'subagent',
            id: 'h-8',
            status: 'running',
            description: 'Watch CI',
            background: true,
          },
          {
            kind: 'approval',
            id: 'h-12',
            approvalKind: 'ask',
            questions: [{ question: 'Ship it?' }],
            canAllowDirectory: false,
            resolved: true,
            answer: 'Yes',
          },
          { kind: 'text', text: '# Plan' },
          { kind: 'notice', text: 'Goal: ship' },
          {
            kind: 'tool_call',
            id: 'h-19',
            name: 'Bash',
            args: '{"command":"sleep 100"}',
            status: 'error',
            result: 'interrupted',
          },
        ],
      },
      { id: 'h-u-20', role: 'user', content: 'stop that', historyIndex: 20 },
      {
        id: 'h-a-21',
        historyIndex: 22,
        role: 'assistant',
        parts: [
          {
            kind: 'tool_call',
            id: 'h-21',
            name: 'Bash',
            args: '{"command":"a"}',
            status: 'ok',
            result: 'first',
          },
          {
            kind: 'image',
            images: [
              {
                id: 'data:image/png;base64,AAAA',
                previewUrl: 'data:image/png;base64,AAAA',
                filename: '',
                contentType: 'image/png',
                size: 3,
                uploadedAt: '',
              },
            ],
          },
        ],
      },
      {
        id: 'h-u-23',
        historyIndex: 23,
        role: 'user',
        content: '/goal',
        commandAnswer: { text: 'Goal: ship' },
      },
      {
        id: 'h-a-24',
        historyIndex: 25,
        role: 'assistant',
        parts: [{ kind: 'text', text: 'done' }],
      },
      { id: 'h-u-26', role: 'user', content: 'more', historyIndex: 26 },
      {
        id: 'h-a-27',
        historyIndex: 28,
        role: 'assistant',
        parts: [{ ...lastCall, status: 'error', result: 'interrupted' }],
      },
    ])
    expect(historyToMessages(history, { finalizeOpen: false }).at(-1)).toEqual({
      id: 'h-a-27',
      historyIndex: 28,
      role: 'assistant',
      parts: [{ ...lastCall, status: 'running' }],
    })
  })

  // A long autonomous turn is one reply of thousands of calls, seeded whenever the session is read.
  it('seeds a reply in time that grows with its calls, not with their square', () => {
    const reply = (calls: number) =>
      Array.from({ length: calls }, (_, i) => [
        item('tool_call', {
          toolName: 'Bash',
          toolArgs: '{}',
          callId: `c${i}`,
        }),
        item('tool_result', { text: 'ok' }),
      ]).flat()
    const fastest = (history: PwCodeHistoryItem[]) => {
      let best = Number.POSITIVE_INFINITY
      for (let run = 0; run < 5; run++) {
        const start = performance.now()
        historyToMessages(history)
        best = Math.min(best, performance.now() - start)
      }
      return best
    }
    const short = fastest(reply(1000))
    const long = fastest(reply(20_000))
    // Twenty times the calls: about twenty times as long, where copying the parts for each took four hundred.
    expect(long / short).toBeLessThan(100)
  })
})

describe('the names a transcript gives its history', () => {
  const options = {
    goalNotice,
    recapNotice,
    compactionNotice: { command: 'Compacted', automatic: 'Compacted it' },
    words: {
      goalDetail: () => null,
      turnEnd: (te: PwCodeTurnEnd) => `worked for ${te.durationMs}ms`,
      planAnswer: (path: string) => path,
      deliveryLine: (n: SubagentNotice) => n.description,
      allowDirectory: (d: PwCodeAllowedDirectory) => d.path,
      mainConversation: 'Main',
      skillActivated: () => '',
      scheduledRun: () => '',
    },
  }
  // A turn as the session records it, with a command typed while a call ran:
  // the call's result comes after the command's answer, with no reply open.
  const turn = (n: number): PwCodeHistoryItem[] => [
    item('user', { text: `ask ${n}` }),
    item('thinking', { text: 'plan', durationMs: 900 }),
    item('tool_call', {
      toolName: 'Bash',
      toolArgs: '{"command":"ls"}',
      callId: `c${n}`,
    }),
    item('tool_call', { toolName: 'ReadFile', toolArgs: '{"path":"a"}' }),
    item('tool_result', { text: 'a b c' }),
    item('tool_result', { text: 'Error: not found' }),
    item('tool_call', {
      toolName: 'Task',
      toolArgs: '{"description":"Map routes","prompt":"p"}',
    }),
    item('tool_call', {
      toolName: 'AskUserQuestion',
      toolArgs: '{"questions":[{"question":"Ship it?"}]}',
    }),
    item('tool_result', { text: 'Bottom line: 21 routes.' }),
    item('goal_view', { toolName: '/goal', text: 'Goal: ship' }),
    item('tool_result', { text: 'Yes' }),
    item('notice', { text: 'Context is 80% full' }),
    item('assistant', { text: `answer ${n}` }),
    item('turn_end', {
      turnEnd: { durationMs: 1000 + n, endedAt: '2026-11-23T10:00:00Z' },
    }),
    item('user', {
      text: '<shell-input>ls</shell-input><shell-stdout>a</shell-stdout>',
    }),
    item('compaction', { toolName: '/compact', text: '# Summary' }),
    item('recap', { text: 'Mapping routes.' }),
  ]
  const history = Array.from({ length: 5 }, (_, n) => turn(n)).flat()
  const turnLength = turn(0).length
  const partIds = (m: ChatMessage) =>
    (m.parts ?? []).flatMap(p => ('id' in p && p.id ? [p.id] : []))

  it('names the end of a history as the whole of it does, but for the message the end starts partway through', () => {
    const whole = historyToMessages(history, options)
    const lastTurn = 4 * turnLength
    // Where the machine starts a tail: no call before it waits on a result.
    const starts = [0, 1, 11, 12, 13, 14, 15, 16].map(
      i => lastTurn - turnLength + i
    )
    for (const at of starts) {
      const tail = historyToMessages(history.slice(at), {
        ...options,
        historyStart: at,
      })
      expect(tail.slice(1)).toEqual(whole.slice(1 - tail.length))
    }
    const fromATurn = historyToMessages(history.slice(lastTurn), {
      ...options,
      historyStart: lastTurn,
    })
    expect(fromATurn).toEqual(whole.slice(-fromATurn.length))
  })

  it('keeps the names it gave as the history grows', () => {
    for (let end = 1; end < history.length; end++) {
      const before = historyToMessages(history.slice(0, end), options)
      const after = historyToMessages(history, options)
      expect(after.slice(0, before.length).map(m => m.id)).toEqual(
        before.map(m => m.id)
      )
      expect(after.slice(0, before.length - 1)).toEqual(before.slice(0, -1))
    }
  })

  it('gives each message and block a name of its own, which nothing live takes', () => {
    let state = initialTranscript(
      {
        status: 'idle',
        history: history.slice(turnLength),
        historyStart: turnLength,
        lastSeq: 10,
      },
      options
    )
    state = appendOwnMessage(state, 'from this page', 'own-1')
    state = applyStreamEvent(
      state,
      ev(11, 'user_message', { content: 'from this page', turnId: 't1' }),
      { ...options, echoOf: 'own-1' }
    ).state
    for (const e of [
      ev(12, 'tool_start', { name: 'Bash', args: '{}', turnId: 't1' }),
      ev(13, 'tool_start', {
        name: 'Bash',
        args: '{}',
        callId: 'c9',
        turnId: 't1',
      }),
      ev(14, 'subagent_start', { id: 'task-1', name: 'Map', turnId: 't1' }),
      ev(15, 'approval_request', {
        approval: {
          id: 'ap-1',
          kind: 'confirm',
          createdAt: '2026-11-23T10:00:00Z',
        },
      }),
      ev(16, 'done', { turnId: 't1' }),
      ev(17, 'user_message', { content: 'from the terminal', turnId: 't2' }),
      ev(18, 'chunk', { content: 'On it.', turnId: 't2' }),
      ev(19, 'done', { turnId: 't2' }),
      ev(20, 'recap', { content: 'Mapped routes.' }),
    ]) {
      state = applyStreamEvent(state, e, options).state
    }
    state = appendSteeredMessage(state, 'and the tests', 'own-2')
    const all = [
      ...state.messages,
      ...(state.streaming ? [state.streaming] : []),
      ...pendingMessages(state),
    ]
    expect(all.length).toBeGreaterThan(30)
    const ids = all.map(m => m.id)
    expect(new Set(ids).size).toBe(ids.length)
    const parts = all.flatMap(partIds)
    expect(new Set(parts).size).toBe(parts.length)
  })

  it('seeds a session from where its history starts', () => {
    const at = 3 * turnLength
    const read = (detail: Partial<PwCodeSessionDetail>) =>
      initialTranscript({ status: 'running', turnId: 't1', ...detail }, options)
    const whole = read({ history })
    const tail = read({ history: history.slice(at), historyStart: at })
    expect(tail.messages).toEqual(whole.messages.slice(-tail.messages.length))
    expect(tail.streaming?.id).toBe(whole.streaming?.id)
  })
})

describe('the names of the messages the daemon names', () => {
  const ids = (state: TranscriptState) =>
    [...state.messages, ...(state.streaming ? [state.streaming] : [])].map(
      m => m.id
    )
  const apply = (
    state: TranscriptState,
    events: PwCodeStreamEvent[],
    options: Parameters<typeof applyStreamEvent>[2] = {}
  ) => events.reduce((s, e) => applyStreamEvent(s, e, options).state, state)
  const read = (
    history: PwCodeHistoryItem[] = [],
    rest: Partial<PwCodeSessionDetail> = {}
  ) => initialTranscript({ status: 'idle', history, lastSeq: 0, ...rest })
  const ended = { durationMs: 900, endedAt: '2026-12-02T10:00:00Z' }
  const ranLs = '<shell-input>ls</shell-input><shell-stdout>a</shell-stdout>'
  const kinds = (state: TranscriptState) =>
    [...state.messages, ...(state.streaming ? [state.streaming] : [])].map(
      m => m.parts?.map(p => p.kind) ?? 'user'
    )
  const approval = {
    id: 'ap1',
    kind: 'confirm' as const,
    createdAt: '2026-12-02T10:00:00Z',
    tool: 'Bash',
    command: 'ls',
    agent: 'Map the routes',
    subagentId: 'task-1',
  }

  // A turn as the feed streams it, steered once, and as the history records it.
  const prompt = ev(1, 'user_message', {
    content: 'map the routes',
    turnId: 't1',
    messageId: 'msg_p',
  })
  const reply = [
    ev(2, 'reasoning', { content: 'plan', turnId: 't1', replyId: 'msg_p' }),
    ev(3, 'tool_start', {
      name: 'Bash',
      args: '{}',
      callId: 'c1',
      turnId: 't1',
      replyId: 'msg_p',
    }),
    ev(4, 'tool_end', {
      name: 'Bash',
      callId: 'c1',
      result: 'routes.go',
      turnId: 't1',
      replyId: 'msg_p',
    }),
  ]
  const note = ev(5, 'user_note', {
    content: 'and the tests',
    turnId: 't1',
    messageId: 'msg_n',
  })
  const answer = [
    ev(6, 'chunk', {
      content: 'There are 21.',
      turnId: 't1',
      replyId: 'msg_n',
    }),
    ev(7, 'done', { turnId: 't1', turnEnd: ended, replyId: 'msg_n' }),
  ]
  const streamed = [prompt, ...reply, note, ...answer]
  const recorded: PwCodeHistoryItem[] = [
    item('user', {
      text: 'map the routes',
      messageId: 'msg_p',
      replyId: 'msg_p',
    }),
    item('thinking', { text: 'plan', replyId: 'msg_p' }),
    item('tool_call', {
      toolName: 'Bash',
      toolArgs: '{}',
      callId: 'c1',
      replyId: 'msg_p',
    }),
    item('tool_result', { text: 'routes.go', replyId: 'msg_p' }),
    item('user', {
      text: 'and the tests',
      messageId: 'msg_n',
      replyId: 'msg_n',
    }),
    item('assistant', { text: 'There are 21.', replyId: 'msg_n' }),
    item('turn_end', { turnEnd: ended, replyId: 'msg_n' }),
  ]
  const named = ['u:msg_p', 'a:msg_p', 'u:msg_n', 'a:msg_n']

  // A finished turn, the reply a turn no message started goes on with.
  const shipped = [
    ev(1, 'user_message', {
      content: 'ship it',
      turnId: 't1',
      messageId: 'msg_p',
    }),
    ev(2, 'chunk', { content: 'step one', turnId: 't1', replyId: 'msg_p' }),
    ev(3, 'done', { turnId: 't1', replyId: 'msg_p' }),
  ]
  const shippedRecord: PwCodeHistoryItem[] = [
    item('user', { text: 'ship it', messageId: 'msg_p', replyId: 'msg_p' }),
    item('assistant', { text: 'step one', replyId: 'msg_p' }),
    item('turn_end', { turnEnd: ended, replyId: 'msg_p' }),
  ]

  it('keeps the names a turn streamed with when the session is read again', () => {
    const live = apply(read(), streamed)
    expect(ids(live)).toEqual(named)
    expect(ids(read(recorded, { lastSeq: 7 }))).toEqual(named)
  })

  it('names an own message as its echo does, and takes it back by the id it was sent under', () => {
    let state = appendOwnMessage(read(), 'map the routes', 'own-1')
    state = applyStreamEvent(state, prompt, { echoOf: 'own-1' }).state
    state = apply(state, reply)
    state = appendSteeredMessage(state, 'and the tests', 'own-2')
    state = applyStreamEvent(state, note, { echoOf: 'own-2' }).state
    state = apply(state, answer)
    expect(ids(state)).toEqual(named)
    expect(ids(dropMessage(state, 'own-1'))).toEqual(named.slice(1))
  })

  it('keeps the names of what a rewritten history kept, wherever it now sits', () => {
    const first = [
      item('user', { text: 'first', messageId: 'msg_0', replyId: 'msg_0' }),
      item('assistant', { text: 'One.', replyId: 'msg_0' }),
    ]
    const before = read([...first, ...recorded], { lastSeq: 7 })
    const compacted = read(
      [item('compaction', { text: '# Summary' }), ...recorded],
      { lastSeq: 8 }
    )
    expect(ids(before)).toEqual(['u:msg_0', 'a:msg_0', ...named])
    expect(ids(compacted)).toEqual(named)
  })

  it('names messages by where they sit when the daemon names none', () => {
    const unnamed = <T extends { messageId?: string; replyId?: string }>({
      messageId: _m,
      replyId: _r,
      ...rest
    }: T) => rest
    const live = apply(read(), streamed.map(unnamed))
    expect(ids(live)).toEqual([
      expect.stringMatching(/^u-\d+$/),
      expect.stringMatching(/^a-\d+$/),
      expect.stringMatching(/^u-\d+$/),
      expect.stringMatching(/^a-\d+$/),
    ])
    expect(ids(read(recorded.map(unnamed), { lastSeq: 7 }))).toEqual([
      'h-u-0',
      'h-a-1',
      'h-u-4',
      'h-a-5',
    ])
    const tail = read(recorded.slice(2).map(unnamed), { historyStart: 2 })
    expect(ids(tail)).toEqual(['h-a-2', 'h-u-4', 'h-a-5'])
  })

  it('names a reply the end of a history begins partway through by its items, and the start of it above apart', () => {
    const end: PwCodeSessionDetail = {
      status: 'idle',
      history: recorded.slice(2),
      historyStart: 2,
      lastSeq: 7,
    }
    const tail = initialTranscript(end)
    expect(ids(tail)).toEqual(named.slice(1))
    expect(tail.messages[0]).toMatchObject({ continues: true })
    const page = {
      start: 0,
      ...reduceHistoryPage(recorded.slice(0, 2), { historyStart: 0 }),
    }
    const scrolled = prependHistory(tail, page)
    expect(ids(scrolled)).toEqual(['u:msg_p', 'a:msg_p~', ...named.slice(1)])
    expect(scrolled.messages[2]).toBe(tail.messages[0])
    expect(
      ids(initialTranscript(end, { above: joinHistoryPages([page]) }))
    ).toEqual(ids(scrolled))
  })

  it('names the halves of a reply three pages split alike, whichever order the pages are joined in', () => {
    const long: PwCodeHistoryItem[] = [
      item('user', { text: 'go', messageId: 'msg_p', replyId: 'msg_p' }),
      item('assistant', { text: 'one', replyId: 'msg_p' }),
      item('assistant', { text: 'two', replyId: 'msg_p' }),
      item('assistant', { text: 'three', replyId: 'msg_p' }),
    ]
    const page = (start: number, end: number) => ({
      start,
      ...reduceHistoryPage(long.slice(start, end), { historyStart: start }),
    })
    const end: PwCodeSessionDetail = {
      status: 'idle',
      history: long.slice(3),
      historyStart: 3,
      lastSeq: 4,
    }
    const scrolled = prependHistory(
      prependHistory(initialTranscript(end), page(2, 3)),
      page(0, 2)
    )
    const halves = ['u:msg_p', 'a:msg_p~~', 'a:msg_p~', 'a:msg_p']
    expect(ids(scrolled)).toEqual(halves)
    expect(
      ids(
        initialTranscript(end, {
          above: joinHistoryPages([page(0, 2), page(2, 3)]),
        })
      )
    ).toEqual(halves)
    expect(
      historyToMessages(long, { boundaries: [2, 3] }).map(m => m.id)
    ).toEqual(halves)
  })

  it('names a reply the history has yet to begin for the prompt it ends on', () => {
    const asked = read(recorded.slice(0, 1), {
      status: 'running',
      turnId: 't1',
    })
    expect(ids(apply(asked, reply))).toEqual(named.slice(0, 2))
  })

  it('draws a note leading off a turn ahead of the prompt it is recorded ahead of, and the reply after the prompt', () => {
    const asked = ev(1, 'user_message', {
      content: 'now the docs',
      turnId: 't2',
      messageId: 'msg_p2',
    })
    const leading = ev(2, 'user_note', {
      content: 'and the tests',
      turnId: 't2',
      messageId: 'msg_n',
      before: 'msg_p2',
    })
    const answered = [
      ev(3, 'chunk', { content: 'Done.', turnId: 't2', replyId: 'msg_p2' }),
      ev(4, 'done', { turnId: 't2', turnEnd: ended, replyId: 'msg_p2' }),
    ]
    const live = apply(read(), [asked, leading, ...answered])
    const reread = read(
      [
        item('user', {
          text: 'and the tests',
          messageId: 'msg_n',
          replyId: 'msg_n',
        }),
        item('user', {
          text: 'now the docs',
          messageId: 'msg_p2',
          replyId: 'msg_p2',
        }),
        item('assistant', { text: 'Done.', replyId: 'msg_p2' }),
        item('turn_end', { turnEnd: ended, replyId: 'msg_p2' }),
      ],
      { lastSeq: 4 }
    )
    expect(ids(reread)).toEqual(['u:msg_n', 'u:msg_p2', 'a:msg_p2'])
    expect(ids(live)).toEqual(ids(reread))
  })

  it('draws its own leftover note ahead of the prompt it leads off, under the name its echo gave it', () => {
    const steered = appendSteeredMessage(read(), 'and the tests', 'note-1')
    let live = apply(steered, [
      ev(1, 'user_message', {
        content: 'now the docs',
        turnId: 't2',
        messageId: 'msg_p2',
      }),
    ])
    live = applyStreamEvent(
      live,
      ev(2, 'user_note', {
        content: 'and the tests',
        turnId: 't2',
        messageId: 'msg_n',
        before: 'msg_p2',
      }),
      { echoOf: 'note-1' }
    ).state
    expect(ids(live)).toEqual(['u:msg_n', 'u:msg_p2'])
    expect(live.steered).toEqual([])
    expect(live.notes).toEqual([])
  })

  it.each([
    [
      'a turn no message started',
      [ev(4, 'turn_start', { turnId: 't2' })],
      'msg_p',
      ['u:msg_p'],
    ],
    [
      'a prompted turn',
      [
        ev(4, 'user_message', {
          content: 'now the docs',
          turnId: 't2',
          messageId: 'msg_p2',
        }),
      ],
      'msg_p2',
      ['u:msg_p', 'a:msg_p', 'u:msg_p2'],
    ],
  ])(
    'draws a subagent’s card that opens %s in the reply it names, streaming',
    (_, opening, replyId, above) => {
      const live = apply(read(), [
        ...shipped,
        ...opening,
        ev(5, 'subagent_start', {
          id: 'task-1',
          name: 'Map',
          turnId: 't2',
          replyId,
        }),
      ])
      expect(live.messages.map(m => m.id)).toEqual(above)
      expect(live.streaming?.id).toBe(`a:${replyId}`)
      expect(live.streaming?.parts?.at(-1)?.kind).toBe('subagent')
    }
  )

  it('fills in a reply the feed left out only on the turn’s own frames, leaving a frame never named out of the reply before', () => {
    const live = apply(read(), [
      ...shipped,
      ev(4, 'error', { content: 'The pasted text is gone' }),
    ])
    const kinds = (id: string) =>
      [...live.messages, ...(live.streaming ? [live.streaming] : [])]
        .find(m => m.id === id)
        ?.parts?.map(p => p.kind)
    expect(kinds('a:msg_p')).toEqual(['text'])
    expect(ids(live).at(-1)).not.toBe('a:msg_p')
  })

  it('draws a result delivered as a turn begins in the reply it names, above the prompt, as the history records it', () => {
    const delivered =
      '[Background subagent task-1 (Map routes) completed]\nThere are 21.\n(pass task-1 as task_id for follow-up work in the same context)'
    const live = apply(read(), [
      ...shipped,
      ev(4, 'user_message', {
        content: 'now the docs',
        turnId: 't2',
        messageId: 'msg_p2',
      }),
      ev(5, 'subagent_delivered', {
        id: 'task-1',
        notice: delivered,
        turnId: 't2',
        replyId: 'msg_p',
        before: 'msg_p2',
      }),
      ev(6, 'chunk', {
        content: 'Writing the docs.',
        turnId: 't2',
        replyId: 'msg_p2',
      }),
      ev(7, 'done', { turnId: 't2', turnEnd: ended, replyId: 'msg_p2' }),
    ])
    const reread = read(
      [
        ...shippedRecord,
        item('notice', { text: delivered, replyId: 'msg_p' }),
        item('user', {
          text: 'now the docs',
          messageId: 'msg_p2',
          replyId: 'msg_p2',
        }),
        item('assistant', { text: 'Writing the docs.', replyId: 'msg_p2' }),
        item('turn_end', { turnEnd: ended, replyId: 'msg_p2' }),
      ],
      { lastSeq: 7 }
    )
    expect(ids(reread)).toEqual(['u:msg_p', 'a:msg_p', 'u:msg_p2', 'a:msg_p2'])
    expect(ids(live)).toEqual(ids(reread))
    expect(kinds(live)).toEqual(kinds(reread))
    expect(live.streaming).toBeNull()
  })

  it.each([
    [
      'a typed command',
      [
        ...shippedRecord,
        item('user', {
          text: '<command-input>/status</command-input>\n<command-stdout>Model: test</command-stdout>',
        }),
      ],
      'r_new',
    ],
    [
      'a prompt that drew nothing',
      [item('user', { text: 'ship it', messageId: 'msg_p', replyId: 'msg_p' })],
      'msg_p',
    ],
  ])(
    'draws a result delivered as a turn begins after %s above the prompt, as the history records it',
    (_, before, replyId) => {
      const delivered =
        '[Background subagent task-1 (Map routes) completed]\nThere are 21.\n(pass task-1 as task_id for follow-up work in the same context)'
      const live = apply(read(before, { lastSeq: 3 }), [
        ev(4, 'user_message', {
          content: 'now the docs',
          turnId: 't2',
          messageId: 'msg_p2',
        }),
        ev(5, 'subagent_delivered', {
          id: 'task-1',
          notice: delivered,
          turnId: 't2',
          replyId,
          before: 'msg_p2',
        }),
        ev(6, 'chunk', {
          content: 'Writing the docs.',
          turnId: 't2',
          replyId: 'msg_p2',
        }),
        ev(7, 'done', { turnId: 't2', turnEnd: ended, replyId: 'msg_p2' }),
      ])
      const reread = read(
        [
          ...before,
          item('notice', { text: delivered, replyId }),
          item('user', {
            text: 'now the docs',
            messageId: 'msg_p2',
            replyId: 'msg_p2',
          }),
          item('assistant', { text: 'Writing the docs.', replyId: 'msg_p2' }),
          item('turn_end', { turnEnd: ended, replyId: 'msg_p2' }),
        ],
        { lastSeq: 7 }
      )
      expect(ids(reread).slice(-3)).toEqual([
        `a:${replyId}`,
        'u:msg_p2',
        'a:msg_p2',
      ])
      expect(ids(live)).toEqual(ids(reread))
      expect(kinds(live)).toEqual(kinds(reread))
    }
  )

  it('draws a note leading off a scheduled run ahead of the run, as the history records it', () => {
    const scheduled = { taskId: 'nightly' }
    const live = apply(read(), [
      ev(1, 'user_message', {
        content: 'check the build',
        turnId: 't3',
        messageId: 'msg_s',
        scheduled,
      }),
      ev(2, 'user_note', {
        content: 'and the tests',
        turnId: 't3',
        messageId: 'msg_n',
        before: 'msg_s',
      }),
      ev(3, 'chunk', { content: 'All green.', turnId: 't3', replyId: 'msg_s' }),
      ev(4, 'done', { turnId: 't3', turnEnd: ended, replyId: 'msg_s' }),
    ])
    const reread = read(
      [
        item('user', {
          text: 'and the tests',
          messageId: 'msg_n',
          replyId: 'msg_n',
        }),
        item('user', {
          text: 'check the build',
          messageId: 'msg_s',
          replyId: 'msg_s',
          scheduled,
        }),
        item('assistant', { text: 'All green.', replyId: 'msg_s' }),
        item('turn_end', { turnEnd: ended, replyId: 'msg_s' }),
      ],
      { lastSeq: 4 }
    )
    expect(ids(reread)).toEqual(['u:msg_n', 'a:msg_s'])
    expect(ids(live)).toEqual(ids(reread))
    expect(kinds(live)).toEqual(kinds(reread))
  })

  it('goes on with the reply a turn no message started names, as a read of the history draws it', () => {
    const live = apply(read(), [
      ...shipped,
      ev(4, 'turn_start', { turnId: 't2' }),
      ev(5, 'chunk', { content: 'step two', turnId: 't2', replyId: 'msg_p' }),
      ev(6, 'done', { turnId: 't2', replyId: 'msg_p' }),
    ])
    const reread = read(
      [
        ...shippedRecord,
        item('assistant', { text: 'step two', replyId: 'msg_p' }),
        item('turn_end', { turnEnd: ended, replyId: 'msg_p' }),
      ],
      { lastSeq: 6 }
    )
    expect(ids(live)).toEqual(['u:msg_p', 'a:msg_p'])
    expect(ids(reread)).toEqual(ids(live))
    expect(
      live.messages[1]?.parts?.filter(p => p.kind === 'text').map(p => p.text)
    ).toEqual(['step one', 'step two'])
  })

  describe('a turn that goes on with the reply before it', () => {
    const opened = apply(read(), [
      ...shipped,
      ev(4, 'turn_start', { turnId: 't2' }),
    ])
    const shown = (state: TranscriptState) =>
      (state.streaming ?? state.messages.at(-1))?.parts?.map(p =>
        'text' in p ? `${p.kind}:${p.text}` : p.kind
      )

    it("takes back only its own words, leaving the reply before's answer", () => {
      const retried = (first: PwCodeStreamEvent) =>
        apply(opened, [
          first,
          ev(6, 'retract', { turnId: 't2', replyId: 'msg_p' }),
          ev(7, 'chunk', {
            content: 'step two',
            turnId: 't2',
            replyId: 'msg_p',
          }),
        ])
      expect(
        shown(
          retried(
            ev(5, 'reasoning', {
              content: 'hmm',
              turnId: 't2',
              replyId: 'msg_p',
            })
          )
        )
      ).toEqual(['text:step one', 'text:step two'])
      expect(
        shown(
          retried(
            ev(5, 'chunk', {
              content: 'step tw',
              turnId: 't2',
              replyId: 'msg_p',
            })
          )
        )
      ).toEqual(['text:step one', 'text:step two'])
    })

    it("files the session's notice under the reply before's answer, as the history records it", () => {
      const live = apply(opened, [
        ev(5, 'chunk', { content: 'step two', turnId: 't2', replyId: 'msg_p' }),
        ev(6, 'notice', {
          content: 'Goal: not yet',
          recorded: true,
          replyId: 'msg_p',
        }),
        ev(7, 'done', { turnId: 't2', replyId: 'msg_p' }),
      ])
      const reread = read(
        [
          ...shippedRecord.slice(0, 2),
          item('notice', { text: 'Goal: not yet', replyId: 'msg_p' }),
          item('assistant', { text: 'step two', replyId: 'msg_p' }),
        ],
        { lastSeq: 7 }
      )
      expect(shown(live)).toEqual([
        'text:step one',
        'notice:Goal: not yet',
        'text:step two',
      ])
      expect(shown(live)).toEqual(shown(reread))
    })
  })

  it("goes on with the reply before it though a line came between the turns, as a goal step's does", () => {
    const live = apply(read(), [
      ...shipped,
      ev(4, 'notice', {
        content: 'Goal: not yet',
        recorded: true,
        replyId: 'msg_p',
      }),
      ev(5, 'turn_start', { turnId: 't2' }),
      ev(6, 'chunk', { content: 'step two', turnId: 't2', replyId: 'msg_p' }),
      ev(7, 'done', { turnId: 't2', replyId: 'msg_p' }),
    ])
    const reread = read(
      [
        ...shippedRecord,
        item('notice', { text: 'Goal: not yet', replyId: 'msg_p' }),
        item('assistant', { text: 'step two', replyId: 'msg_p' }),
        item('turn_end', { turnEnd: ended, replyId: 'msg_p' }),
      ],
      { lastSeq: 7 }
    )
    expect(ids(live)).toEqual(['u:msg_p', 'a:msg_p'])
    expect(ids(reread)).toEqual(ids(live))
    expect(kinds(live)).toEqual(kinds(reread))
  })

  it("holds a subagent's request between turns in the reply it names, streaming nothing, and goes on with that reply when a turn wakes", () => {
    const asked = apply(read(), [
      ...shipped,
      ev(4, 'approval_request', { approval, replyId: 'msg_p' }),
    ])
    expect(asked.streaming).toBeNull()
    expect(asked.messages.at(-1)?.parts?.at(-1)).toMatchObject({
      kind: 'approval',
      id: 'ap1',
    })
    expect(pendingApprovals(asked).map(p => p.id)).toEqual(['ap1'])
    expect(liveSessionStatus('idle', asked)).toBe('awaiting_approval')
    expect(turnRunning(asked)).toBe(false)

    const answered = apply(asked, [
      ev(5, 'approval_resolved', { approvalId: 'ap1' }),
    ])
    // Answered, nothing here runs.
    expect(answered.streaming).toBeNull()
    expect(pendingApprovals(answered)).toEqual([])
    expect(liveSessionStatus('idle', answered)).toBe('idle')
    const live = apply(answered, [
      ev(6, 'turn_start', { turnId: 't2' }),
      ev(7, 'chunk', {
        content: 'the review is in',
        turnId: 't2',
        replyId: 'msg_p',
      }),
      ev(8, 'done', { turnId: 't2', replyId: 'msg_p' }),
    ])
    const reread = read(
      [
        ...shippedRecord,
        item('assistant', { text: 'the review is in', replyId: 'msg_p' }),
        item('turn_end', { turnEnd: ended, replyId: 'msg_p' }),
      ],
      { lastSeq: 8 }
    )
    expect(ids(live)).toEqual(['u:msg_p', 'a:msg_p'])
    expect(ids(reread)).toEqual(ids(live))
  })

  it("draws a subagent's request a read finds before the turn's first words in the reply they go on", () => {
    const opened = [
      ev(1, 'user_message', { content: 'map', turnId: 't1', messageId: 'm' }),
      ev(2, 'approval_request', { approval, replyId: 'm' }),
    ]
    const words = ev(3, 'chunk', { content: 'on it', turnId: 't1' })
    const live = apply(read(), [...opened, words])
    const reread = apply(
      read([item('user', { text: 'map', messageId: 'm', replyId: 'm' })], {
        status: 'awaiting_approval',
        turnId: 't1',
        lastSeq: 2,
        replyId: 'm',
        approvals: [approval],
      }),
      [words]
    )
    expect(ids(live)).toEqual(['u:m', 'a:m'])
    expect(ids(reread)).toEqual(ids(live))
  })

  it("still waits on a subagent's request between turns once a command run here is drawn below its reply", () => {
    const running = appendCommand(apply(read(), shipped), '/compact', 'cmd-1')
    const asked = apply(running, [
      ev(4, 'approval_request', { approval, replyId: 'msg_p' }),
    ])
    expect(asked.messages.map(m => m.id)).toEqual([
      'u:msg_p',
      'a:msg_p',
      'cmd-1',
    ])
    expect(pendingApprovals(asked).map(p => p.id)).toEqual(['ap1'])
    expect(liveSessionStatus('idle', asked)).toBe('awaiting_approval')
  })

  it('keeps what a turn that goes on with the reply writes and takes back apart from the words before it, read before it streams or as it does', () => {
    const woken = [
      ev(4, 'turn_start', { turnId: 't2' }),
      ev(5, 'chunk', { content: 'step', turnId: 't2' }),
      ev(6, 'chunk', { content: ' two', turnId: 't2' }),
      // A retried stream takes back only its own words.
      ev(7, 'retract', { turnId: 't2' }),
      ev(8, 'chunk', { content: 'step two', turnId: 't2' }),
    ]
    const running = {
      status: 'running' as const,
      turnId: 't2',
      replyId: 'msg_p',
    }
    const texts = (state: TranscriptState) =>
      (state.streaming?.parts ?? []).flatMap(p =>
        p.kind === 'text' ? [p.text] : []
      )
    const live = apply(read(), [...shipped, ...woken])
    expect(texts(live)).toEqual(['step one', 'step two'])
    const before = apply(
      read(shippedRecord, { ...running, lastSeq: 4 }),
      woken.slice(1)
    )
    expect(texts(before)).toEqual(texts(live))
    const streaming = item('assistant', {
      text: 'step',
      replyId: 'msg_p',
      turnId: 't2',
    })
    const during = apply(
      read([...shippedRecord, streaming], { ...running, lastSeq: 5 }),
      woken.slice(2)
    )
    expect(texts(during)).toEqual(texts(live))
    expect(ids(during)).toEqual(ids(live))
  })

  it("keeps a subagent's request waiting above a command run since in the reply its request named, read after read", () => {
    const status = item('user', {
      text: '<command-input>/status</command-input>\n<command-stdout>Model: test</command-stdout>',
      replyId: 'r_next',
    })
    const live = apply(read(shippedRecord, { lastSeq: 3 }), [
      ...shipped.slice(-1),
      ev(4, 'approval_request', { approval, replyId: 'msg_p' }),
    ])
    const detail = {
      status: 'awaiting_approval' as const,
      approvals: [approval],
      replyId: 'msg_p',
      lastSeq: 4,
    }
    const reread = read([...shippedRecord, status], detail)
    expect(ids(reread)).toEqual(['u:msg_p', 'a:msg_p', 'h-u-3'])
    expect(reread.messages[1]?.parts).toEqual(live.messages[1]?.parts)
    expect(ids(read([...shippedRecord, status], detail))).toEqual(ids(reread))
    expect(pendingApprovals(reread).map(p => p.id)).toEqual(['ap1'])
  })

  it("still waits on a subagent's request above a turn that ended since, live and read, with nothing running", () => {
    const asked = { ...approval, replyId: 'msg_p' }
    const live = apply(read(), [
      ...shipped,
      ev(4, 'approval_request', { approval: asked, replyId: 'msg_p' }),
      ev(5, 'user_message', {
        content: 'more',
        turnId: 't2',
        messageId: 'msg_q',
      }),
      ev(6, 'chunk', { content: 'done', turnId: 't2', replyId: 'msg_q' }),
      ev(7, 'done', { turnId: 't2', replyId: 'msg_q' }),
    ])
    const reread = read(
      [
        ...shippedRecord,
        item('user', { text: 'more', messageId: 'msg_q', replyId: 'msg_q' }),
        item('assistant', { text: 'done', replyId: 'msg_q' }),
        item('turn_end', { turnEnd: ended, replyId: 'msg_q' }),
      ],
      {
        status: 'awaiting_approval',
        approvals: [asked],
        replyId: 'msg_q',
        lastSeq: 7,
      }
    )
    for (const state of [live, reread]) {
      expect(ids(state)).toEqual(['u:msg_p', 'a:msg_p', 'u:msg_q', 'a:msg_q'])
      expect(state.streaming).toBeNull()
      expect(pendingApprovals(state).map(p => p.id)).toEqual(['ap1'])
      expect(liveSessionStatus('awaiting_approval', state)).toBe(
        'awaiting_approval'
      )
      const answered = apply(state, [
        ev(8, 'approval_resolved', { approvalId: 'ap1' }),
      ])
      expect(liveSessionStatus('awaiting_approval', answered)).toBe('idle')
    }
  })

  it("still waits on a subagent's request above the reply streaming or drawn last, read mid-turn or between turns", () => {
    const asked = { ...approval, replyId: 'msg_p' }
    const later = {
      ...approval,
      id: 'ap2',
      subagentId: 'task-2',
      replyId: 'msg_q',
    }
    const prompted = [
      ...shippedRecord,
      item('user', { text: 'more', messageId: 'msg_q', replyId: 'msg_q' }),
    ]
    const midTurn = read(
      [
        ...prompted,
        item('assistant', { text: 'Lo', replyId: 'msg_q', turnId: 't2' }),
      ],
      {
        status: 'awaiting_approval',
        turnId: 't2',
        turnStartedAt: '2026-12-02T10:00:00Z',
        approvals: [asked],
        replyId: 'msg_q',
        lastSeq: 6,
      }
    )
    expect(pendingApprovals(midTurn).map(p => p.id)).toEqual(['ap1'])
    expect(liveSessionStatus('awaiting_approval', midTurn)).toBe(
      'awaiting_approval'
    )
    const between = read(
      [
        ...prompted,
        item('assistant', { text: 'done', replyId: 'msg_q' }),
        item('turn_end', { turnEnd: ended, replyId: 'msg_q' }),
      ],
      {
        status: 'awaiting_approval',
        approvals: [asked, later],
        replyId: 'msg_q',
        lastSeq: 7,
      }
    )
    const answeredLater = apply(between, [
      ev(8, 'approval_resolved', { approvalId: 'ap2' }),
    ])
    expect(pendingApprovals(answeredLater).map(p => p.id)).toEqual(['ap1'])
    expect(liveSessionStatus('awaiting_approval', answeredLater)).toBe(
      'awaiting_approval'
    )
  })

  it("keeps a subagent's waiting request in the reply it was asked in when read as a later turn streams, and the turn's words whole", () => {
    const asked = { ...approval, replyId: 'msg_p' }
    const words = ev(7, 'chunk', { content: 'oking', turnId: 't2' })
    const texts = (state: TranscriptState) =>
      [...state.messages, ...(state.streaming ? [state.streaming] : [])].map(
        m => [
          m.id,
          ...(m.parts ?? []).map(p => ('text' in p ? p.text : p.kind)),
        ]
      )
    const prompted = apply(
      read(
        [
          ...shippedRecord,
          item('user', { text: 'more', messageId: 'msg_q', replyId: 'msg_q' }),
          item('assistant', { text: 'Lo', replyId: 'msg_q', turnId: 't2' }),
        ],
        {
          status: 'awaiting_approval',
          turnId: 't2',
          approvals: [asked],
          replyId: 'msg_q',
          lastSeq: 6,
        }
      ),
      [words]
    )
    expect(texts(prompted)).toEqual([
      ['u:msg_p'],
      ['a:msg_p', 'step one', 'approval'],
      ['u:msg_q'],
      ['a:msg_q', 'Looking'],
    ])
    // A wake goes on with the reply the request waits in: the words it streams go on below the request.
    const woken = apply(
      read(
        [
          ...shippedRecord,
          item('assistant', { text: 'Lo', replyId: 'msg_p', turnId: 't2' }),
        ],
        {
          status: 'awaiting_approval',
          turnId: 't2',
          approvals: [asked],
          replyId: 'msg_p',
          lastSeq: 6,
        }
      ),
      [words]
    )
    expect(texts(woken)).toEqual([
      ['u:msg_p'],
      ['a:msg_p', 'step one', 'approval', 'Looking'],
    ])
  })

  it("keeps a subagent's request asked after a typed command, before its reply drew anything, above a prompt sent since", () => {
    const status = item('user', {
      text: '<command-input>/status</command-input>\n<command-stdout>Model: test</command-stdout>',
      replyId: 'r_next',
    })
    const asked = { ...approval, replyId: 'r_next' }
    const live = apply(read([...shippedRecord, status], { lastSeq: 3 }), [
      ev(4, 'approval_request', { approval: asked, replyId: 'r_next' }),
      ev(5, 'user_message', {
        content: 'more',
        turnId: 't2',
        messageId: 'msg_q',
      }),
      ev(6, 'chunk', { content: 'Lo', turnId: 't2', replyId: 'msg_q' }),
    ])
    const reread = read(
      [
        ...shippedRecord,
        status,
        item('user', { text: 'more', messageId: 'msg_q', replyId: 'msg_q' }),
        item('assistant', { text: 'Lo', replyId: 'msg_q', turnId: 't2' }),
      ],
      {
        status: 'awaiting_approval',
        turnId: 't2',
        approvals: [asked],
        replyId: 'msg_q',
        lastSeq: 6,
      }
    )
    expect(ids(live)).toEqual([
      'u:msg_p',
      'a:msg_p',
      'h-u-3',
      'a:r_next',
      'u:msg_q',
      'a:msg_q',
    ])
    expect(ids(reread)).toEqual(ids(live))
    expect(kinds(reread)).toEqual(kinds(live))
  })

  it("keeps a subagent's request asked as a goal step began, before it drew anything, in the step's own reply when read", () => {
    const asked = { ...approval, replyId: 'goal_1' }
    const [shipIt, ...rest] = shippedRecord
    const record = [
      ...(shipIt ? [shipIt] : []),
      item('thinking', { text: 'plan', replyId: 'msg_p' }),
      ...rest,
    ]
    const live = apply(read(record, { lastSeq: 3 }), [
      ev(4, 'turn_start', { turnId: 't2' }),
      ev(5, 'approval_request', {
        approval: asked,
        turnId: 't2',
        replyId: 'goal_1',
      }),
    ])
    const reread = read(record, {
      status: 'awaiting_approval',
      turnId: 't2',
      approvals: [asked],
      replyId: 'goal_1',
      lastSeq: 5,
    })
    expect(ids(live)).toEqual(['u:msg_p', 'a:msg_p', 'a:goal_1'])
    expect(ids(reread)).toEqual(ids(live))
    expect(kinds(reread)).toEqual(kinds(live))
    // The step's words go on below the request, from the start of its reply.
    const words = [
      ev(6, 'chunk', { content: 'Lo', turnId: 't2' }),
      ev(7, 'retract', { turnId: 't2' }),
    ]
    expect(kinds(apply(reread, words))).toEqual(kinds(apply(live, words)))
  })

  it("draws a ! run below the reply a read takes for one streaming while a subagent's request waits", () => {
    const waiting = read(shippedRecord, {
      status: 'awaiting_approval',
      approvals: [{ ...approval, replyId: 'msg_p' }],
      replyId: 'msg_p',
      lastSeq: 3,
    })
    expect(waiting.streaming?.id).toBe('a:msg_p')
    const ran = appendShellRun(waiting, 'ls', 'a', 'run_1')
    expect(ids(ran)).toEqual(['u:msg_p', 'a:msg_p', 'a:run_1'])
    expect(
      ids(
        read([
          ...shippedRecord,
          item('user', { text: ranLs, replyId: 'run_1' }),
        ])
      )
    ).toEqual(ids(ran))
  })

  it("draws the line of a compaction a turn's first request forced in the reply it cut, above the turn's prompt, as a read does", () => {
    const compacting = (cut: string, lastSeq: number) => [
      ev(lastSeq + 1, 'user_message', {
        content: 'and the tests',
        turnId: 't2',
        messageId: 'msg_q',
      }),
      ev(lastSeq + 2, 'notice', {
        content: 'Compacted it',
        recorded: true,
        turnId: 't2',
        replyId: cut,
        before: 'msg_q',
      }),
      ev(lastSeq + 3, 'chunk', {
        content: 'Done.',
        turnId: 't2',
        replyId: 'msg_q',
      }),
    ]
    const recordedAfter = (cut: string) => [
      item('compaction', { text: '# Sum', replyId: cut }),
      item('user', {
        text: 'and the tests',
        messageId: 'msg_q',
        replyId: 'msg_q',
      }),
      item('assistant', { text: 'Done.', replyId: 'msg_q' }),
    ]
    const options = {
      compactionNotice: { command: 'Compacted', automatic: 'Compacted it' },
    }
    const parts = (state: TranscriptState) =>
      [...state.messages, ...(state.streaming ? [state.streaming] : [])].map(
        m => [m.id, m.parts?.map(p => ('text' in p ? p.text : p.kind))]
      )
    const status = item('user', {
      text: '<command-input>/model small</command-input>\n<command-stdout>Model: small</command-stdout>',
      replyId: 'r_next',
    })
    for (const [before, cut] of [
      [shippedRecord, 'msg_p'],
      [[...shippedRecord, status], 'r_next'],
    ] as const) {
      const lastSeq = 3
      const live = apply(
        initialTranscript(
          {
            status: 'idle',
            history: [...before],
            lastSeq,
            replyId: 'msg_p',
          },
          options
        ),
        compacting(cut, lastSeq)
      )
      const reread = initialTranscript(
        {
          status: 'running',
          turnId: 't2',
          history: [...before, ...recordedAfter(cut)],
          lastSeq: lastSeq + 3,
          replyId: 'msg_q',
        },
        options
      )
      expect(parts(live), cut).toEqual(parts(reread))
    }
  })

  it("opens the reply a subagent's request names after a typed command, and goes on with it when a turn wakes", () => {
    const goal = item('goal_view', { toolName: '/goal', text: 'Goal: ship' })
    const before = [...shippedRecord, goal]
    const live = apply(read(before, { lastSeq: 4 }), [
      ev(5, 'approval_request', { approval, replyId: 'r2' }),
      ev(6, 'approval_resolved', { approvalId: 'ap1' }),
      ev(7, 'turn_start', { turnId: 't2' }),
      ev(8, 'chunk', { content: 'step one', turnId: 't2', replyId: 'r2' }),
      ev(9, 'done', { turnId: 't2', replyId: 'r2' }),
    ])
    const reread = read(
      [
        ...before,
        item('assistant', { text: 'step one', replyId: 'r2' }),
        item('turn_end', { turnEnd: ended, replyId: 'r2' }),
      ],
      { lastSeq: 9 }
    )
    expect(ids(live)).toEqual(['u:msg_p', 'a:msg_p', 'h-u-3', 'a:r2'])
    expect(ids(reread)).toEqual(ids(live))
  })

  it('names a line drawn after a typed command by the reply it opens, as a read of the history does', () => {
    const goal = item('goal_view', { toolName: '/goal', text: 'Goal: ship' })
    const live = apply(read([goal], { lastSeq: 0 }), [
      ev(1, 'notice', {
        content: 'Goal: started',
        recorded: true,
        replyId: 'r1',
      }),
      ev(2, 'turn_start', { turnId: 't1' }),
      ev(3, 'chunk', { content: 'step one', turnId: 't1', replyId: 'r1' }),
      ev(4, 'done', { turnId: 't1', replyId: 'r1' }),
    ])
    const reread = read(
      [
        goal,
        item('notice', { text: 'Goal: started', replyId: 'r1' }),
        item('assistant', { text: 'step one', replyId: 'r1' }),
        item('turn_end', { turnEnd: ended, replyId: 'r1' }),
      ],
      { lastSeq: 4 }
    )
    expect(ids(live)).toEqual(['h-u-0', 'a:r1'])
    expect(ids(reread)).toEqual(ids(live))
    expect(kinds(live)).toEqual(kinds(reread))
  })

  it.each([
    ['a ! run', { text: ranLs, replyId: 'r_run' }],
    [
      'a recorded command',
      {
        text: '<command-input>/status</command-input>\n<command-stdout>Model: test</command-stdout>',
      },
    ],
  ])(
    'names the reply after %s another window ran, read before the reply starts, as a read after it does',
    (_, ran) => {
      const before: PwCodeHistoryItem[] = [...shippedRecord, item('user', ran)]
      const live = apply(read(before, { lastSeq: 4 }), [
        ev(5, 'turn_start', { turnId: 't2' }),
        ev(6, 'chunk', { content: 'one file', turnId: 't2', replyId: 'r_run' }),
        ev(7, 'done', { turnId: 't2', replyId: 'r_run' }),
      ])
      const reread = read(
        [
          ...before,
          item('assistant', { text: 'one file', replyId: 'r_run' }),
          item('turn_end', { turnEnd: ended, replyId: 'r_run' }),
        ],
        { lastSeq: 7 }
      )
      expect(ids(live).at(-1)).toBe('a:r_run')
      expect(ids(reread)).toEqual(ids(live))
      expect(kinds(live)).toEqual(kinds(reread))
    }
  )

  it.each([
    ['before', false],
    ['after', true],
  ])(
    'draws a ! run this page ran first in the reply the machine names, its answer coming %s the reply starts',
    (_, late) => {
      const turn = [
        ev(1, 'turn_start', { turnId: 't2' }),
        ev(2, 'chunk', { content: 'one file', turnId: 't2', replyId: 'r_run' }),
        ev(3, 'done', { turnId: 't2', replyId: 'r_run' }),
      ]
      const live = late
        ? appendShellRun(apply(read(), turn.slice(0, 2)), 'ls', 'a', 'r_run')
        : apply(appendShellRun(read(), 'ls', 'a', 'r_run'), turn.slice(0, 2))
      const done = apply(live, turn.slice(2))
      const reread = read(
        [
          item('user', { text: ranLs, replyId: 'r_run' }),
          item('assistant', { text: 'one file', replyId: 'r_run' }),
          item('turn_end', { turnEnd: ended, replyId: 'r_run' }),
        ],
        { lastSeq: 3 }
      )
      expect(ids(live)).toEqual(['a:r_run'])
      expect(ids(done)).toEqual(ids(reread))
      expect(kinds(done)).toEqual(kinds(reread))
      expect(done.messages[0]?.parts?.[0]).toMatchObject({ text: '! ls' })
    }
  )

  it('draws a ! run this page ran by its place when the machine names no reply for it', () => {
    const ran = appendShellRun(read(), 'ls', 'a')
    expect(ids(ran)).toEqual([expect.stringMatching(/^a-\d+$/)])
  })

  it('names a ! run by its reply when a newer daemon serves a history an older one wrote', () => {
    const goal = item('goal_view', { toolName: '/goal', text: 'Goal: ship' })
    const before: PwCodeHistoryItem[] = [
      goal,
      item('assistant', { text: 'step one' }),
      item('turn_end', { turnEnd: ended }),
    ]
    const live = apply(
      appendShellRun(read(before, { lastSeq: 3 }), 'ls', 'a', 'r_run'),
      [
        ev(4, 'turn_start', { turnId: 't2' }),
        ev(5, 'chunk', { content: 'one file', turnId: 't2', replyId: 'r_run' }),
        ev(6, 'done', { turnId: 't2', replyId: 'r_run' }),
      ]
    )
    const reread = read(
      [
        ...before,
        item('user', { text: ranLs, replyId: 'r_run' }),
        item('assistant', { text: 'one file', replyId: 'r_run' }),
        item('turn_end', { turnEnd: ended, replyId: 'r_run' }),
      ],
      { lastSeq: 6 }
    )
    expect(ids(live)).toEqual(['h-u-0', 'h-a-1', 'a:r_run'])
    expect(ids(reread)).toEqual(ids(live))
  })

  it('names the reply of a turn read while it runs by its place under an older daemon, as a read after it ends does', () => {
    const history: PwCodeHistoryItem[] = [
      item('user', { text: 'ship it' }),
      item('assistant', { text: 'shipped' }),
      item('turn_end', { turnEnd: ended }),
      item('goal_view', { toolName: '/goal', text: 'Goal: ship' }),
      item('assistant', { text: 'step one' }),
    ]
    const live = apply(
      read(history, { status: 'running', turnId: 't2', lastSeq: 5 }),
      [
        ev(6, 'chunk', { content: ' and two', turnId: 't2' }),
        ev(7, 'done', { turnId: 't2', turnEnd: ended }),
      ]
    )
    const reread = read([...history, item('turn_end', { turnEnd: ended })], {
      lastSeq: 7,
    })
    expect(ids(live).at(-1)).toBe('h-a-4')
    expect(ids(reread)).toEqual(ids(live))
  })

  it('names the reply of a turn that failed under an older daemon by its place, live, read again and read as a page', () => {
    const history: PwCodeHistoryItem[] = [
      item('user', { text: 'ship it' }),
      item('assistant', { text: 'shipped' }),
      item('turn_end', { turnEnd: ended }),
      item('goal_view', { toolName: '/goal', text: 'Goal: ship' }),
      item('assistant', { text: 'step one' }),
    ]
    const failed = item('error', { text: 'model unavailable', turnId: 't2' })
    const live = apply(
      read(history, { status: 'running', turnId: 't2', lastSeq: 5 }),
      [ev(6, 'error', { content: 'model unavailable', turnId: 't2' })]
    )
    const reread = read([...history, failed], { lastSeq: 6 })
    expect(ids(live).at(-1)).toBe('h-a-4')
    expect(ids(reread)).toEqual(ids(live))
    expect(
      reduceHistoryPage([...history, failed], {
        historyStart: 0,
      }).messages.map(m => m.id)
    ).toEqual(ids(reread))
  })

  it('names the reply a tail begins partway through by its items, as the turn that goes on with it does', () => {
    const tail = [item('notice', { text: 'Goal: paused', replyId: 'r_run' })]
    const live = apply(read(tail, { historyStart: 5, lastSeq: 9 }), [
      ev(10, 'turn_start', { turnId: 't2' }),
      ev(11, 'chunk', { content: 'one file', turnId: 't2', replyId: 'r_run' }),
      ev(12, 'done', { turnId: 't2', replyId: 'r_run' }),
    ])
    const reread = read(
      [
        ...tail,
        item('assistant', { text: 'one file', replyId: 'r_run' }),
        item('turn_end', { turnEnd: ended, replyId: 'r_run' }),
      ],
      { historyStart: 5, lastSeq: 12 }
    )
    expect(ids(live)).toEqual(['a:r_run'])
    expect(ids(reread)).toEqual(ids(live))
  })

  it('names the reply a tail goes on with from a ! run in the page above, and the half above apart', () => {
    const recordedRun: PwCodeHistoryItem[] = [
      ...shippedRecord,
      item('user', { text: ranLs, replyId: 'r_run' }),
      item('notice', { text: 'Goal: paused', replyId: 'r_run' }),
    ]
    const page = {
      start: 0,
      ...reduceHistoryPage(recordedRun.slice(0, 4), { historyStart: 0 }),
    }
    const end = (
      history: PwCodeHistoryItem[],
      lastSeq: number
    ): PwCodeSessionDetail => ({
      status: 'idle',
      history,
      historyStart: 4,
      lastSeq,
    })
    const live = apply(
      initialTranscript(end(recordedRun.slice(4), 9), {
        above: joinHistoryPages([page]),
      }),
      [
        ev(10, 'turn_start', { turnId: 't2' }),
        ev(11, 'chunk', {
          content: 'one file',
          turnId: 't2',
          replyId: 'r_run',
        }),
        ev(12, 'done', { turnId: 't2', replyId: 'r_run' }),
      ]
    )
    const reread = initialTranscript(
      end(
        [
          ...recordedRun.slice(4),
          item('assistant', { text: 'one file', replyId: 'r_run' }),
          item('turn_end', { turnEnd: ended, replyId: 'r_run' }),
        ],
        12
      ),
      { above: joinHistoryPages([page]) }
    )
    expect(ids(live)).toEqual(['u:msg_p', 'a:msg_p', 'a:r_run~', 'a:r_run'])
    expect(ids(reread)).toEqual(ids(live))
  })

  it("goes on with a ! run's reply another window ran when a subagent's request held the read open", () => {
    const before: PwCodeHistoryItem[] = [
      ...shippedRecord,
      item('user', { text: ranLs, replyId: 'r_run' }),
    ]
    const held = read(before, {
      status: 'awaiting_approval',
      approvals: [approval],
      lastSeq: 4,
    })
    const turn = [
      ev(6, 'turn_start', { turnId: 't2' }),
      ev(7, 'chunk', { content: 'one file', turnId: 't2', replyId: 'r_run' }),
      ev(8, 'done', { turnId: 't2', replyId: 'r_run' }),
    ]
    const reread = read(
      [
        ...before,
        item('assistant', { text: 'one file', replyId: 'r_run' }),
        item('turn_end', { turnEnd: ended, replyId: 'r_run' }),
      ],
      { lastSeq: 8 }
    )
    for (const live of [
      apply(held, turn),
      apply(held, [ev(5, 'approval_resolved', { approvalId: 'ap1' }), ...turn]),
    ]) {
      expect(ids(live).at(-1)).toBe('a:r_run')
      expect(ids(reread)).toEqual(ids(live))
    }
  })

  it('names the reply of a turn running after a typed command, read before it wrote anything, by its frames', () => {
    const goal = item('goal_view', { toolName: '/goal', text: 'Goal: ship' })
    const live = apply(
      read([goal], { status: 'running', turnId: 't1', lastSeq: 1 }),
      [
        ev(2, 'chunk', { content: 'step one', turnId: 't1', replyId: 'r1' }),
        ev(3, 'done', { turnId: 't1', replyId: 'r1' }),
      ]
    )
    const reread = read(
      [
        goal,
        item('assistant', { text: 'step one', replyId: 'r1' }),
        item('turn_end', { turnEnd: ended, replyId: 'r1' }),
      ],
      { lastSeq: 3 }
    )
    expect(ids(live)).toEqual(['h-u-0', 'a:r1'])
    expect(ids(reread)).toEqual(ids(live))
  })

  it('closes the reply before a typed /compact a reader draws no line for, as one that draws it does', () => {
    const history = [
      item('user', { text: 'ship it' }),
      item('assistant', { text: 'shipped' }),
      item('compaction', { toolName: '/compact', text: '# Summary' }),
      item('assistant', { text: 'after it' }),
    ]
    const replies = (messages: ChatMessage[]) =>
      messages.filter(m => m.role === 'assistant').map(m => m.id)
    expect(replies(historyToMessages(history))).toEqual(['h-a-1', 'h-a-3'])
    expect(
      replies(
        historyToMessages(history, {
          compactionNotice: { command: 'Compacted', automatic: 'Compacted' },
        })
      )
    ).toEqual(['h-a-1', 'h-a-3'])
  })

  it('names the replies of turns no message started after a typed command by their frames, live, read again and read while running', () => {
    const goal = item('goal_view', { toolName: '/goal', text: 'Goal: ship' })
    const live = apply(read([goal], { lastSeq: 0 }), [
      ev(1, 'turn_start', { turnId: 't1' }),
      ev(2, 'chunk', { content: 'step one', turnId: 't1', replyId: 'r1' }),
      ev(3, 'done', { turnId: 't1', replyId: 'r1' }),
      ev(4, 'turn_start', { turnId: 't2' }),
      ev(5, 'chunk', { content: 'step two', turnId: 't2', replyId: 'r1' }),
      ev(6, 'done', { turnId: 't2', replyId: 'r1' }),
    ])
    const stepOne = item('assistant', { text: 'step one', replyId: 'r1' })
    const reread = read(
      [
        goal,
        stepOne,
        item('turn_end', { turnEnd: ended, replyId: 'r1' }),
        item('assistant', { text: 'step two', replyId: 'r1' }),
        item('turn_end', { turnEnd: ended, replyId: 'r1' }),
      ],
      { lastSeq: 6 }
    )
    expect(ids(live)).toEqual(['h-u-0', 'a:r1'])
    expect(ids(reread)).toEqual(ids(live))
    const running = read([goal, stepOne], {
      status: 'running',
      turnId: 't1',
      lastSeq: 2,
    })
    expect(ids(running)).toEqual(['h-u-0', 'a:r1'])
    const end = read([stepOne], {
      status: 'running',
      turnId: 't1',
      historyStart: 1,
      lastSeq: 2,
    })
    expect(ids(end)).toEqual(['a:r1'])
  })

  it('moves the reply streaming above the reply a steered note opens, with the note between them, before the model speaks', () => {
    const live = apply(read(), [
      prompt,
      ...reply,
      note,
      ev(6, 'notice', {
        content: 'Context is 80% full',
        recorded: true,
        turnId: 't1',
        replyId: 'msg_n',
      }),
    ])
    expect(ids(live)).toEqual(named)
    expect(live.notes).toEqual([])
    expect(live.streaming?.parts).toEqual([
      { kind: 'notice', text: 'Context is 80% full' },
    ])
  })

  it('puts what a reply that has finished is handed in its row, wherever it sits, streaming nothing', () => {
    const recapped = apply(
      read(),
      [
        ...shipped,
        ev(4, 'user_message', {
          content: 'now the docs',
          turnId: 't2',
          messageId: 'msg_p2',
        }),
        ev(5, 'chunk', {
          content: 'Writing.',
          turnId: 't2',
          replyId: 'msg_p2',
        }),
        ev(6, 'recap', { content: 'Shipped.', replyId: 'msg_p' }),
        ev(7, 'notice', {
          content: 'Goal: met',
          recorded: true,
          replyId: 'msg_p',
        }),
      ],
      { recapNotice }
    )
    expect(recapped.streaming?.id).toBe('a:msg_p2')
    expect(recapped.streaming?.parts?.map(p => p.kind)).toEqual(['text'])
    expect(recapped.messages[1]).toMatchObject({
      id: 'a:msg_p',
      parts: [
        { kind: 'text', text: 'step one' },
        { kind: 'notice', text: 'Recap: Shipped.' },
        { kind: 'notice', text: 'Goal: met' },
      ],
    })
  })

  it('draws a scheduled run a read already holds once, when its echo comes after', () => {
    const scheduled = { taskId: 'nightly' }
    const announced = read(
      [
        item('user', {
          text: 'check the build',
          messageId: 'msg_s',
          replyId: 'msg_s',
          scheduled,
        }),
      ],
      { status: 'running', turnId: 't3', lastSeq: 2 }
    )
    const state = apply(announced, [
      ev(3, 'user_message', {
        content: 'check the build',
        turnId: 't3',
        messageId: 'msg_s',
        scheduled,
      }),
      ev(4, 'chunk', { content: 'All green.', turnId: 't3', replyId: 'msg_s' }),
    ])
    expect(ids(state)).toEqual(['a:msg_s'])
    expect(state.streaming?.parts?.map(p => p.kind)).toEqual(
      announced.streaming?.parts?.map(p => p.kind).concat('text')
    )
  })

  it('takes back its own copy of a message a read already holds, when the echo arrives', () => {
    const held = appendOwnMessage(
      read(recorded.slice(0, 1), {
        status: 'running',
        turnId: 't1',
        lastSeq: 1,
      }),
      'map the routes',
      'own-1'
    )
    let state = applyStreamEvent(
      held,
      { ...prompt, seq: 2 },
      { echoOf: 'own-1' }
    ).state
    state = apply(
      state,
      reply.map(e => ({ ...e, seq: e.seq + 1 }))
    )
    expect(ids(state)).toEqual(['u:msg_p', 'a:msg_p'])
  })

  it('gives every message a name of its own, whatever the daemon names twice', () => {
    const twice = read([...recorded, ...recorded], { lastSeq: 7 })
    expect(ids(twice).slice(0, 4)).toEqual(named)
    const replayed = apply(
      twice,
      streamed.map(e => ({ ...e, seq: e.seq + 100 }))
    )
    for (const state of [twice, replayed]) {
      const all = [...ids(state), ...pendingMessages(state).map(m => m.id)]
      expect(new Set(all).size).toBe(all.length)
    }
    // A frame naming a message the transcript holds draws it once.
    expect(replayed.messages.filter(m => m.role === 'user')).toHaveLength(4)
  })
})

describe('initialTranscript', () => {
  it('seeds the cursor from lastSeq and surfaces pending approvals', () => {
    const state = initialTranscript({
      status: 'awaiting_approval',
      history: [item('user', { text: 'rm it' })],
      approvals: [
        {
          id: 'ap1',
          kind: 'confirm',
          createdAt: '2026-09-09T00:00:00Z',
          command: 'rm -rf build',
        },
      ],
      lastSeq: 41,
    })
    expect(state.cursor).toBe(41)
    expect(state.streaming?.parts?.[0]).toMatchObject({
      kind: 'approval',
      id: 'ap1',
      approvalKind: 'confirm',
      command: 'rm -rf build',
    })
  })
})

describe('applyStreamEvent', () => {
  const empty: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 10,
    turnEnded: false,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }

  it('drops replayed frames at or below the cursor and advances on new ones', () => {
    const stale = applyStreamEvent(empty, ev(10, 'chunk', { content: 'old' }))
    expect(stale.state).toBe(empty)
    const fresh = applyStreamEvent(empty, ev(11, 'chunk', { content: 'new' }))
    expect(fresh.state.cursor).toBe(11)
    expect(fresh.state.streaming?.parts).toEqual([
      { kind: 'text', text: 'new' },
    ])
  })

  it('handles replay_truncated by type before any seq dedupe', () => {
    const { effects, state } = applyStreamEvent(
      empty,
      ev(10, 'replay_truncated')
    )
    expect(effects).toEqual([{ type: 'refetch' }])
    expect(state.cursor).toBe(10)
  })

  it('turns seq-0 notices into transient effects without touching the cursor', () => {
    const { effects, state } = applyStreamEvent(
      empty,
      ev(0, 'notice', { content: 'live elsewhere' })
    )
    expect(effects).toEqual([
      { type: 'notice', text: 'live elsewhere', warn: false },
    ])
    expect(state.cursor).toBe(10)
  })

  // A hook that rewrote a call's input sends its whole new arguments.
  it('pairs tool_update and tool_end with the newest running call of that name', () => {
    let state = empty
    for (const e of [
      ev(11, 'tool_start', { name: 'Bash', args: '{"c":"rm -rf /"}' }),
      ev(12, 'tool_start', { name: 'Read', args: '{}' }),
      ev(13, 'tool_update', { name: 'Bash', args: '{"c":"ls"}' }),
      ev(14, 'tool_end', { name: 'Read', result: 'text' }),
      ev(15, 'tool_end', { name: 'Bash', result: 'boom', isError: true }),
    ]) {
      state = applyStreamEvent(state, e).state
    }
    const [bash, read] = toolCalls(state)
    expect(bash).toMatchObject({
      id: '11',
      args: '{"c":"ls"}',
      status: 'error',
      result: 'boom',
    })
    expect(read).toMatchObject({ id: '12', status: 'ok', result: 'text' })
  })

  it('reads a failure the result reports in its text, as replay does', () => {
    let state = empty
    for (const e of [
      ev(11, 'tool_start', { name: 'Bash', args: '{"command":"false"}' }),
      ev(12, 'tool_end', { name: 'Bash', result: 'boom\nExit code: 1' }),
    ]) {
      state = applyStreamEvent(state, e).state
    }
    const [replayed] = historyToMessages([
      item('tool_call', { toolName: 'Bash', toolArgs: '{"command":"false"}' }),
      item('tool_result', { text: 'boom\nExit code: 1' }),
    ])
    expect(toolCalls(state)).toMatchObject([{ status: 'error' }])
    expect(replayed?.parts).toMatchObject([{ status: 'error' }])
  })

  it('ends the call a tool_end names when a batch of the same tool ends out of order', () => {
    let state = empty
    for (const e of [
      ev(11, 'tool_start', { name: 'Read', args: '{}', callId: 'c1' }),
      ev(12, 'tool_start', { name: 'Read', args: '{}', callId: 'c2' }),
      ev(13, 'tool_end', { name: 'Read', result: 'first', callId: 'c1' }),
      ev(14, 'tool_end', { name: 'Read', result: 'second', callId: 'c2' }),
    ]) {
      state = applyStreamEvent(state, e).state
    }
    expect(toolCalls(state)).toMatchObject([
      { id: 'c1', status: 'ok', result: 'first' },
      { id: 'c2', status: 'ok', result: 'second' },
    ])
  })

  it('puts a live decision on the call it names and skips one still under review', () => {
    const decision = (status: 'reviewing' | 'denied') => ({
      callId: 'c2',
      by: 'auto-reviewer' as const,
      status,
      at: '2026-10-19T12:00:00Z',
    })
    let state = empty
    for (const e of [
      ev(11, 'tool_start', { name: 'Bash', args: '{}', callId: 'c1' }),
      ev(12, 'tool_start', { name: 'Bash', args: '{}', callId: 'c2' }),
      ev(13, 'decision', { decision: decision('reviewing') }),
    ]) {
      state = applyStreamEvent(state, e).state
    }
    expect(toolCalls(state).some(p => 'decision' in p)).toBe(false)
    state = applyStreamEvent(
      state,
      ev(14, 'decision', { decision: decision('denied') })
    ).state
    const [first, second] = toolCalls(state)
    expect(first).not.toHaveProperty('decision')
    expect(second).toMatchObject({
      id: 'c2',
      decision: { status: 'denied', by: 'auto-reviewer' },
    })
  })

  it('moves the streaming message into history on done', () => {
    let state = applyStreamEvent(
      empty,
      ev(11, 'tool_start', { name: 'Bash', args: '{}' })
    ).state
    const { state: done, effects } = applyStreamEvent(state, ev(12, 'done'))
    expect(done.streaming).toBeNull()
    expect(done.messages).toHaveLength(1)
    expect(done.messages[0]?.parts?.[0]).toMatchObject({
      status: 'error',
      result: 'interrupted',
    })
    expect(effects).toEqual([])
  })

  it('ends a stopped turn with the interrupted notice rather than an error', () => {
    for (const closing of [
      ev(12, 'error', {
        content: 'stream error: context canceled',
        interrupted: true,
      }),
      // Daemons before the flag send only the cancelled context's text.
      ev(12, 'error', {
        content: 'stream error after partial output: context canceled',
      }),
    ]) {
      const running = applyStreamEvent(
        empty,
        ev(11, 'chunk', { content: 'un' })
      ).state
      const { state } = applyStreamEvent(running, closing)
      expect(state.streaming).toBeNull()
      expect(state.messages[0]?.parts?.at(-1)).toEqual({
        kind: 'notice',
        text: 'Request interrupted by the user.',
      })
    }
    const failed = applyStreamEvent(
      applyStreamEvent(empty, ev(11, 'chunk', { content: 'un' })).state,
      ev(12, 'error', { content: 'model unavailable' })
    ).state
    expect(failed.messages[0]?.parts?.at(-1)).toEqual({
      kind: 'error',
      text: 'model unavailable',
    })
  })

  it('does not repeat an interruption a snapshot recorded before its closing frame', () => {
    for (const status of ['running', 'idle'] as const) {
      const seeded = initialTranscript({
        status,
        lastSeq: 11,
        turnId: 'second',
        history: [
          item('user', { text: 'help me choose' }),
          item('tool_call', {
            toolName: 'AskUserQuestion',
            toolArgs: '{"questions":[{"question":"Which option?"}]}',
          }),
          item('tool_result', { text: 'The user answered: option one.' }),
          item('assistant', {
            text: '[Request interrupted by the user.]',
            turnId: 'first',
          }),
          item('turn_end'),
        ],
      })
      const { state } = applyStreamEvent(
        seeded,
        ev(12, 'error', {
          content: 'context canceled',
          interrupted: true,
          turnId: 'first',
        })
      )
      expect(state.streaming).toBeNull()
      expect(state.turnEnded).toBe(true)
      expect(state.messages).toHaveLength(2)
      expect(state.messages[1]?.parts).toEqual([
        expect.objectContaining({ kind: 'approval', resolved: true }),
        { kind: 'notice', text: 'Request interrupted by the user.' },
      ])

      const nextTurn = applyStreamEvent(
        state,
        ev(13, 'user_message', { content: 'another request', turnId: 'second' })
      ).state
      const stoppedAgain = applyStreamEvent(
        nextTurn,
        ev(14, 'error', {
          content: 'context canceled',
          interrupted: true,
          turnId: 'second',
        })
      ).state
      expect(stoppedAgain.messages).toHaveLength(4)
      expect(stoppedAgain.messages[3]?.parts).toEqual([
        { kind: 'notice', text: 'Request interrupted by the user.' },
      ])
    }
  })

  it('does not repeat a saved failure when its closing frame follows the snapshot', () => {
    const text = "You've hit your limit"
    for (const status of ['running', 'idle'] as const) {
      const seeded = initialTranscript({
        status,
        lastSeq: 11,
        turnId: 'second',
        history: [
          item('user', { text: 'continue the task' }),
          item('error', { text, turnId: 'first' }),
          item('turn_end'),
        ],
      })
      const { state } = applyStreamEvent(
        seeded,
        ev(12, 'error', { content: text, turnId: 'first' })
      )
      expect(state.streaming).toBeNull()
      expect(state.turnEnded).toBe(true)
      expect(state.messages).toHaveLength(2)
      expect(state.messages[1]?.parts).toEqual([{ kind: 'error', text }])

      const nextTurn = applyStreamEvent(
        state,
        ev(13, 'user_message', { content: 'try again', turnId: 'second' })
      ).state
      const failedAgain = applyStreamEvent(
        nextTurn,
        ev(14, 'error', { content: text, turnId: 'second' })
      ).state
      expect(failedAgain.messages).toHaveLength(4)
      expect(failedAgain.messages[3]?.parts).toEqual([{ kind: 'error', text }])
    }
  })

  it.each([false, true])(
    'keeps identical live failures from distinct turns without a user-message echo (interrupted: %s)',
    interrupted => {
      for (const withTurnIds of [false, true]) {
        const content = interrupted
          ? 'context canceled'
          : 'paste no longer exists'
        const first = applyStreamEvent(
          empty,
          ev(11, 'error', {
            content,
            interrupted,
            ...(withTurnIds ? { turnId: 'first' } : {}),
          })
        ).state
        const second = applyStreamEvent(
          first,
          ev(12, 'error', {
            content,
            interrupted,
            ...(withTurnIds ? { turnId: 'second' } : {}),
          })
        ).state
        expect(second.messages).toHaveLength(2)
        expect(second.messages[1]?.parts).toEqual(first.messages[0]?.parts)
        expect(second.streaming).toBeNull()
      }
    }
  )

  it.each(
    (['running', 'idle'] as const).flatMap(status =>
      [undefined, 'old-turn'].flatMap(sourceTurnId =>
        [undefined, 'new-turn'].flatMap(eventTurnId =>
          [false, true].map(interrupted => ({
            status,
            sourceTurnId,
            eventTurnId,
            interrupted,
          }))
        )
      )
    )
  )(
    'keeps a distinct promptless failure after a $status snapshot (source: $sourceTurnId, event: $eventTurnId, interrupted: $interrupted)',
    ({ status, sourceTurnId, eventTurnId, interrupted }) => {
      const content = interrupted ? 'context canceled' : 'model unavailable'
      const seeded = initialTranscript({
        status,
        lastSeq: 11,
        turnId: 'new-turn',
        history: [
          item('user', { text: 'continue' }),
          interrupted
            ? item('assistant', {
                text: '[Request interrupted by the user.]',
                ...(sourceTurnId ? { turnId: sourceTurnId } : {}),
              })
            : item('error', {
                text: content,
                ...(sourceTurnId ? { turnId: sourceTurnId } : {}),
              }),
          item('turn_end'),
        ],
      })
      const failed = applyStreamEvent(
        seeded,
        ev(12, 'error', {
          content,
          interrupted,
          ...(eventTurnId ? { turnId: eventTurnId } : {}),
        })
      ).state
      const terminal = interrupted
        ? { kind: 'notice', text: 'Request interrupted by the user.' }
        : { kind: 'error', text: content }
      expect(failed.messages.flatMap(m => m.parts ?? [])).toEqual([
        terminal,
        terminal,
      ])
      expect(failed.streaming).toBeNull()
    }
  )

  it('consumes a snapshot terminal match before another turn fails identically', () => {
    for (const status of ['running', 'idle'] as const) {
      for (const interrupted of [false, true]) {
        const content = interrupted ? 'context canceled' : 'model unavailable'
        const seeded = initialTranscript({
          status,
          lastSeq: 11,
          turnId: 'first',
          history: [
            item('user', { text: 'continue' }),
            interrupted
              ? item('assistant', {
                  text: '[Request interrupted by the user.]',
                  turnId: 'first',
                })
              : item('error', { text: content, turnId: 'first' }),
            item('turn_end'),
          ],
        })
        const stateUpdate = applyStreamEvent(
          seeded,
          ev(12, 'state', { state: { model: 'model' } })
        ).state
        const closed = applyStreamEvent(
          stateUpdate,
          ev(13, 'error', { content, interrupted, turnId: 'first' })
        ).state
        expect(closed.messages).toHaveLength(2)
        const failedAgain = applyStreamEvent(
          closed,
          ev(14, 'error', { content, interrupted, turnId: 'second' })
        ).state
        expect(failedAgain.messages).toHaveLength(3)
        expect(failedAgain.messages[2]?.parts).toEqual(
          closed.messages[1]?.parts
        )
        expect(failedAgain.streaming).toBeNull()
      }
    }
  })

  it('consumes snapshot terminal eligibility when a hidden tool starts a new turn', () => {
    for (const status of ['running', 'idle'] as const) {
      const content = 'model unavailable'
      const seeded = initialTranscript({
        status,
        lastSeq: 11,
        turnId: 'second',
        history: [item('error', { text: content, turnId: 'first' })],
      })
      const started = applyStreamEvent(
        seeded,
        ev(12, 'tool_start', {
          name: 'TodoWrite',
          args: '{}',
          turnId: 'second',
        })
      ).state
      const failed = applyStreamEvent(
        started,
        ev(13, 'error', { content, turnId: 'second' })
      ).state
      expect(failed.messages.flatMap(m => m.parts ?? [])).toEqual([
        { kind: 'error', text: content },
        { kind: 'error', text: content },
      ])
    }
  })

  it("echoes another window's message before its turn and re-targets on cleared", () => {
    const { state } = applyStreamEvent(
      empty,
      ev(11, 'user_message', { content: 'from the tui' })
    )
    expect(state.messages).toEqual([
      expect.objectContaining({ role: 'user', content: 'from the tui' }),
    ])
    const { effects } = applyStreamEvent(
      state,
      ev(12, 'cleared', { newId: '20260909-130000-bbbb' })
    )
    expect(effects).toEqual([
      { type: 'cleared', newId: '20260909-130000-bbbb' },
    ])
  })

  it('resolves approvals wherever they live', () => {
    let state = applyStreamEvent(
      empty,
      ev(11, 'approval_request', {
        approval: {
          id: 'ap1',
          kind: 'ask',
          createdAt: '2026-09-09T00:00:00Z',
          questions: [{ question: 'which?', options: [{ label: 'a' }] }],
        },
      })
    ).state
    state = applyStreamEvent(
      state,
      ev(12, 'approval_resolved', { approvalId: 'ap1' })
    ).state
    expect(state.streaming?.parts?.[0]).toMatchObject({
      kind: 'approval',
      approvalKind: 'ask',
      resolved: true,
    })
  })

  it('leaves nothing running once a subagent’s approval after the turn is answered', () => {
    let state = applyStreamEvent(
      { ...empty, turnEnded: true },
      ev(11, 'approval_request', {
        approval: {
          id: 'ap1',
          kind: 'confirm',
          createdAt: '2026-09-09T00:00:00Z',
          agent: 'Check the build',
          subagentId: 'task-1',
        },
      })
    ).state
    expect(turnRunning(state)).toBe(true)
    state = applyStreamEvent(
      state,
      ev(12, 'approval_resolved', { approvalId: 'ap1' })
    ).state
    expect(turnRunning(state)).toBe(false)
    expect(state.messages.at(-1)?.parts?.[0]).toMatchObject({
      kind: 'approval',
      resolved: true,
    })
  })

  it('settles an ask card with its recorded answers, wherever they were given', () => {
    let state = applyStreamEvent(
      empty,
      ev(11, 'approval_request', {
        approval: {
          id: 'ap1',
          kind: 'ask',
          createdAt: '2026-09-09T00:00:00Z',
          callId: 'c1',
          questions: [{ question: 'Ship it?' }, { question: 'When?' }],
        },
      })
    ).state
    state = applyStreamEvent(
      state,
      ev(12, 'decision', {
        decision: {
          callId: 'c1',
          by: 'user',
          status: 'approved',
          at: '2026-09-09T00:00:01Z',
          answers: [
            { question: 'Ship it?', picked: ['Yes'] },
            { question: 'When?' },
          ],
        },
      })
    ).state
    expect(state.streaming?.parts?.[0]).toMatchObject({
      resolved: true,
      answers: [{ picked: ['Yes'] }, {}],
    })
  })

  it('appends streamed reasoning and text into single parts', () => {
    let state = empty
    for (const e of [
      ev(11, 'reasoning', { content: 'thi' }),
      ev(12, 'reasoning', { content: 'nk' }),
      ev(13, 'chunk', { content: 'he' }),
      ev(14, 'chunk', { content: 'llo' }),
    ]) {
      state = applyStreamEvent(state, e).state
    }
    expect(state.streaming?.parts).toMatchObject([
      { kind: 'reasoning', text: 'think' },
      { kind: 'text', text: 'hello' },
    ])
  })

  it('times a thought from when its step began until the reply starts, as the terminal does', () => {
    let time = ''
    const now = () => `2026-11-11T${time}.000Z`
    let state = empty
    const at = (t: string, e: PwCodeStreamEvent) => {
      time = t
      state = applyStreamEvent(state, e, { now }).state
    }
    at('12:00:00', ev(11, 'user_message', { content: 'go' }))
    at('12:00:02', ev(12, 'reasoning', { content: 'plan' }))
    at('12:00:05', ev(13, 'reasoning', { content: ' more' }))
    at('12:00:07', ev(14, 'chunk', { content: 'done' }))
    // The step opened at the message, before the first thinking token arrived.
    expect(state.streaming?.parts?.[0]).toMatchObject({
      kind: 'reasoning',
      durationMs: 7000,
    })
  })

  it('times a thought the page opened partway through from when it began', () => {
    let time = '12:03:00'
    const now = () => `2026-11-11T${time}.000Z`
    let state = initialTranscript(
      {
        status: 'running',
        turnId: 't1',
        lastSeq: 10,
        history: [
          item('user', { text: 'go' }),
          item('thinking', { text: 'plan', durationMs: 180_000 }),
        ],
      },
      { now }
    )
    const at = (t: string, e: PwCodeStreamEvent) => {
      time = t
      state = applyStreamEvent(state, e, { now }).state
    }
    at('12:03:00', ev(11, 'reasoning', { content: ' more' }))
    at('12:03:05', ev(12, 'tool_start', { name: 'Bash', args: '{}' }))
    expect(state.streaming?.parts?.[0]).toMatchObject({
      kind: 'reasoning',
      text: 'plan more',
      durationMs: 185_000,
    })
  })

  // The response restreams from the start, so its text and thinking go; the
  // tool the turn already ran is not part of what is being replayed.
  it('retracts the in-flight text and thinking but keeps earlier tool calls', () => {
    let state = empty
    for (const e of [
      ev(11, 'tool_start', { name: 'Bash', args: '{}' }),
      ev(12, 'tool_end', { name: 'Bash', result: 'ok' }),
      ev(13, 'reasoning', { content: 'think' }),
      ev(14, 'chunk', { content: 'hello' }),
      ev(15, 'retract'),
    ]) {
      state = applyStreamEvent(state, e).state
    }
    expect(state.streaming?.parts).toHaveLength(1)
    expect(state.streaming?.parts?.[0]).toMatchObject({ kind: 'tool_call' })
  })

  // Retracting whatever is last would delete the tool card instead.
  it('leaves a tool call alone when nothing was streamed after it', () => {
    let state = empty
    for (const e of [
      ev(11, 'tool_start', { name: 'Bash', args: '{}' }),
      ev(12, 'retract'),
    ]) {
      state = applyStreamEvent(state, e).state
    }
    expect(state.streaming?.parts).toHaveLength(1)
  })

  // The echo can arrive before the response that names the turn.
  it('drops our own message echo matched by text when the turn id is not known yet', () => {
    const sent = appendOwnMessage(empty, 'run the tests')
    const after = applyStreamEvent(
      sent,
      ev(11, 'user_message', { content: 'run the tests', turnId: 't-9' }),
      { ownTexts: new Set(['run the tests']) }
    ).state
    expect(after.messages).toHaveLength(1)
  })
})

describe('pastes', () => {
  const empty: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 10,
    turnEnded: false,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }
  const file = {
    placeholder: '[Pasted text #1 +900 lines]',
    id: 1,
    lines: 900,
    bytes: 90_000,
  }

  it('keeps the pastes a history item names', () => {
    const [message] = historyToMessages([
      item('user', { text: `read ${file.placeholder}`, pastes: [file] }),
    ])
    expect(message).toMatchObject({
      content: `read ${file.placeholder}`,
      pastes: [file],
    })
  })

  // The composer showed a card, but the daemon had a bigger window by the
  // time the turn ran and sent the paste inline.
  it("takes the echo's word on how our own paste was sent", () => {
    const text = `read ${file.placeholder}`
    const sent = appendOwnMessage(empty, text, 'own-1', [file])
    const inline = { ...file, inline: true, text: 'the paste' }
    const after = applyStreamEvent(
      sent,
      ev(11, 'user_message', {
        content: text,
        turnId: 't-1',
        pastes: [inline],
      }),
      { ownTurnIds: new Set(['t-1']) }
    ).state
    expect(after.messages).toHaveLength(1)
    expect(after.messages[0]?.pastes).toEqual([inline])
  })

  // The daemon found no saved paste for the placeholder, so the model read it
  // as text; the message must not keep showing a card for it.
  it('drops our own paste when the echo names none', () => {
    const text = `read ${file.placeholder}`
    const sent = appendOwnMessage(empty, text, 'own-1', [file])
    const after = applyStreamEvent(
      sent,
      ev(11, 'user_message', { content: text, turnId: 't-1' }),
      { ownTurnIds: new Set(['t-1']) }
    ).state
    expect(after.messages).toHaveLength(1)
    expect(after.messages[0]?.pastes ?? null).toBeNull()
  })

  it('shows the pastes of a message another window sent', () => {
    const after = applyStreamEvent(
      empty,
      ev(11, 'user_message', { content: file.placeholder, pastes: [file] })
    ).state
    expect(after.messages[0]?.pastes).toEqual([file])
  })

  it("takes the note's word on how a paste steered into the turn was sent", () => {
    const text = `also ${file.placeholder}`
    const inline = { ...file, inline: true, text: 'the paste' }
    let state = applyStreamEvent(
      empty,
      ev(11, 'chunk', { content: 'working' })
    ).state
    state = appendSteeredMessage(state, text, 'own-1', [file])
    state = applyStreamEvent(
      state,
      ev(12, 'user_note', { content: text, pastes: [inline] }),
      { echoOf: 'own-1' }
    ).state
    expect(state.notes).toMatchObject([{ id: 'own-1', pastes: [inline] }])
  })

  it('shows the pastes of a note another window steered in', () => {
    const working = applyStreamEvent(
      empty,
      ev(11, 'chunk', { content: 'working' })
    ).state
    const after = applyStreamEvent(
      working,
      ev(12, 'user_note', { content: file.placeholder, pastes: [file] })
    ).state
    expect(after.notes[0]?.pastes).toEqual([file])
  })
})

describe('images', () => {
  const empty: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 10,
    turnEnded: false,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }
  const image = { mime: 'image/png', data: 'iVBORw0KGgo=' }
  const preview = 'data:image/png;base64,iVBORw0KGgo='
  const shown = {
    id: preview,
    previewUrl: preview,
    contentType: 'image/png',
    size: 8,
  }

  it('shows the images a history item carried', () => {
    const [message] = historyToMessages([
      item('user', { text: 'look at [Image #1]', images: [image] }),
    ])
    expect(message?.attachments).toMatchObject([shown])
  })

  it('shows the images of a message another window sent', () => {
    const after = applyStreamEvent(
      empty,
      ev(11, 'user_message', { content: '[Image #1]', images: [image] })
    ).state
    expect(after.messages[0]?.attachments).toMatchObject([shown])
  })

  it('adds the images to our own message when its echo arrives', () => {
    const text = 'this one [Image #1]'
    const sent = appendOwnMessage(empty, text, 'own-1')
    const after = applyStreamEvent(
      sent,
      ev(11, 'user_message', { content: text, turnId: 't-1', images: [image] }),
      { ownTurnIds: new Set(['t-1']) }
    ).state
    expect(after.messages).toHaveLength(1)
    expect(after.messages[0]?.attachments).toMatchObject([shown])
  })

  it('shows the images of a note steered into the turn', () => {
    const working = applyStreamEvent(
      empty,
      ev(11, 'chunk', { content: 'working' })
    ).state
    const after = applyStreamEvent(
      working,
      ev(12, 'user_note', { content: '[Image #1]', images: [image] })
    ).state
    expect(after.notes[0]?.attachments).toMatchObject([shown])
  })

  it('adds the images to our own steered note when it is handed over', () => {
    const text = 'also [Image #1]'
    let state = applyStreamEvent(
      empty,
      ev(11, 'chunk', { content: 'working' })
    ).state
    state = appendSteeredMessage(state, text, 'own-1')
    state = applyStreamEvent(
      state,
      ev(12, 'user_note', { content: text, images: [image] }),
      { echoOf: 'own-1' }
    ).state
    expect(state.notes).toMatchObject([{ id: 'own-1', attachments: [shown] }])
  })

  it('leaves out an image whose type is not an image', () => {
    const [message] = historyToMessages([
      item('user', {
        text: '[Image #1] [Image #2]',
        images: [{ mime: 'application/octet-stream', data: 'AAAA' }, image],
      }),
    ])
    expect(message?.attachments).toMatchObject([shown])
    expect(message?.attachments).toHaveLength(1)
  })

  describe('at full size', () => {
    const digest = 'ab'.repeat(32)
    const original = { originalMime: 'image/webp', originalSize: 2_400_000 }
    const first = { ...image, ...original, ref: `${digest}-0` }
    const second = { ...image, ...original, ref: `${digest}-1` }
    const imageUrl = (ref: string) =>
      `/api/code/machines/m/sessions/s/images/${ref}`
    const full = (ref: string) => ({
      ...shown,
      id: imageUrl(ref),
      contentType: 'image/webp',
      size: 2_400_000,
    })

    it('loads a preview left to its ref from the ref, and leaves out one with nothing to show it', () => {
      const left = { ...first, data: '' }
      const state = initialTranscript(
        {
          status: 'idle',
          history: [
            item('user', {
              text: '[Image #1] [Image #2] [Image #3]',
              images: [left, second, { mime: 'image/png', data: '' }],
            }),
          ],
        },
        { imageUrl }
      )
      expect(state.messages[0]?.attachments).toEqual([
        {
          ...full(first.ref),
          previewUrl: `${imageUrl(first.ref)}?preview=true`,
          filename: '',
          uploadedAt: '',
        },
        { ...full(second.ref), filename: '', uploadedAt: '' },
      ])
    })

    it("says how large a preview is, for one left to its ref and one that isn't", () => {
      const sized = { ...first, data: '', width: 1024, height: 640 }
      const state = initialTranscript(
        {
          status: 'idle',
          history: [
            item('user', {
              text: '[Image #1] [Image #2] [Image #3]',
              images: [sized, { ...second, width: 300, height: 900 }, first],
            }),
          ],
        },
        { imageUrl }
      )
      expect(
        state.messages[0]?.attachments?.map(a => [
          a.previewWidth,
          a.previewHeight,
        ])
      ).toEqual([
        [1024, 640],
        [300, 900],
        [undefined, undefined],
      ])
    })

    it('opens each image from the original its ref names, keeping the preview as its thumbnail', () => {
      const state = initialTranscript(
        {
          status: 'idle',
          history: [item('user', { text: 'twice', images: [first, second] })],
        },
        { imageUrl }
      )
      expect(state.messages[0]?.attachments).toEqual([
        { ...full(first.ref), filename: '', uploadedAt: '' },
        { ...full(second.ref), filename: '', uploadedAt: '' },
      ])
    })

    it('opens the images of messages and notes from the feed at full size', () => {
      let state = applyStreamEvent(
        empty,
        ev(11, 'user_message', { content: '[Image #1]', images: [first] }),
        { imageUrl }
      ).state
      expect(state.messages[0]?.attachments).toMatchObject([full(first.ref)])
      state = appendSteeredMessage(state, 'also [Image #1]', 'own-1')
      state = applyStreamEvent(
        state,
        ev(12, 'user_note', { content: 'also [Image #1]', images: [second] }),
        { echoOf: 'own-1', imageUrl }
      ).state
      expect(state.notes).toMatchObject([
        { id: 'own-1', attachments: [full(second.ref)] },
      ])
    })

    // The feed leaves a tool's previews to their refs for a host that loads them by URL.
    it('draws an image a tool read from its ref when the feed sent no preview, holding its place', () => {
      const started = applyStreamEvent(
        empty,
        ev(11, 'user_message', { content: 'look', turnId: 't1' }),
        { imageUrl }
      ).state
      const state = applyStreamEvent(
        started,
        ev(12, 'images', {
          turnId: 't1',
          images: [{ ...first, data: '', width: 640, height: 400 }],
        }),
        { imageUrl }
      ).state
      expect(state.streaming?.parts).toMatchObject([
        {
          kind: 'image',
          images: [
            {
              ...full(first.ref),
              previewUrl: `${imageUrl(first.ref)}?preview=true`,
              previewWidth: 640,
              previewHeight: 400,
            },
          ],
        },
      ])
    })

    it('opens an image from its preview when nothing serves its original', () => {
      const [message] = historyToMessages([
        item('user', { text: '[Image #1] [Image #2]', images: [first, image] }),
      ])
      expect(message?.attachments).toMatchObject([shown, shown])
      const [served] = historyToMessages(
        [
          item('user', {
            text: '[Image #1] [Image #2]',
            images: [first, image],
          }),
        ],
        { imageUrl }
      )
      expect(served?.attachments).toMatchObject([full(first.ref), shown])
    })
  })
})

describe('live turn seeding', () => {
  type Detail = Parameters<typeof initialTranscript>[0]
  const runningDetail = (
    history: PwCodeHistoryItem[],
    status: Detail['status'] = 'running'
  ): Detail => ({
    status,
    history,
    lastSeq: 10,
    ...(status === 'running' ? { turnId: 't0' } : {}),
  })

  it('continues an in-flight turn so its tool_end completes the open call', () => {
    const state = initialTranscript(
      runningDetail([
        item('user', { text: 'build it' }),
        item('tool_call', { toolName: 'Bash', toolArgs: '{"command":"make"}' }),
      ])
    )
    // The open call must be on the streaming message, not stranded in history.
    expect(state.messages).toHaveLength(1)
    expect(state.streaming?.parts?.[0]).toMatchObject({
      kind: 'tool_call',
      status: 'running',
    })

    const after = applyStreamEvent(
      state,
      ev(11, 'tool_end', { name: 'Bash', result: 'ok' })
    ).state
    expect(after.streaming?.parts?.[0]).toMatchObject({
      status: 'ok',
      result: 'ok',
    })
  })

  it('ends the in-flight call a live tool_end names among calls history drew', () => {
    const state = initialTranscript(
      runningDetail([
        item('user', { text: 'read both' }),
        item('tool_call', { toolName: 'Read', toolArgs: '{}', callId: 'c1' }),
        item('tool_call', { toolName: 'Read', toolArgs: '{}', callId: 'c2' }),
      ])
    )
    const after = applyStreamEvent(
      state,
      ev(11, 'tool_end', { name: 'Read', result: 'first', callId: 'c1' })
    ).state
    expect(toolCalls(after)).toMatchObject([
      { id: 'c1', status: 'ok', result: 'first' },
      { id: 'c2', status: 'running' },
    ])
  })

  it('reports the fetched status until a turn is seen to end', () => {
    // A turn that has produced no output yet seeds no streaming message.
    const midTurn = initialTranscript(
      runningDetail([item('user', { text: 'go' })])
    )
    expect(midTurn.streaming).toBeNull()
    expect(liveSessionStatus('running', midTurn)).toBe('running')

    const streaming = applyStreamEvent(
      midTurn,
      ev(11, 'chunk', { content: 'hi' })
    ).state
    expect(liveSessionStatus('running', streaming)).toBe('running')

    const done = applyStreamEvent(streaming, ev(12, 'done')).state
    expect(liveSessionStatus('running', done)).toBe('idle')

    // Another window starting a turn is not the session going idle.
    const reopened = applyStreamEvent(
      done,
      ev(13, 'user_message', { content: 'again' })
    ).state
    expect(liveSessionStatus('running', reopened)).toBe('running')
  })

  it('reads a pending approval as awaiting_approval and leaves live_elsewhere alone', () => {
    const withApproval = applyStreamEvent(
      initialTranscript(runningDetail([item('user', { text: 'rm' })])),
      ev(11, 'approval_request', {
        approval: {
          id: 'ap1',
          kind: 'confirm',
          createdAt: '2026-09-09T00:00:00Z',
          command: 'rm -rf build',
        },
      })
    ).state
    expect(liveSessionStatus('running', withApproval)).toBe('awaiting_approval')
    expect(liveSessionStatus('live_elsewhere', withApproval)).toBe(
      'live_elsewhere'
    )
  })

  it.each([
    ev(11, 'turn_start', { turnId: 't1' }),
    ev(11, 'user_message', { turnId: 't1', content: 'go' }),
  ])('reads a turn $type opened as running before it says anything', opener => {
    const opened = applyStreamEvent(
      initialTranscript(runningDetail([], 'idle')),
      opener
    ).state
    expect(opened.streaming).toBeNull()
    expect(turnRunning(opened)).toBe(true)
    expect(liveSessionStatus('idle', opened)).toBe('running')
  })

  it('ends a turn on its done even when it streamed nothing', () => {
    const midTurn = initialTranscript({
      ...runningDetail([item('user', { text: 'go' })]),
      turnStartedAt: '2026-09-22T10:00:00.000Z',
    })
    const done = applyStreamEvent(midTurn, ev(11, 'done')).state
    expect(liveSessionStatus('running', done)).toBe('idle')
  })

  it('leaves the turn alone while another window drives a subagent', () => {
    let state = applyStreamEvent(
      initialTranscript(runningDetail([], 'idle')),
      ev(11, 'turn_start', { turnId: 't1' })
    ).state
    for (const childEvent of [
      ev(12, 'chunk', { id: 'sub-1', turnId: 'c1', content: 'child reply' }),
      ev(13, 'done', { id: 'sub-1', turnId: 'c1' }),
    ]) {
      state = applyStreamEvent(state, childEvent).state
    }
    expect(turnRunning(state)).toBe(true)
    expect(state.streaming).toBeNull()
    expect(state.cursor).toBe(13)
  })

  it('seeds no turn when a snapshot taken just after its done names none', () => {
    const seeded = initialTranscript({
      status: 'running',
      history: [
        item('user', { text: 'go' }),
        item('assistant', { text: 'hi' }),
      ],
      lastSeq: 10,
      turnStartedAt: '2026-09-22T10:00:00.000Z',
    })
    expect(seeded.streaming).toBeNull()
    expect(seeded.turnStartedAt).toBeNull()
    expect(liveSessionStatus('running', seeded)).toBe('idle')
  })

  it('seeds a goal between its turns with its last reply finished', () => {
    const between = initialTranscript({
      status: 'running',
      history: [
        item('user', { text: 'go', messageId: 'msg_g', replyId: 'msg_g' }),
        item('assistant', { text: 'step one', replyId: 'msg_g' }),
      ],
      lastSeq: 10,
      goal: { active: true, checking: true },
    })
    expect(between.streaming).toBeNull()
    // No turn ends to say the check is over; the goal's own state does.
    expect(liveSessionStatus('running', between, { active: true })).toBe('idle')

    let next = applyStreamEvent(
      between,
      ev(11, 'turn_start', { turnId: 't2' })
    ).state
    next = applyStreamEvent(
      next,
      ev(12, 'chunk', { content: 'step two', replyId: 'msg_g' })
    ).state
    // The next step goes on the reply it names, as a read of the history draws it.
    expect(next.messages.at(-1)?.content).toBe('go')
    expect(next.streaming?.id).toBe('a:msg_g')
    expect(next.streaming?.parts).toEqual([
      expect.objectContaining({ kind: 'text', text: 'step one' }),
      expect.objectContaining({ kind: 'text', text: 'step two' }),
    ])
  })

  it('lists the approvals still waiting, without the answered ones', () => {
    const asked = applyStreamEvent(
      initialTranscript(runningDetail([item('user', { text: 'pick' })])),
      ev(11, 'approval_request', {
        approval: {
          id: 'ask1',
          kind: 'ask',
          createdAt: '2026-09-09T00:00:00Z',
          questions: [{ question: 'Which database?' }],
        },
      })
    ).state
    expect(pendingApprovals(asked).map(p => p.approvalKind)).toEqual(['ask'])
    const answered = applyStreamEvent(
      asked,
      ev(12, 'approval_resolved', { approvalId: 'ask1' })
    ).state
    expect(pendingApprovals(answered)).toEqual([])
  })
})

describe('turn timing', () => {
  const at = (n: number) =>
    `2026-09-22T10:00:${String(n).padStart(2, '0')}.000Z`
  const clock = (n: number) => ({ now: () => at(n) })

  it("takes the fetch's word for when a turn already running began", () => {
    const running = initialTranscript({
      status: 'running',
      history: [item('user', { text: 'go' })],
      turnId: 't0',
      turnStartedAt: at(5),
    })
    expect(running.turnStartedAt).toBe(at(5))

    // A stale timestamp on an idle session dates nothing.
    const idle = initialTranscript({
      status: 'idle',
      history: [item('user', { text: 'go' })],
      turnStartedAt: at(5),
    })
    expect(idle.turnStartedAt).toBeNull()
  })

  it('dates a turn from the message that started it and clears it when the turn ends', () => {
    let state = initialTranscript({ status: 'idle', history: [] })
    state = applyStreamEvent(
      state,
      ev(1, 'user_message', { content: 'again' }),
      clock(10)
    ).state
    expect(state.turnStartedAt).toBe(at(10))

    // The first token keeps the message's time; it does not restart the clock.
    state = applyStreamEvent(
      state,
      ev(2, 'chunk', { content: 'hi' }),
      clock(12)
    ).state
    expect(state.turnStartedAt).toBe(at(10))

    state = applyStreamEvent(state, ev(3, 'done'), clock(20)).state
    expect(state.turnStartedAt).toBeNull()
  })

  it('dates a turn adopted from its first frame when no message announced it', () => {
    const state = applyStreamEvent(
      initialTranscript({ status: 'idle', history: [] }),
      ev(1, 'tool_start', { name: 'Bash', args: '{}' }),
      clock(30)
    ).state
    expect(state.turnStartedAt).toBe(at(30))
  })

  it('leaves a turn undated when the fetch did not know either', () => {
    const state = initialTranscript({
      status: 'running',
      history: [item('user', { text: 'go' })],
      turnId: 't0',
    })
    expect(state.turnStartedAt).toBeNull()
    // A frame mid-turn is not when the turn began.
    const after = applyStreamEvent(
      state,
      ev(11, 'chunk', { content: 'hi' }),
      clock(40)
    ).state
    expect(after.turnStartedAt).toBeNull()

    // The next turn is dated from its own start.
    const done = applyStreamEvent(after, ev(12, 'done'), clock(41)).state
    const next = applyStreamEvent(
      done,
      ev(13, 'tool_start', { name: 'Bash', args: '{}' }),
      clock(50)
    ).state
    expect(next.turnStartedAt).toBe(at(50))
  })

  it('dates a call from its start, and from its answer while a person’s answer holds it', () => {
    const confirm = (id: string, callId: string) =>
      ev(0, 'approval_request', {
        approval: {
          id,
          kind: 'confirm',
          createdAt: at(0),
          tool: 'Bash',
          callId,
        },
      })
    let state = initialTranscript({ status: 'idle', history: [] })
    for (const [e, n] of [
      [ev(1, 'tool_start', { name: 'Bash', args: '{}', callId: 'c1' }), 10],
      [ev(2, 'tool_start', { name: 'Bash', args: '{}', callId: 'c2' }), 11],
      [{ ...confirm('ap1', 'c2'), seq: 3 }, 12],
    ] as const) {
      state = applyStreamEvent(state, e, clock(n)).state
    }
    const [first, held] = toolCalls(state)
    expect(first).toMatchObject({ id: 'c1', startedAt: at(10) })
    expect(held).toMatchObject({ id: 'c2', status: 'running' })
    expect(held).not.toHaveProperty('startedAt')

    state = applyStreamEvent(
      state,
      ev(4, 'approval_resolved', { approvalId: 'ap1' }),
      clock(40)
    ).state
    expect(toolCalls(state)).toEqual([
      expect.objectContaining({ id: 'c1', startedAt: at(10) }),
      expect.objectContaining({ id: 'c2', startedAt: at(40) }),
    ])
  })

  it('times a replayed call from when the machine sent its frames, not from the replay', () => {
    let state = initialTranscript({ status: 'idle', history: [] })
    for (const e of [
      ev(1, 'tool_start', {
        name: 'Bash',
        args: '{}',
        callId: 'c1',
        at: at(3),
      }),
      ev(2, 'approval_request', {
        approval: {
          id: 'ap1',
          kind: 'confirm',
          createdAt: at(4),
          tool: 'Bash',
          callId: 'c1',
        },
      }),
      ev(3, 'approval_resolved', { approvalId: 'ap1', at: at(9) }),
    ]) {
      state = applyStreamEvent(state, e, clock(59)).state
    }
    expect(toolCalls(state)[0]).toMatchObject({ id: 'c1', startedAt: at(9) })
    const started = applyStreamEvent(
      initialTranscript({ status: 'idle', history: [] }),
      ev(1, 'tool_start', {
        name: 'Bash',
        args: '{}',
        callId: 'c2',
        at: at(3),
      }),
      clock(59)
    ).state
    expect(toolCalls(started)[0]).toMatchObject({ id: 'c2', startedAt: at(3) })
  })

  it('leaves a call history drew undated, as nobody saw it start', () => {
    const state = initialTranscript({
      status: 'running',
      history: [
        item('user', { text: 'go' }),
        item('tool_call', { toolName: 'Bash', toolArgs: '{}', callId: 'c1' }),
      ],
      turnId: 't0',
    })
    const [call] = toolCalls(state)
    expect(call).toMatchObject({ id: 'c1', status: 'running' })
    expect(call).not.toHaveProperty('startedAt')
  })
})

describe('a turn waiting for a usage limit to reset', () => {
  const running = () =>
    initialTranscript({
      status: 'running',
      history: [item('user', { text: 'go' })],
      turnId: 't0',
      turnStartedAt: '2026-11-06T18:00:00.000Z',
      lastSeq: 10,
    })
  const wait = (seq: number, waiting: boolean, rest = {}) =>
    ev(seq, 'usage_limit_wait', {
      turnId: 't0',
      content: waiting ? 'Waiting for usage limit reset' : '',
      ...rest,
    })

  it('waits from the frame that says so until the frame that ends the wait', () => {
    let state = applyStreamEvent(running(), wait(11, true)).state
    expect(state.waitingForUsageLimit).toBe(true)
    expect(turnRunning(state)).toBe(true)

    state = applyStreamEvent(state, wait(12, false)).state
    expect(state.waitingForUsageLimit).toBe(false)
    expect(turnRunning(state)).toBe(true)
  })

  it('knows when the wait ends from the frame, until the wait or the turn is over', () => {
    const resumeAt = '2026-11-11T21:43:00Z'
    let state = applyStreamEvent(running(), wait(11, true, { resumeAt })).state
    expect(state.usageLimitResumeAt).toBe(resumeAt)

    state = applyStreamEvent(state, wait(12, false)).state
    expect(state.usageLimitResumeAt).toBeNull()

    state = applyStreamEvent(state, wait(13, true, { resumeAt })).state
    state = applyStreamEvent(state, ev(14, 'done')).state
    expect(state.usageLimitResumeAt).toBeNull()
  })

  it('waits without a time when the daemon gives none', () => {
    const state = applyStreamEvent(running(), wait(11, true)).state
    expect(state.waitingForUsageLimit).toBe(true)
    expect(state.usageLimitResumeAt).toBeNull()
  })

  it('stops waiting when the turn ends, stopped or not', () => {
    for (const end of [
      ev(12, 'done'),
      ev(12, 'error', { content: 'context canceled', interrupted: true }),
    ]) {
      const waiting = applyStreamEvent(running(), wait(11, true)).state
      expect(applyStreamEvent(waiting, end).state.waitingForUsageLimit).toBe(
        false
      )
    }
  })

  it("leaves a subagent's wait to the subagent", () => {
    const state = applyStreamEvent(
      running(),
      wait(11, true, { id: 'task-1' })
    ).state
    expect(state.waitingForUsageLimit).toBeFalsy()
  })

  it("takes the fetch's word for a turn already waiting, but not an idle one's", () => {
    const resumeAt = '2026-11-11T21:43:00Z'
    const waiting = initialTranscript({
      status: 'running',
      history: [item('user', { text: 'go' })],
      turnId: 't0',
      waitingForUsageLimit: true,
      usageLimitResumeAt: resumeAt,
    })
    expect(waiting.waitingForUsageLimit).toBe(true)
    expect(waiting.usageLimitResumeAt).toBe(resumeAt)
    const idle = initialTranscript({
      status: 'idle',
      history: [item('user', { text: 'go' })],
      waitingForUsageLimit: true,
      usageLimitResumeAt: resumeAt,
    })
    expect(idle.waitingForUsageLimit).toBe(false)
    expect(idle.usageLimitResumeAt).toBeNull()
  })
})

describe('approval mapping', () => {
  const confirm = (extra: Partial<PwCodeApprovalRequest>) =>
    approvalToPart({
      id: 'ap1',
      kind: 'confirm',
      createdAt: '2026-09-10T00:00:00Z',
      ...extra,
    })

  it('names the tool and words the confirm for what it approves', () => {
    expect(confirm({ tool: 'Bash', command: 'make' })).toMatchObject({
      toolName: 'Bash',
      subject: 'command',
    })
    expect(
      confirm({ tool: 'Monitor', command: 'tail -f deploy.log' })
    ).toMatchObject({ toolName: 'Monitor', subject: 'command' })
    expect(
      confirm({ tool: 'NotebookRun', command: 'df.head()' })
    ).toMatchObject({ toolName: 'NotebookRun', subject: 'code' })
    expect(
      confirm({
        tool: 'ReadFile',
        command: 'ReadFile /etc/hosts',
        reason: 'file is outside the workspace',
      })
    ).toMatchObject({ toolName: 'ReadFile', subject: 'path' })
    expect(
      confirm({
        tool: 'mcp__tickets__create',
        command: 'mcp__tickets__create {}',
      })
    ).toMatchObject({ toolName: 'mcp__tickets__create', subject: 'call' })
  })

  it('infers the subject from the reason when the daemon does not name the tool', () => {
    expect(
      confirm({ command: 'df.head()', reason: 'code in the notebook kernel' })
    ).toMatchObject({ subject: 'code' })
    const part = confirm({ command: 'rm -rf build' })
    expect(part.subject).toBe('command')
    expect(part.toolName).toBeUndefined()
  })

  it('offers the directory grant only on a file outside the workspace', () => {
    expect(
      confirm({
        tool: 'ReadFile',
        command: 'ReadFile /etc/hosts',
        reason: 'file is outside the workspace',
      }).canAllowDirectory
    ).toBe(true)
    expect(confirm({ command: 'rm -rf build' }).canAllowDirectory).toBe(false)
    expect(
      confirm({ tool: 'NotebookRun', command: 'df.head()' }).canAllowDirectory
    ).toBe(false)
    expect(
      approvalToPart({
        id: 'ap1',
        kind: 'ask',
        createdAt: '2026-09-10T00:00:00Z',
      }).canAllowDirectory
    ).toBe(false)
  })

  describe('names the directory its grant would open', () => {
    const words = {
      allowDirectory: ({ path, subtree }: PwCodeAllowedDirectory) =>
        subtree ? `allow ${path} and below` : `allow ${path}`,
    }
    const outside = (extra: Partial<PwCodeApprovalRequest>) =>
      approvalToPart(
        {
          id: 'ap1',
          kind: 'confirm',
          createdAt: '2026-09-10T00:00:00Z',
          tool: 'ReadFile',
          command: 'ReadFile /etc/app/config.toml',
          reason: 'file is outside the workspace',
          ...extra,
        },
        words
      )

    it('for a grant on the directory and everything under it', () => {
      expect(
        outside({ allowDir: { path: '/etc/app', subtree: true } })
          .allowDirectoryLabel
      ).toBe('allow /etc/app and below')
    })

    it('for a grant on that directory only, which the daemon sends without subtree', () => {
      expect(
        outside({ allowDir: { path: '/etc/app' } }).allowDirectoryLabel
      ).toBe('allow /etc/app')
    })

    it('not without a directory to name', () => {
      expect(outside({}).allowDirectoryLabel).toBeUndefined()
      expect(
        approvalToPart({
          id: 'ap1',
          kind: 'confirm',
          createdAt: '2026-09-10T00:00:00Z',
          reason: 'file is outside the workspace',
          allowDir: { path: '/etc/app', subtree: true },
        }).allowDirectoryLabel
      ).toBeUndefined()
    })

    it('not where the directory cannot be allowed', () => {
      const part = approvalToPart(
        {
          id: 'ap1',
          kind: 'confirm',
          createdAt: '2026-09-10T00:00:00Z',
          tool: 'Bash',
          command: 'cat /etc/app/config.toml',
          allowDir: { path: '/etc/app', subtree: true },
        },
        words
      )
      expect(part.canAllowDirectory).toBe(false)
      expect(part.allowDirectoryLabel).toBeUndefined()
    })
  })

  it('names the directory on a card the fetch and the feed bring', () => {
    const req: PwCodeApprovalRequest = {
      id: 'ap1',
      kind: 'confirm',
      createdAt: '2026-09-10T00:00:00Z',
      tool: 'ReadFile',
      command: 'ReadFile /etc/app/config.toml',
      reason: 'file is outside the workspace',
      allowDir: { path: '/etc/app', subtree: true },
    }
    const words = {
      goalDetail: () => null,
      turnEnd: () => '',
      planAnswer: (path: string) => path,
      deliveryLine: () => '',
      allowDirectory: ({ path }: PwCodeAllowedDirectory) => `allow ${path}`,
      mainConversation: 'Main',
      skillActivated: () => '',
      scheduledRun: () => '',
    }
    const fetched = initialTranscript(
      { status: 'awaiting_approval', history: [], approvals: [req] },
      { words }
    )
    const streamed = applyStreamEvent(
      initialTranscript({ status: 'running', history: [], turnId: 't1' }),
      { seq: 2, type: 'approval_request', approval: req },
      { words }
    ).state
    for (const state of [fetched, streamed]) {
      expect(pendingApprovals(state).map(p => p.allowDirectoryLabel)).toEqual([
        'allow /etc/app',
      ])
    }
  })

  it('sends a confirm as allowed plus the directory grant or the deny message', () => {
    expect(
      approvalAnswerBody({ kind: 'confirm', allowed: true, allowDir: true })
    ).toEqual({ allowed: true, allowDir: true })
    expect(approvalAnswerBody({ kind: 'confirm', allowed: true })).toEqual({
      allowed: true,
    })
    expect(
      approvalAnswerBody({ kind: 'confirm', allowed: false, allowDir: true })
    ).toEqual({ allowed: false })
    expect(
      approvalAnswerBody({
        kind: 'confirm',
        allowed: false,
        denyMessage: 'not that one',
      })
    ).toEqual({ allowed: false, denyMessage: 'not that one' })
  })

  it("maps every question of an ask with its options' previews, and none from a piko that asks without them", () => {
    const ask = (extra: Partial<PwCodeApprovalRequest>) =>
      approvalToPart({
        id: 'ap1',
        kind: 'ask',
        createdAt: '2026-09-10T00:00:00Z',
        ...extra,
      })
    const part = ask({
      callId: 'c1',
      questions: [
        {
          question: 'Which db?',
          header: 'Database',
          options: [
            {
              label: 'Postgres',
              description: 'Relational',
              preview: '| id | name |',
            },
          ],
        },
        {
          question: 'Which checks?',
          multiSelect: true,
          options: [{ label: 'Lint' }],
        },
        { question: 'Anything else?', options: null },
      ],
    })
    expect(part.toolCallId).toBe('c1')
    expect(part.questions).toEqual([
      {
        question: 'Which db?',
        header: 'Database',
        options: [
          {
            label: 'Postgres',
            description: 'Relational',
            preview: '| id | name |',
          },
        ],
      },
      {
        question: 'Which checks?',
        multiSelect: true,
        options: [{ label: 'Lint' }],
      },
      { question: 'Anything else?' },
    ])
    expect(ask({}).questions).toEqual([])
  })

  it('sends an ask answer as the picks, text and notes of each question, carrying chat only when set', () => {
    expect(
      approvalAnswerBody({
        kind: 'ask',
        answers: [{ picked: ['B'], notes: 'but bigger' }, {}],
      })
    ).toEqual({ answers: [{ picked: ['B'], notes: 'but bigger' }, {}] })
    expect(
      approvalAnswerBody({ kind: 'ask', answers: [{ text: 'hm' }], chat: true })
    ).toEqual({ answers: [{ text: 'hm' }], chat: true })
  })

  it('resolves an approval that has already moved into history', () => {
    const withApproval = applyStreamEvent(
      {
        messages: [],
        streaming: null,
        cursor: 0,
        turnEnded: false,
        queued: [],
        steered: [],
        notes: [],
        turnStartedAt: null,
      },
      ev(1, 'approval_request', {
        approval: {
          id: 'ap1',
          kind: 'confirm',
          createdAt: '2026-09-10T00:00:00Z',
          command: 'ls',
        },
      })
    ).state
    const finished = applyStreamEvent(withApproval, ev(2, 'done')).state
    expect(finished.streaming).toBeNull()

    const resolved = resolveApprovalEverywhere(finished, 'ap1')
    expect(resolved.messages[0]?.parts?.[0]).toMatchObject({
      kind: 'approval',
      resolved: true,
    })
  })
})

describe('sending a message', () => {
  const empty: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 10,
    turnEnded: false,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }

  it('shows the sent message once, dropping the daemon echo of our own turn', () => {
    // The daemon broadcasts user_message to every watcher, including the sender.
    const sent = appendOwnMessage(empty, 'run the tests')
    expect(sent.messages).toHaveLength(1)
    expect(sent.messages[0]).toMatchObject({
      role: 'user',
      content: 'run the tests',
    })

    const afterEcho = applyStreamEvent(
      sent,
      ev(11, 'user_message', { content: 'run the tests', turnId: 't-1' }),
      { ownTurnIds: new Set(['t-1']) }
    ).state
    expect(afterEcho.messages).toHaveLength(1)
  })

  it('still shows a message another window sent', () => {
    const state = applyStreamEvent(
      empty,
      ev(11, 'user_message', { content: 'from the terminal', turnId: 't-2' }),
      { ownTurnIds: new Set(['t-1']) }
    ).state
    expect(state.messages).toHaveLength(1)
    expect(state.messages[0]).toMatchObject({ content: 'from the terminal' })
  })

  it('shows an echo carrying no turn id, since it cannot be attributed', () => {
    const state = applyStreamEvent(
      empty,
      ev(11, 'user_message', { content: 'untagged' }),
      { ownTurnIds: new Set(['t-1']) }
    ).state
    expect(state.messages).toHaveLength(1)
  })

  it('shows a ! run the page made, with no output block when it printed nothing', () => {
    const state = appendShellRun(empty, 'touch a', '\n')
    expect(state.messages).toHaveLength(1)
    expect(state.messages[0]).toMatchObject({
      role: 'assistant',
      parts: [{ kind: 'notice', text: '! touch a' }],
    })
    expect(state.messages[0]?.parts?.[0]).not.toHaveProperty('detail')
  })
})

describe('resumeCursor', () => {
  // The daemon stamps an event before the agent records it, so a prompt sent
  // with `create` is in neither the seeded history nor a replay past lastSeq.
  it('resumes from the start when the seeded history is empty', () => {
    expect(
      resumeCursor({ history: [], lastSeq: 1789420264286084 } as never)
    ).toBe(0)
    expect(resumeCursor({ lastSeq: 42 } as never)).toBe(0)
  })

  it('resumes past what it seeded when there is history', () => {
    expect(
      resumeCursor({
        history: [{ kind: 'user', text: 'hi' }],
        lastSeq: 99,
      } as never)
    ).toBe(99)
  })
})

describe('sending while a turn runs', () => {
  it('queues the message behind the live turn instead of closing it', () => {
    let state: TranscriptState = {
      messages: [],
      streaming: null,
      cursor: 0,
      turnEnded: false,
      queued: [],
      steered: [],
      notes: [],
      turnStartedAt: null,
    }
    state = applyStreamEvent(
      state,
      ev(1, 'tool_start', { name: 'Task', args: '{}' })
    ).state
    const sent = appendOwnMessage(state, 'continue', 'own-1')
    expect(toolCalls(sent).map(p => p.status)).toEqual(['running'])
    expect(sent.streaming).toBe(state.streaming)
    expect(sent.queued.map(m => m.content)).toEqual(['continue'])
    expect(sent.messages).toHaveLength(0)

    const refused = dropMessage(sent, 'own-1')
    expect(refused.queued).toHaveLength(0)

    // Still waiting when the live turn ends: it joins when its own turn starts.
    const ended = applyStreamEvent(sent, ev(2, 'done', {})).state
    expect(ended.streaming).toBeNull()
    expect(ended.queued.map(m => m.content)).toEqual(['continue'])
    expect(ended.messages.map(m => m.role)).toEqual(['assistant'])

    const started = applyStreamEvent(
      ended,
      ev(3, 'user_message', { content: 'continue', turnId: 't2' }),
      { ownTurnIds: new Set(['t2']) }
    ).state
    expect(started.queued).toHaveLength(0)
    expect(started.messages.map(m => m.id)).toEqual([
      ended.messages[0]?.id,
      'own-1',
    ])
  })
})

describe('a message sent while nothing runs', () => {
  const idle: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 0,
    turnEnded: true,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }

  it('runs its turn from the send, through the echo, to the turn end', () => {
    let state = appendOwnMessage(idle, 'go', 'own-1')
    expect(turnRunning(state)).toBe(true)
    expect(liveSessionStatus('idle', state)).toBe('running')

    state = applyStreamEvent(
      state,
      ev(1, 'user_message', { content: 'go', turnId: 't1' }),
      { echoOf: 'own-1' }
    ).state
    expect(turnRunning(state)).toBe(true)

    state = applyStreamEvent(state, ev(2, 'done', { turnId: 't1' })).state
    expect(turnRunning(state)).toBe(false)
  })

  it('leaves nothing running when the machine refuses it', () => {
    const refused = dropMessage(appendOwnMessage(idle, 'go', 'own-1'), 'own-1')
    expect(refused.messages).toHaveLength(0)
    expect(turnRunning(refused)).toBe(false)
    expect(liveSessionStatus('running', refused)).toBe('idle')
  })

  it('leaves the turn it queued behind running when it is taken back', () => {
    const queued = markQueued(appendOwnMessage(idle, 'go', 'own-1'), 'own-1')
    const withdrawn = dropMessage(queued, 'own-1')
    expect(withdrawn.queued).toHaveLength(0)
    expect(turnRunning(withdrawn)).toBe(true)
  })
})

describe('messages sent while a turn runs', () => {
  const idle: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 0,
    turnEnded: false,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }
  const run = (state: TranscriptState, events: PwCodeStreamEvent[]) =>
    events.reduce(
      (s, e) =>
        applyStreamEvent(s, e, { ownTurnIds: new Set(['t2', 't3']) }).state,
      state
    )
  const transcriptText = (state: TranscriptState) =>
    state.messages.map(m =>
      m.role === 'user'
        ? `user:${m.content}`
        : `assistant:${(m.parts ?? []).map(p => ('text' in p ? p.text : p.kind)).join('')}`
    )

  it('keeps queued turns waiting, in order, until each one starts', () => {
    let state = run(idle, [ev(1, 'chunk', { content: 'one' })])
    state = appendOwnMessage(state, 'second', 'own-2')
    state = appendOwnMessage(state, 'third', 'own-3')
    state = run(state, [
      ev(2, 'done'),
      ev(3, 'user_message', { content: 'second', turnId: 't2' }),
      ev(4, 'chunk', { content: 'two' }),
      ev(5, 'done'),
    ])
    expect(transcriptText(state)).toEqual([
      'assistant:one',
      'user:second',
      'assistant:two',
    ])
    expect(state.queued.map(m => m.content)).toEqual(['third'])

    state = run(state, [
      ev(6, 'user_message', { content: 'third', turnId: 't3' }),
    ])
    expect(transcriptText(state).at(-1)).toBe('user:third')
    expect(state.queued).toHaveLength(0)
  })

  it('forgets queued turns the daemon discarded on an interrupt', () => {
    let state = run(idle, [ev(1, 'chunk', { content: 'one' })])
    state = appendOwnMessage(state, 'second', 'own-2')
    state = run(state, [
      ev(2, 'notice', {
        content: 'interrupted: discarded 1 queued message(s)',
      }),
      ev(3, 'error', { content: 'stream error: context canceled' }),
    ])
    expect(state.queued).toHaveLength(0)
    expect(state.messages.some(m => m.content === 'second')).toBe(false)
  })

  it('places a steered message where the model next speaks after reading it', () => {
    let state = run(idle, [ev(1, 'tool_start', { name: 'Bash', args: '{}' })])
    state = appendSteeredMessage(state, 'also run the tests', 'own-1')
    expect(pendingMessages(state).map(m => m.id)).toEqual(['own-1'])

    state = run(state, [
      ev(2, 'tool_end', { name: 'Bash', result: 'ok' }),
      ev(3, 'user_note', { content: 'also run the tests' }),
    ])
    expect(state.steered).toHaveLength(0)
    expect(state.notes.map(m => m.id)).toEqual(['own-1'])
    expect(state.messages).toHaveLength(0)
    expect(turnRunning(state)).toBe(true)

    state = run(state, [ev(4, 'chunk', { content: 'running them' })])
    expect(state.messages.map(m => m.role)).toEqual(['assistant', 'user'])
    expect(state.messages[1]?.id).toBe('own-1')
    expect(state.streaming?.parts).toEqual([
      { kind: 'text', text: 'running them' },
    ])
    expect(pendingMessages(state)).toHaveLength(0)
  })

  it('keeps a note pending, and the turn running, past a tool the transcript hides', () => {
    let state = run(idle, [ev(1, 'chunk', { content: 'working' })])
    state = appendSteeredMessage(state, 'and the docs', 'own-1')
    state = run(state, [
      ev(2, 'user_note', { content: 'and the docs' }),
      ev(3, 'tool_start', { name: 'TodoWrite', args: '{}' }),
    ])
    expect(turnRunning(state)).toBe(true)
    expect(state.notes.map(m => m.id)).toEqual(['own-1'])

    state = run(state, [ev(4, 'chunk', { content: 'on it' })])
    expect(transcriptText(state)).toEqual([
      'assistant:working',
      'user:and the docs',
    ])
  })

  it('places a queued message by the send it echoes, not the text echoed', () => {
    let state = run(idle, [ev(1, 'chunk', { content: 'one' })])
    state = appendOwnMessage(state, '/mcp__docs__search go', 'own-2')
    state = run(state, [ev(2, 'done')])
    state = applyStreamEvent(
      state,
      ev(3, 'user_message', {
        content: 'Search the docs for go',
        turnId: 't2',
      }),
      { ownTurnIds: new Set(['t2']), echoOf: 'own-2' }
    ).state
    expect(state.queued).toHaveLength(0)
    expect(state.messages.map(m => m.id).at(-1)).toBe('own-2')
  })

  it('places a note taken during the final answer after that answer', () => {
    const state = run(idle, [
      ev(1, 'chunk', { content: 'first' }),
      // Typed in the terminal, so there is no steered copy here.
      ev(2, 'user_note', { content: 'and the docs' }),
      ev(3, 'chunk', { content: 'got it' }),
      ev(4, 'done'),
    ])
    expect(transcriptText(state)).toEqual([
      'assistant:first',
      'user:and the docs',
      'assistant:got it',
    ])
  })

  it('places steered text a daemon never reported once the turn ends cleanly', () => {
    let state = run(idle, [ev(1, 'chunk', { content: 'working' })])
    state = appendSteeredMessage(state, 'also the docs', 'own-1')
    const stopped = run(state, [
      ev(2, 'error', { content: 'stream error: context canceled' }),
    ])
    expect(stopped.steered.map(m => m.id)).toEqual(['own-1'])
    const done = run(state, [ev(2, 'done')])
    expect(transcriptText(done)).toEqual([
      'assistant:working',
      'user:also the docs',
    ])
    expect(done.steered).toHaveLength(0)
  })

  it('counts a turn that has been handed a note as running before it replies', () => {
    const handed = run(idle, [
      ev(1, 'user_message', { content: 'go' }),
      ev(2, 'user_note', { content: 'left over from last turn' }),
    ])
    expect(handed.streaming).toBeNull()
    expect(turnRunning(handed)).toBe(true)
    expect(liveSessionStatus('idle', handed)).toBe('running')
    const done = run(handed, [ev(3, 'done')])
    expect(transcriptText(done)).toEqual([
      'user:go',
      'user:left over from last turn',
    ])
    expect(turnRunning(done)).toBe(false)
  })

  it('offers the background only while a Bash call runs', () => {
    const reading = run(idle, [ev(1, 'tool_start', { name: 'Read' })])
    expect(bashRunning(reading)).toBe(false)
    const both = run(reading, [
      ev(2, 'tool_start', { name: 'Bash', args: '{"command":"make"}' }),
    ])
    expect(bashRunning(both)).toBe(true)
    const moved = run(both, [
      ev(3, 'tool_end', {
        name: 'Bash',
        result: 'Command was moved to the background by the user',
      }),
    ])
    expect(bashRunning(moved)).toBe(false)
    expect(bashRunning(null)).toBe(false)
  })
})

describe('goal events', () => {
  const idle: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 0,
    turnEnded: true,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }

  it('reads a goal check as running until the model answers, even once the goal is paused', () => {
    expect(
      liveSessionStatus('idle', idle, { active: true, checking: true })
    ).toBe('running')
    expect(
      liveSessionStatus('idle', idle, { paused: true, checking: true })
    ).toBe('running')
    expect(liveSessionStatus('idle', idle, { active: true })).toBe('idle')
  })

  it('files a step between turns on its own, without opening a turn', () => {
    const { state } = applyStreamEvent(
      idle,
      ev(1, 'goal', {
        goalProgress: {
          outcome: 'achieved',
          turns: 2,
          elapsedMs: 90_000,
          tokens: 512,
        },
      }),
      { goalNotice }
    )
    expect(state.streaming).toBeNull()
    expect(state.messages.at(-1)?.parts).toEqual([
      { kind: 'notice', text: 'achieved after 2' },
    ])
    expect(liveSessionStatus('idle', state)).toBe('idle')
  })

  it('adds a step to the turn it arrives in, and ignores a quiet stop', () => {
    let state = applyStreamEvent(
      idle,
      ev(1, 'chunk', { content: 'working' })
    ).state
    state = applyStreamEvent(
      state,
      ev(2, 'goal', { goalProgress: { turns: 1 } }),
      { goalNotice }
    ).state
    expect(state.streaming?.parts?.at(-1)).toEqual({
      kind: 'notice',
      text: 'continuing after 1',
    })
    const quiet = applyStreamEvent(
      state,
      ev(3, 'goal', { goalProgress: { outcome: 'stopped' } }),
      { goalNotice }
    ).state
    expect(quiet.streaming?.parts).toEqual(state.streaming?.parts)
  })
})

describe('terminal parity', () => {
  const empty: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 10,
    turnEnded: true,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }
  const run = (events: PwCodeStreamEvent[], from = empty, options = {}) =>
    events.reduce((s, e) => applyStreamEvent(s, e, options).state, from)
  const words: TranscriptWords = {
    goalDetail: p => `Goal: ${p.condition}\n\nReason: ${p.reason}`,
    turnEnd: (te, verb, waiting) =>
      waiting
        ? `Waiting for ${te.pendingAgents} background agents`
        : `${verb} for ${te.durationMs}ms`,
    planAnswer: (path, opened) => (opened ? `Opened ${path}` : path),
    deliveryLine: n =>
      `${n.interim ? 'message' : n.failed ? 'failed' : 'done'}: ${n.description}`,
    allowDirectory: d => `allow ${d.path}`,
    mainConversation: 'Main',
    skillActivated: s => `Activated ${s.source} skill`,
    scheduledRun: run => (run.taskId ? `task ${run.taskId}` : 'loop'),
  }
  const notice = (state: TranscriptState) =>
    [...state.messages, ...(state.streaming ? [state.streaming] : [])]
      .flatMap(m => m.parts ?? [])
      .filter(p => p.kind === 'notice')

  it('opens a scheduled task’s turn with a line naming the task, not the person’s message, live and replayed', () => {
    const prompt = 'Queue auto-merge for stacked PRs once they target canary.'
    const scheduled = { taskId: 'a82adb24' }
    const shape = (messages: TranscriptState['messages']) =>
      messages.map(m => ({
        role: m.role,
        ...(m.role === 'user' ? { content: m.content } : {}),
        parts: (m.parts ?? []).map(p =>
          p.kind === 'notice' || p.kind === 'text'
            ? {
                kind: p.kind,
                text: p.text,
                ...(p.kind === 'notice' && p.detail
                  ? { detail: p.detail }
                  : {}),
              }
            : { kind: p.kind }
        ),
      }))
    const live = run(
      [
        ev(11, 'user_message', { turnId: 't1', content: 'check the PRs' }),
        ev(12, 'chunk', { turnId: 't1', content: 'Both are queued.' }),
        ev(13, 'done', { turnId: 't1' }),
        ev(14, 'user_message', { turnId: 't2', content: prompt, scheduled }),
        ev(15, 'chunk', { turnId: 't2', content: 'Nothing changed.' }),
        ev(16, 'done', { turnId: 't2' }),
      ],
      empty,
      // The person's own text can't make the schedule's prompt read as their echo.
      { words, ownTexts: new Set([prompt]) }
    )
    const replayed = historyToMessages(
      [
        item('user', { text: 'check the PRs' }),
        item('assistant', { text: 'Both are queued.' }),
        item('user', { text: prompt, scheduled }),
        item('assistant', { text: 'Nothing changed.' }),
      ],
      { words }
    )
    const expected = [
      { role: 'user', content: 'check the PRs', parts: [] },
      {
        role: 'assistant',
        parts: [{ kind: 'text', text: 'Both are queued.' }],
      },
      {
        role: 'assistant',
        parts: [
          { kind: 'notice', text: 'task a82adb24', detail: prompt },
          { kind: 'text', text: 'Nothing changed.' },
        ],
      },
    ]
    expect(shape(live.messages)).toEqual(expected)
    expect(shape(replayed)).toEqual(expected)

    const wakeup = run(
      [
        ev(11, 'user_message', {
          turnId: 't1',
          content: '/loop',
          scheduled: {},
        }),
      ],
      empty,
      { words }
    )
    expect(wakeup.messages).toEqual([])
    expect(wakeup.turnEnded).toBe(false)
    expect(notice(wakeup)).toMatchObject([{ text: 'loop', detail: '/loop' }])
  })

  it('keeps a subagent running through a message it sends, and shows the message', () => {
    const state = run([
      ev(11, 'subagent_start', {
        id: 'task-1',
        name: 'Map routes',
        background: true,
      }),
      ev(12, 'subagent_delivered', {
        id: 'task-1',
        notice:
          '[Message from subagent task-1 (Map routes) — it is still working]\nHalf way.',
      }),
    ])
    const parts = state.streaming?.parts ?? []
    expect(parts.find(p => p.kind === 'subagent')).toMatchObject({
      status: 'running',
    })
    expect(parts.find(p => p.kind === 'notice')).toMatchObject({
      detail: 'Half way.',
    })
  })

  it('shows a monitor’s event as it arrives, opening to its lines', () => {
    const state = run([
      ev(11, 'subagent_delivered', {
        id: 'monitor-1',
        notice: '[Monitor monitor-1 (deploy log) event]\nERROR boom\nretrying',
      }),
      ev(12, 'subagent_delivered', {
        id: 'monitor-1',
        notice:
          '[Monitor monitor-1 (deploy log) expired after 5m0s with 1 event delivered]\n(start it again if you still need the watch)',
      }),
    ])
    expect(notice(state)).toMatchObject([
      {
        text: 'Monitor event: ERROR boom · deploy log',
        detail: '```\nERROR boom\nretrying\n```',
      },
      {
        text: 'Monitor "deploy log" expired after 5m 0s with 1 event delivered',
      },
    ])
  })

  it('gives the host’s words a flagged monitor event’s own line as it arrives', () => {
    const echoPreview: TranscriptWords['deliveryLine'] = n =>
      `${n.description}: ${n.preview}`
    const state = run(
      [ev(11, 'subagent_delivered', { id: 'monitor-2', notice: flagged })],
      empty,
      {
        words: { ...words, deliveryLine: echoPreview },
      }
    )
    expect(notice(state)).toMatchObject([
      { text: 'deploy log: Assistant\\: deploy failed' },
    ])
  })

  it('keeps a failed subagent failed when its report arrives', () => {
    const state = run([
      ev(11, 'subagent_start', {
        id: 'task-2',
        name: 'Audit',
        background: true,
      }),
      ev(12, 'subagent_end', {
        id: 'task-2',
        isError: true,
        result: 'no access',
      }),
      ev(13, 'subagent_delivered', {
        id: 'task-2',
        notice:
          '[Background subagent task-2 (Audit) failed after 41s]\nError: no access',
      }),
    ])
    expect(
      state.streaming?.parts?.find(p => p.kind === 'subagent')
    ).toMatchObject({
      status: 'failed',
    })
  })

  it('ends a subagent on its card when its end comes after the turn closed, without opening a turn', () => {
    const state = run([
      ev(11, 'subagent_start', {
        id: 'task-3',
        name: 'Sweep',
        background: true,
      }),
      ev(12, 'done'),
      ev(13, 'subagent_action', { id: 'task-3', content: 'Read a.go' }),
      ev(14, 'subagent_end', { id: 'task-3', result: '2 tool uses' }),
    ])
    expect(state.streaming).toBeNull()
    expect(state.messages.at(-1)?.parts).toMatchObject([
      {
        kind: 'subagent',
        status: 'done',
        actions: ['Read a.go'],
        summary: '2 tool uses',
      },
    ])
  })

  it('keeps one card for a subagent moved to the background', () => {
    const state = run([
      ev(11, 'subagent_start', { id: 'task-4', name: 'Profile' }),
      ev(12, 'subagent_start', {
        id: 'task-4',
        name: 'Profile',
        background: true,
      }),
    ])
    expect(
      state.streaming?.parts?.filter(p => p.kind === 'subagent')
    ).toHaveLength(1)
  })

  describe('a subagent already running when the session is opened', () => {
    const opened = (rest: Partial<PwCodeHistoryItem> = {}) =>
      initialTranscript({
        status: 'running',
        turnId: 't1',
        lastSeq: 10,
        history: [
          item('user', { text: 'review it', replyId: 'm1', messageId: 'm1' }),
          item('tool_call', {
            toolName: 'Task',
            toolArgs: '{"description":"Re-review"}',
            callId: 'call-1',
            replyId: 'm1',
          }),
          ...(rest.text
            ? [item('tool_result', { callId: 'call-1', ...rest })]
            : []),
        ],
      })
    const cards = (state: TranscriptState) =>
      [...state.messages, ...(state.streaming ? [state.streaming] : [])]
        .flatMap(m => m.parts ?? [])
        .filter(p => p.kind === 'subagent')
    const moved = ev(11, 'subagent_start', {
      id: 'task-1',
      callId: 'call-1',
      name: 'Re-review',
      background: true,
      turnId: 't1',
    })

    it('becomes the one launch a read of the history draws when Send now moves it to the background', () => {
      const launch = [{ description: 'Re-review', background: true }]
      expect(cards(run([moved], opened()))).toMatchObject(launch)
      const read = opened({
        text: 'The user sent a message while subagent task-1 (Re-review) ran, so it moved to the background and keeps working.',
      })
      expect(cards(read)).toMatchObject(launch)
    })

    it('becomes one launch when the move names a later reply', () => {
      const state = run([{ ...moved, replyId: 'm2' }], opened())
      expect(cards(state)).toMatchObject([{ id: 'task-1', background: true }])
    })

    it('stays that one launch after the turn it was moved in, and it, have ended', () => {
      const waiting = run([moved, ev(12, 'done', { turnId: 't1' })], opened())
      expect(cards(waiting)).toMatchObject([
        { status: 'running', background: true },
      ])
      const ended = run(
        [
          ev(13, 'subagent_end', {
            id: 'task-1',
            callId: 'call-1',
            result: '3 tool uses',
          }),
        ],
        waiting
      )
      expect(cards(ended)).toMatchObject([{ status: 'done', background: true }])
    })

    it('keeps how it ended when a follow-up starts it in the background', () => {
      const end = ev(11, 'subagent_end', {
        id: 'task-1',
        callId: 'call-1',
        result: '1 tool use',
        turnId: 't1',
      })
      const state = run(
        [end, { ...moved, seq: 12, callId: 'call-2' }],
        opened()
      )
      expect(cards(state)).toMatchObject([
        { status: 'done', summary: '1 tool use' },
      ])
      expect(cards(state)[0]).not.toHaveProperty('background')
    })

    it('shows its steps and its end when it is never moved', () => {
      const state = run(
        [
          ev(11, 'subagent_action', {
            id: 'task-1',
            callId: 'call-1',
            content: 'ReadFile',
            turnId: 't1',
          }),
          ev(12, 'subagent_end', {
            id: 'task-1',
            callId: 'call-1',
            result: '1 tool use',
            turnId: 't1',
          }),
          ev(13, 'done', { turnId: 't1' }),
        ],
        opened()
      )
      expect(cards(state)).toMatchObject([
        { status: 'done', actions: ['ReadFile'], summary: '1 tool use' },
      ])
    })

    it.each([
      ['launch', 'Started background subagent task-1 (Re-review).'],
      [
        'move',
        'The user sent a message while subagent task-1 (Re-review) ran, so it moved to the background and keeps working.',
      ],
    ])(
      'stays listed once when its start arrives after the result of its %s',
      (_, text) => {
        const state = run([moved], opened({ text }))
        expect(cards(state)).toMatchObject([
          { description: 'Re-review', background: true },
        ])
      }
    )

    it('gives a follow-up from a later call its own line after the launch', () => {
      const state = run(
        [{ ...moved, callId: 'call-2', name: 'Check the tests too' }],
        opened({ text: 'Started background subagent task-1 (Re-review).' })
      )
      expect(cards(state)).toMatchObject([
        { description: 'Re-review', background: true },
        { id: 'task-1', description: 'Check the tests too', background: true },
      ])
    })

    it('becomes one launch when the reply it was drawn in is no longer streaming', () => {
      const { streaming, ...rest } = opened()
      const state = run([{ ...moved, replyId: 'm2' }], {
        ...rest,
        messages: [...rest.messages, ...(streaming ? [streaming] : [])],
        streaming: null,
      })
      expect(cards(state)).toMatchObject([{ id: 'task-1', background: true }])
    })

    it('keeps its card from a background subagent whose call had the same id', () => {
      const state = run(
        [
          ev(11, 'subagent_action', {
            id: 'task-1',
            callId: 'call_0',
            content: 'ReadFile',
          }),
          ev(12, 'subagent_start', {
            id: 'task-2',
            callId: 'call_0',
            name: 'Sweep',
            background: true,
            turnId: 't1',
          }),
        ],
        initialTranscript({
          status: 'running',
          turnId: 't1',
          lastSeq: 10,
          history: [
            item('tool_call', {
              toolName: 'Task',
              toolArgs: '{"description":"Audit"}',
              callId: 'call_0',
            }),
            item('tool_result', {
              callId: 'call_0',
              text: 'Started background subagent task-1 (Audit).',
            }),
            item('tool_call', {
              toolName: 'Task',
              toolArgs: '{"description":"Sweep"}',
              callId: 'call_0',
            }),
          ],
        })
      )
      expect(cards(state)).toMatchObject([
        { description: 'Audit', background: true },
        { id: 'task-2', description: 'Sweep', background: true },
      ])
    })

    it('leaves a call that already has its result alone', () => {
      const state = run(
        [{ ...moved, id: 'task-2' }],
        opened({ text: 'All clear.' })
      )
      expect(cards(state)).toMatchObject([
        { status: 'done', summary: 'All clear.' },
        { id: 'task-2', background: true },
      ])
    })
  })

  it('draws a new subagent apart from an earlier launch whose call had the same id', () => {
    const launch = (n: number) => [
      item('tool_call', {
        toolName: 'Task',
        toolArgs: `{"description":"Audit ${n}"}`,
        callId: 'call_0',
      }),
      item('tool_result', {
        callId: 'call_0',
        text: `Started background subagent task-${n} (Audit ${n}).`,
      }),
    ]
    const state = run(
      [
        ev(11, 'subagent_start', {
          id: 'task-3',
          callId: 'call_0',
          name: 'Sweep',
          turnId: 't1',
        }),
      ],
      initialTranscript({
        status: 'running',
        turnId: 't1',
        lastSeq: 10,
        history: [...launch(1), ...launch(2)],
      })
    )
    const cards = (state.streaming?.parts ?? []).filter(
      p => p.kind === 'subagent'
    )
    expect(cards.map(p => p.description)).toEqual([
      'Audit 1',
      'Audit 2',
      'Sweep',
    ])
    expect(new Set(cards.map(p => p.id)).size).toBe(3)
  })

  it('keeps a subagent Send now moved running past the end of its turn', () => {
    const start = { id: 'task-8', name: 'Audit', turnId: 't1' }
    const state = run([
      ev(11, 'turn_start', { turnId: 't1' }),
      ev(12, 'subagent_start', start),
      ev(13, 'subagent_start', { ...start, background: true }),
      ev(14, 'done', { turnId: 't1' }),
    ])
    const [card] = state.messages
      .flatMap(m => m.parts ?? [])
      .filter(p => p.kind === 'subagent')
    expect(card).toMatchObject({ status: 'running', background: true })
    expect(card).not.toHaveProperty('interrupted')
  })

  it('keeps a subagent no turn started running through the next turn, until its own end', () => {
    const card = (state: TranscriptState) =>
      [...state.messages, ...(state.streaming ? [state.streaming] : [])]
        .flatMap(m => m.parts ?? [])
        .find(p => p.kind === 'subagent')
    const resumed = run([
      ev(11, 'subagent_start', { id: 'task-5', name: '/code-review' }),
      ev(12, 'turn_start', { turnId: 't1' }),
    ])
    expect(card(resumed)).toMatchObject({ status: 'running' })
    expect(card(resumed)).not.toHaveProperty('interrupted')
    const ended = run(
      [ev(13, 'subagent_end', { id: 'task-5', result: '3 findings' })],
      resumed
    )
    expect(card(ended)).toMatchObject({ status: 'done', summary: '3 findings' })
    expect(card(ended)).not.toHaveProperty('interrupted')
  })

  it('keeps a subagent no turn owns running past the end of the turn it started in', () => {
    const state = run([
      ev(11, 'turn_start', { turnId: 't1' }),
      ev(12, 'subagent_start', { id: 'task-7', name: '/code-review' }),
      ev(13, 'done', { turnId: 't1' }),
    ])
    expect(
      state.messages
        .flatMap(m => m.parts ?? [])
        .find(p => p.kind === 'subagent')
    ).toMatchObject({ status: 'running' })
  })

  it("ends a turn's own subagent with the turn when it is stopped", () => {
    const state = run([
      ev(11, 'turn_start', { turnId: 't1' }),
      ev(12, 'subagent_start', { id: 'task-6', name: 'Audit', turnId: 't1' }),
      ev(13, 'error', { interrupted: true, turnId: 't1' }),
    ])
    expect(
      state.messages
        .flatMap(m => m.parts ?? [])
        .find(p => p.kind === 'subagent')
    ).toMatchObject({ status: 'failed', interrupted: true })
  })

  it('reads a call a stop cut off the way its record replays', () => {
    const live = run([
      ev(11, 'tool_start', {
        name: 'Bash',
        args: '{"command":"sleep 9"}',
        callId: 'c1',
      }),
      ev(12, 'error', { interrupted: true }),
    ])
    const [replayed] = historyToMessages([
      item('tool_call', {
        toolName: 'Bash',
        toolArgs: '{"command":"sleep 9"}',
        callId: 'c1',
      }),
      item('tool_result', {
        text: 'The user interrupted Bash before it finished.',
      }),
    ])
    const liveCall = live.messages
      .at(-1)
      ?.parts?.find(p => p.kind === 'tool_call')
    expect(liveCall).toMatchObject({
      status: 'ok',
      result: 'The user interrupted Bash before it finished.',
    })
    expect(replayed?.parts?.[0]).toMatchObject({
      status: liveCall?.status,
      result: liveCall?.result,
    })
  })

  it('replaces a call’s arguments a hook rewrote, so an edit keeps its diff', () => {
    const state = run([
      ev(11, 'tool_start', {
        name: 'EditFile',
        args: '{"path":"a.go","old_string":"a","new_string":"b"}',
      }),
      ev(12, 'tool_update', {
        name: 'EditFile',
        args: '{"path":"a.go","old_string":"a","new_string":"c"}',
      }),
    ])
    const call = state.streaming?.parts?.[0]
    expect(call?.kind === 'tool_call' && JSON.parse(call.args)).toEqual({
      path: 'a.go',
      old_string: 'a',
      new_string: 'c',
    })
  })

  it('pins the todo list TodoWrite carries, live and replayed, instead of drawing it, until every task is done', () => {
    const args = JSON.stringify({
      todos: [
        { content: 'Write the test', status: 'completed' },
        {
          content: 'Fix the bug',
          status: 'in_progress',
          activeForm: 'Fixing the bug',
        },
        { content: 'bogus', status: 'later' },
      ],
    })
    const expected = [
      { content: 'Write the test', status: 'completed' },
      {
        content: 'Fix the bug',
        status: 'in_progress',
        activeForm: 'Fixing the bug',
      },
    ]
    const allDone = JSON.stringify({
      todos: [
        { content: 'Write the test', status: 'completed' },
        { content: 'Fix the bug', status: 'completed' },
      ],
    })
    const write = (toolArgs: string) =>
      item('tool_call', { toolName: 'TodoWrite', toolArgs })

    const live = run([ev(11, 'tool_start', { name: 'TodoWrite', args })])
    expect(live.todos).toEqual(expected)
    expect(live.streaming).toBeNull()
    const next = (toolArgs: string) =>
      run([ev(12, 'tool_start', { name: 'TodoWrite', args: toolArgs })], live)
        .todos
    expect(next('{')).toEqual(expected)
    expect(next(allDone)).toEqual([])
    expect(next('{"todos":[]}')).toEqual([])

    const replayed = initialTranscript({
      status: 'idle',
      history: [
        write(args),
        item('tool_call', { toolName: 'Bash', toolArgs: '{"command":"ls"}' }),
        item('tool_result', { text: 'Todos have been modified successfully.' }),
        item('tool_result', { text: 'a b c' }),
        write('{'),
        item('tool_result', { text: 'Error: invalid arguments' }),
      ],
    })
    expect(replayed.todos).toEqual(expected)
    expect(replayed.messages.flatMap(m => m.parts ?? [])).toEqual([
      expect.objectContaining({ name: 'Bash', result: 'a b c' }),
    ])
    expect(
      initialTranscript({
        status: 'idle',
        history: [write(args), write(allDone)],
      }).todos
    ).toEqual([])
  })

  it('trims the blank lines a notice comes wrapped in, live and replayed', () => {
    expect(
      notice(run([ev(11, 'notice', { content: '\nhook said hi\n\n' })]))
    ).toEqual([{ kind: 'notice', text: 'hook said hi' }])
    expect(
      historyToMessages([item('notice', { text: '\nhook said hi\n' })])[0]
        ?.parts
    ).toEqual([{ kind: 'notice', text: 'hook said hi' }])
  })

  it('opens a continuing goal step to its goal and why, live and replayed', () => {
    const progress = {
      outcome: 'continuing',
      turns: 2,
      condition: 'tests pass',
      reason: 'one fails',
    }
    const goalNotice: GoalNotice = () => 'Goal not yet met… continuing'
    const live = run([ev(11, 'goal', { goalProgress: progress })], empty, {
      goalNotice,
      words,
    })
    const [replayed] = historyToMessages(
      [item('goal_progress', { text: JSON.stringify(progress) })],
      { goalNotice, words }
    )
    const detail = 'Goal: tests pass\n\nReason: one fails'
    expect(notice(live)).toEqual([
      { kind: 'notice', text: 'Goal not yet met… continuing', detail },
    ])
    expect(replayed?.parts).toEqual([
      { kind: 'notice', text: 'Goal not yet met… continuing', detail },
    ])
    const achieved = run(
      [ev(11, 'goal', { goalProgress: { ...progress, outcome: 'achieved' } })],
      empty,
      {
        goalNotice,
        words,
      }
    )
    expect(notice(achieved)[0]).not.toHaveProperty('detail')
  })

  it('picks the verb the terminal does for a finished turn', () => {
    // From Go's own formatting and hash of the same times.
    expect(turnVerb('2026-11-11T15:04:05.123456789-06:00')).toBe('churned')
    expect(turnVerb('2026-11-11T21:04:05Z')).toBe('brewed')
    expect(turnVerb('2026-01-02T03:04:05.5+05:30')).toBe('worked')
    expect(turnVerb('2026-11-11T15:04:05.12-06:00')).toBe('baked')
  })

  it('ends a turn nobody stopped with its line, live and replayed', () => {
    const turnEnd = { durationMs: 125_000, endedAt: '2026-11-11T21:04:05Z' }
    const live = run(
      [ev(11, 'chunk', { content: 'done' }), ev(12, 'done', { turnEnd })],
      empty,
      { words }
    )
    expect(live.messages.at(-1)?.parts?.at(-1)).toEqual({
      kind: 'notice',
      text: 'brewed for 125000ms',
      turnEnd: true,
    })
    const [replayed] = historyToMessages(
      [item('assistant', { text: 'done' }), item('turn_end', { turnEnd })],
      { words }
    )
    expect(replayed?.parts?.at(-1)).toEqual({
      kind: 'notice',
      text: 'brewed for 125000ms',
      turnEnd: true,
    })
  })

  it('notes what still runs on the last turn’s line alone, as the terminal does', () => {
    const turnEnd = { durationMs: 1000, endedAt: '2026-11-11T21:04:05Z' }
    const note = (line: string) => `${line} · 1 shell still running`
    const lastLine = (messages: ChatMessage[]) => messages.at(-1)?.parts?.at(-1)
    const live = run(
      [ev(11, 'chunk', { content: 'done' }), ev(12, 'done', { turnEnd })],
      empty,
      { words }
    ).messages
    const replayed = historyToMessages(
      [
        item('turn_end', { turnEnd }),
        item('assistant', { text: 'done' }),
        item('turn_end', { turnEnd }),
      ],
      { words }
    )
    for (const messages of [live, replayed]) {
      const noted = noteOnLastTurnEnd(messages, note)
      expect(lastLine(noted)).toMatchObject({
        text: 'brewed for 1000ms · 1 shell still running',
      })
      expect(noted.slice(0, -1)).toEqual(messages.slice(0, -1))
      expect(lastLine(messages)).toMatchObject({ text: 'brewed for 1000ms' })
      expect(noteOnLastTurnEnd(messages, null)).toBe(messages)
    }

    // A line still waiting on agents says so alone, and one something else followed is left as it was.
    const waiting = historyToMessages(
      [item('turn_end', { turnEnd: { ...turnEnd, pendingAgents: 1 } })],
      { words }
    )
    expect(noteOnLastTurnEnd(waiting, note)).toBe(waiting)
    const followed = run(
      [
        ev(11, 'chunk', { content: 'done' }),
        ev(12, 'done', { turnEnd }),
        ev(13, 'notice', { content: 'Compacted', recorded: true }),
      ],
      empty,
      { words }
    ).messages
    expect(noteOnLastTurnEnd(followed, note)).toBe(followed)
  })

  it('reads a turn left waiting on background agents as waiting until a later turn ends with none', () => {
    const waiting = {
      durationMs: 1000,
      endedAt: '2026-11-11T21:04:05Z',
      pendingAgents: 2,
    }
    const done = { durationMs: 1000, endedAt: '2026-11-11T21:09:05Z' }
    const lines = (history: PwCodeHistoryItem[]) =>
      historyToMessages(history, { words }).flatMap(m =>
        (m.parts ?? []).map(p => p.kind === 'notice' && p.text)
      )
    expect(lines([item('turn_end', { turnEnd: waiting })])).toEqual([
      'Waiting for 2 background agents',
    ])
    expect(
      lines([
        item('turn_end', { turnEnd: waiting }),
        item('turn_end', { turnEnd: done }),
      ])
    ).toEqual(['brewed for 1000ms', expect.stringMatching(/ for 1000ms$/)])
  })

  it('numbers a replayed edit’s diff from the line its record names, as live does', () => {
    const [replayed] = historyToMessages([
      item('tool_call', {
        toolName: 'EditFile',
        toolArgs: '{"path":"a.go"}',
        startLine: 31,
      }),
      item('tool_result', { text: 'ok' }),
    ])
    expect(replayed?.parts?.[0]).toMatchObject({
      kind: 'tool_call',
      startLine: 31,
    })
  })
})

describe('turn ends', () => {
  const turnEnd = { durationMs: 94_000, endedAt: '2026-11-06T23:18:00Z' }

  it('records where the feed last ended a main turn with its line', () => {
    let state = initialTranscript({
      status: 'idle',
      history: [item('assistant', { text: 'Done.' }), item('turn_end')],
      lastSeq: 2,
    })
    expect(state.turnEndSeq).toBeUndefined()
    state = applyStreamEvent(
      state,
      ev(3, 'chunk', { content: 'Stopping.' })
    ).state
    state = applyStreamEvent(state, ev(4, 'done')).state
    expect(state.turnEndSeq).toBeUndefined()
    state = applyStreamEvent(state, ev(5, 'chunk', { content: 'Done.' })).state
    state = applyStreamEvent(state, ev(6, 'done', { turnEnd })).state
    expect(state.turnEndSeq).toBe(6)
    state = applyStreamEvent(state, ev(7, 'notice', { content: 'saved' })).state
    expect(state.turnEndSeq).toBe(6)
    expect(
      applyStreamEvent(state, ev(6, 'done', { turnEnd })).state.turnEndSeq
    ).toBe(6)
  })
})

describe('what the transcript UI draws', () => {
  const empty: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 10,
    turnEnded: true,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }
  const run = (
    events: PwCodeStreamEvent[],
    options: Parameters<typeof applyStreamEvent>[2] = {}
  ) => events.reduce((s, e) => applyStreamEvent(s, e, options).state, empty)
  const words: TranscriptWords = {
    goalDetail: () => null,
    turnEnd: () => '',
    planAnswer: (path, opened) => (opened ? `Opened ${path}` : path),
    deliveryLine: n => `${n.failed ? 'failed' : 'done'}: ${n.description}`,
    allowDirectory: d => `allow ${d.path}`,
    mainConversation: 'Main',
    skillActivated: s => `Activated ${s.source} skill`,
    scheduledRun: () => '',
  }
  const png = { mime: 'image/png', data: 'AAAA' }

  it('shows the pictures a call returned, live and replayed', () => {
    const live = run([
      ev(11, 'tool_start', { name: 'ReadFile', args: '{"path":"a.png"}' }),
      ev(12, 'images', { images: [png] }),
    ])
    expect(live.streaming?.parts?.at(-1)).toMatchObject({
      kind: 'image',
      images: [{ previewUrl: 'data:image/png;base64,AAAA' }],
    })
    const [replayed] = historyToMessages([
      item('tool_call', { toolName: 'ReadFile', toolArgs: '{"path":"a.png"}' }),
      item('tool_result', { text: 'Read image', images: [png] }),
    ])
    expect(replayed?.parts?.map(p => p.kind)).toEqual(['tool_call', 'image'])
  })

  it('keeps an edit to the plan file behind its row, as the terminal folds it', () => {
    const plan = '{"path":"plans/rollout.md","old_string":"a","new_string":"b"}'
    const live = run([
      ev(11, 'tool_start', { name: 'EditFile', args: plan, callId: 'c1' }),
    ])
    expect(live.streaming?.parts?.[0]).toMatchObject({ foldDiff: true })
    const [replayed] = historyToMessages([
      item('tool_call', {
        toolName: 'WriteFile',
        toolArgs: '{"path":"PLAN.md"}',
      }),
      item('tool_call', {
        toolName: 'EditFile',
        toolArgs: '{"path":"src/a.md"}',
      }),
    ])
    expect(replayed?.parts?.[0]).toMatchObject({ foldDiff: true })
    expect(replayed?.parts?.[1]).not.toHaveProperty('foldDiff')
  })

  it('marks arguments a hook rewrote', () => {
    const state = run([
      ev(11, 'tool_start', {
        name: 'Bash',
        args: '{"command":"rm"}',
        callId: 'c1',
      }),
      ev(12, 'tool_update', {
        name: 'Bash',
        args: '{"command":"ls"}',
        callId: 'c1',
      }),
    ])
    expect(state.streaming?.parts?.[0]).toMatchObject({
      args: '{"command":"ls"}',
      argsRewritten: true,
    })
  })

  it('names what a decision was on', () => {
    const decision = {
      callId: 'c1',
      by: 'auto-reviewer' as const,
      status: 'approved' as const,
      at: '2026-11-11T12:00:00Z',
      action: 'ls /scratch',
    }
    const state = run([
      ev(11, 'tool_start', { name: 'Bash', args: '{}', callId: 'c1' }),
      ev(12, 'decision', { decision }),
    ])
    expect(state.streaming?.parts?.[0]).toMatchObject({
      decision: { action: 'ls /scratch' },
    })
  })

  it('counts the reviews under way in the main conversation until each is decided or the turn ends', () => {
    const review = (
      seq: number,
      callId: string,
      status: 'reviewing' | 'approved'
    ) =>
      ev(seq, 'decision', {
        decision: {
          callId,
          by: 'auto-reviewer',
          status,
          at: '2026-11-11T12:00:00Z',
        },
      })
    let state = run([
      ev(11, 'chunk', { content: 'working' }),
      review(12, 'c1', 'reviewing'),
      review(13, 'c2', 'reviewing'),
    ])
    expect(reviewingCount(state)).toBe(2)
    state = applyStreamEvent(state, review(14, 'c1', 'approved')).state
    expect(reviewingCount(state)).toBe(1)
    state = applyStreamEvent(state, ev(15, 'done')).state
    expect(reviewingCount(state)).toBe(0)
  })

  it('shows a subagent’s reviews on its card, and ignores a review start that comes after its verdict', () => {
    const review = (
      seq: number,
      callId: string,
      status: 'reviewing' | 'denied'
    ) =>
      ev(seq, 'subagent_decision', {
        id: 'task-1',
        decision: {
          callId,
          by: 'auto-reviewer',
          status,
          at: '2026-11-11T12:00:00Z',
        },
      })
    let state = run([
      ev(11, 'subagent_start', { id: 'task-1', name: 'Audit' }),
      review(12, 'c1', 'reviewing'),
    ])
    expect(state.streaming?.parts?.[0]).toMatchObject({ reviewing: 1 })
    state = applyStreamEvent(state, review(13, 'c2', 'denied')).state
    state = applyStreamEvent(state, review(14, 'c2', 'reviewing')).state
    expect(state.streaming?.parts?.[0]).toMatchObject({ reviewing: 1 })
    state = applyStreamEvent(state, review(15, 'c1', 'denied')).state
    expect(state.streaming?.parts?.[0]).toMatchObject({ reviewing: 0 })
  })

  it('says a stop cut a subagent off', () => {
    const state = run([
      ev(11, 'subagent_start', { id: 'task-1', name: 'Audit' }),
      ev(12, 'subagent_end', {
        id: 'task-1',
        isError: true,
        interrupted: true,
        result: '3 tool uses',
      }),
    ])
    expect(state.streaming?.parts?.[0]).toMatchObject({
      status: 'failed',
      interrupted: true,
    })
  })

  it.each([
    ['background launch', 'Started background subagent task-1 (Audit).'],
    [
      'subagent Send now moved to the background',
      'The user sent a message while subagent task-1 (Audit) ran, so it moved to the background and keeps working.',
    ],
  ])('replays a %s as a launch, not as a finished child', (_, text) => {
    const [replayed] = historyToMessages([
      item('tool_call', {
        toolName: 'Task',
        toolArgs: '{"description":"Audit"}',
      }),
      item('tool_result', { text }),
    ])
    const part = replayed?.parts?.[0]
    expect(part).toMatchObject({
      kind: 'subagent',
      status: 'running',
      background: true,
    })
    expect(part).not.toHaveProperty('summary')
  })

  it('words a background report in the reader’s language, live and replayed', () => {
    const notice =
      '[Background subagent task-1 (Audit) failed after 41s]\nNo access.'
    const live = run(
      [
        ev(11, 'subagent_start', {
          id: 'task-1',
          name: 'Audit',
          background: true,
        }),
        ev(12, 'subagent_delivered', { id: 'task-1', notice }),
      ],
      { words }
    )
    expect(live.streaming?.parts?.at(-1)).toEqual({
      kind: 'notice',
      text: 'failed: Audit',
      detail: 'No access.',
    })
    const [replayed] = historyToMessages([item('notice', { text: notice })], {
      words,
    })
    expect(replayed?.parts).toEqual([
      { kind: 'notice', text: 'failed: Audit', detail: 'No access.' },
    ])
  })

  it('says a /plan open put the plan in an editor', () => {
    const [opened] = historyToMessages(
      [item('plan_view', { toolName: '/plan open', text: 'plans/a.md' })],
      { words }
    )
    expect(opened?.commandAnswer).toEqual({ text: 'Opened plans/a.md' })
  })
})

describe('recap events', () => {
  it('shows a recap written after the turn ended, without opening a turn', () => {
    let state = applyStreamEvent(
      initialTranscript({ status: 'idle', history: [], lastSeq: 0 }),
      ev(1, 'chunk', { content: 'Done.' })
    ).state
    state = applyStreamEvent(state, ev(2, 'done')).state
    state = applyStreamEvent(
      state,
      ev(3, 'recap', { content: 'Adding a session recap; next, run tests.' }),
      { recapNotice }
    ).state
    expect(state.streaming).toBeNull()
    // It joins the reply it follows, as a read of the history draws it.
    expect(state.messages.map(m => m.parts)).toEqual([
      [
        { kind: 'text', text: 'Done.' },
        {
          kind: 'notice',
          text: 'Recap: Adding a session recap; next, run tests.',
        },
      ],
    ])
    expect(state.cursor).toBe(3)
    expect(liveSessionStatus('idle', state)).toBe('idle')
  })
})

describe('session notices', () => {
  const idleState = () =>
    initialTranscript({ status: 'idle', history: [], lastSeq: 0 })

  it('shows a change made between turns without opening a turn', () => {
    const state = applyStreamEvent(
      idleState(),
      ev(1, 'notice', { content: 'Model: o:p/next', recorded: true })
    ).state
    expect(state.streaming).toBeNull()
    expect(state.messages.map(m => m.parts)).toEqual([
      [{ kind: 'notice', text: 'Model: o:p/next' }],
    ])
    expect(liveSessionStatus('idle', state)).toBe('idle')
  })

  it('puts a change made mid-reply above the reply, where the session files it', () => {
    let state = applyStreamEvent(
      idleState(),
      ev(1, 'tool_start', { name: 'Bash', args: '{}' })
    ).state
    state = applyStreamEvent(
      state,
      ev(2, 'tool_end', { name: 'Bash', result: 'ok' })
    ).state
    state = applyStreamEvent(
      state,
      ev(3, 'chunk', { content: 'Reading the parser.' })
    ).state
    state = applyStreamEvent(
      state,
      ev(4, 'notice', {
        content: 'Model: o:p/next (applies after this turn)',
        recorded: true,
      })
    ).state
    expect(state.streaming?.parts?.map(p => p.kind)).toEqual([
      'tool_call',
      'notice',
      'text',
    ])
  })

  it('places a warning the session filed above the reply, as a warning', () => {
    let state = applyStreamEvent(
      idleState(),
      ev(1, 'chunk', { content: 'Reading the parser.' })
    ).state
    state = applyStreamEvent(
      state,
      ev(2, 'warning', { content: 'mcp github: refused', recorded: true })
    ).state
    expect(state.streaming?.parts).toEqual([
      { kind: 'warning', text: 'mcp github: refused' },
      expect.objectContaining({ kind: 'text' }),
    ])
  })

  it("keeps a turn's own notice where the turn showed it", () => {
    let state = applyStreamEvent(
      idleState(),
      ev(1, 'chunk', { content: 'Partial answer', turnId: 't1' })
    ).state
    state = applyStreamEvent(
      state,
      ev(2, 'notice', {
        content: '\n*Response interrupted.*\n',
        recorded: true,
        turnId: 't1',
      })
    ).state
    expect(state.streaming?.parts?.map(p => p.kind)).toEqual(['text', 'notice'])
  })

  it('reads a filed warning back from the history as a warning', () => {
    expect(
      historyToMessages([
        item('user', { text: 'hi' }),
        item('warning', { text: 'hooks: bad matcher' }),
      ]).at(-1)?.parts
    ).toEqual([{ kind: 'warning', text: 'hooks: bad matcher' }])
  })

  // An older daemon names no reply, so what the model says after a note is a reply of its own from its first word.
  it('keeps the words after a note whole under an older daemon, after a line filed while a retry had taken all back', () => {
    let state = idleState()
    for (const frame of [
      ev(1, 'user_message', { content: 'map the routes', turnId: 't1' }),
      ev(2, 'chunk', { content: 'The rou', turnId: 't1' }),
      ev(3, 'retract', { turnId: 't1' }),
      ev(4, 'notice', { content: 'Model changed to: large', recorded: true }),
      ev(5, 'user_note', { content: 'and the tests', turnId: 't1' }),
      ev(6, 'chunk', { content: 'There are', turnId: 't1' }),
      ev(7, 'chunk', { content: ' 21.', turnId: 't1' }),
    ]) {
      state = applyStreamEvent(state, frame).state
    }
    expect(state.streaming?.parts).toEqual([
      { kind: 'text', text: 'There are 21.' },
    ])
    state = applyStreamEvent(state, ev(8, 'retract', { turnId: 't1' })).state
    expect(state.streaming?.parts).toEqual([])
  })

  // A wake that leaves the wait as it was ends with no line, so the reply ends with its words.
  it('keeps a request a subagent asks between turns, and a line filed after it, below the words of the reply they follow under an older daemon', () => {
    const approval = {
      id: 'ap1',
      kind: 'confirm' as const,
      createdAt: '2026-12-01T10:00:00Z',
      tool: 'Bash',
      command: 'ls',
      agent: 'Map routes',
      subagentId: 'task-2',
    }
    const history = [
      item('user', { text: 'map the routes' }),
      item('assistant', { text: 'Started two agents.' }),
      item('notice', { text: 'checked in' }),
      item('assistant', { text: 'Still waiting on both.' }),
    ]
    const read = initialTranscript({
      status: 'awaiting_approval',
      lastSeq: 5,
      history,
      approvals: [approval],
    })
    const line = { kind: 'notice', text: 'Model changed to: large' }
    const after = applyStreamEvent(
      read,
      ev(6, 'notice', { content: line.text, recorded: true })
    ).state
    expect(after.streaming?.parts).toEqual([
      { kind: 'text', text: 'Started two agents.' },
      { kind: 'notice', text: 'checked in' },
      { kind: 'text', text: 'Still waiting on both.' },
      expect.objectContaining({ kind: 'approval', id: 'ap1' }),
      line,
    ])
    const lines = (state: TranscriptState) =>
      state.streaming?.parts?.filter(p => p.kind !== 'approval')
    expect(
      lines(
        initialTranscript({
          status: 'awaiting_approval',
          lastSeq: 6,
          history: [...history, item('notice', { text: line.text })],
          approvals: [approval],
        })
      )
    ).toEqual(lines(after))
  })

  it("keeps the words of the reply a wake goes on with when the wake's first words are taken back, read as it starts while a subagent's request waits, under an older daemon", () => {
    const read = initialTranscript({
      status: 'awaiting_approval',
      turnId: 't2',
      lastSeq: 5,
      history: [
        item('user', { text: 'map the routes' }),
        item('assistant', { text: 'Still waiting on both.' }),
      ],
      approvals: [
        {
          id: 'ap1',
          kind: 'confirm',
          createdAt: '2026-12-01T10:00:00Z',
          agent: 'Map routes',
          subagentId: 'task-2',
        },
      ],
    })
    let state = applyStreamEvent(
      read,
      ev(6, 'chunk', { content: 'One is', turnId: 't2' })
    ).state
    state = applyStreamEvent(state, ev(7, 'retract', { turnId: 't2' })).state
    expect(state.streaming?.parts).toEqual([
      { kind: 'text', text: 'Still waiting on both.' },
      expect.objectContaining({ kind: 'approval', id: 'ap1' }),
    ])
  })
})

describe('a skill started with /name', () => {
  const words: TranscriptWords = {
    goalDetail: () => null,
    turnEnd: () => '',
    planAnswer: path => path,
    deliveryLine: () => '',
    allowDirectory: d => `allow ${d.path}`,
    mainConversation: 'Main',
    skillActivated: s =>
      `Activated ${s.source ?? 'unknown'} skill ${s.name}${s.untrusted ? ', untrusted' : ''}`,
    scheduledRun: () => '',
  }
  const activated = '⚡ activated skill /deploy · project skill'

  it('hangs its activation under the message that started it, as /compact’s answer hangs', () => {
    const [prompt, reply] = historyToMessages(
      [
        item('user', { text: '/deploy staging' }),
        item('notice', { text: activated }),
        item('assistant', { text: 'Deploying.' }),
      ],
      { words }
    )
    expect(prompt).toMatchObject({
      role: 'user',
      content: '/deploy staging',
      commandAnswer: { text: 'Activated project skill deploy' },
    })
    expect(reply?.parts).toEqual([{ kind: 'text', text: 'Deploying.' }])
  })

  it('hangs it under the message when it arrives after the reply began streaming', () => {
    const state = [
      ev(1, 'user_message', { content: '/deploy', turnId: 't1' }),
      ev(2, 'chunk', { content: 'Deploying.', turnId: 't1' }),
      ev(3, 'notice', {
        content: `${activated} · shell and grants disabled until trusted (/skills trust deploy)`,
        recorded: true,
        turnId: 't1',
      }),
    ].reduce(
      (s, e) => applyStreamEvent(s, e, { words }).state,
      initialTranscript({ status: 'idle', history: [], lastSeq: 0 })
    )
    expect(state.messages.at(-1)?.commandAnswer).toEqual({
      text: 'Activated project skill deploy, untrusted',
    })
    expect(state.streaming?.parts?.map(p => p.kind)).toEqual(['text'])
  })

  // skillActivationFeedback's test in cmd/cli/cmd/code/skills_test.go holds the same lines.
  it('reads every line the session writes for one', () => {
    for (const [line, said] of [
      [
        '⚡ activated skill /deploy · user skill',
        'Activated user skill deploy',
      ],
      [
        '⚡ activated skill /deploy · built-in skill',
        'Activated built-in skill deploy',
      ],
      [
        '⚡ activated skill /deploy · unknown source',
        'Activated unknown skill deploy',
      ],
      [
        '⚡ activated skill /deploy · project skill · shell and grants disabled until trusted (/skills trust deploy)',
        'Activated project skill deploy, untrusted',
      ],
    ] as const) {
      const [prompt] = historyToMessages(
        [item('user', { text: '/deploy' }), item('notice', { text: line })],
        { words }
      )
      expect(prompt?.commandAnswer).toEqual({ text: said })
    }
  })

  it('shows the session’s own line with no words to say it in', () => {
    const line = '⚡ activated skill /deploy · unknown source'
    const [prompt] = historyToMessages([
      item('user', { text: '/deploy' }),
      item('notice', { text: line }),
    ])
    expect(prompt?.commandAnswer).toEqual({ text: line })
  })

  it('leaves the line in the reply when no /name message started the skill', () => {
    for (const text of ['ship it', '/deploy-all', '/deployer now']) {
      const messages = historyToMessages(
        [item('user', { text }), item('notice', { text: activated })],
        { words }
      )
      expect(messages[0]?.commandAnswer).toBeUndefined()
      expect(messages[1]?.parts).toEqual([{ kind: 'notice', text: activated }])
    }
  })
})

describe('a cleared session', () => {
  const fresh: TranscriptState = {
    messages: [],
    streaming: null,
    cursor: 0,
    turnEnded: true,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: null,
  }

  it('drops the conversation it replaced, replayed ahead of the frame naming it', () => {
    const opts = { sessionId: 'new' }
    let state = fresh
    for (const e of [
      ev(1, 'user_message', { content: 'old prompt' }),
      ev(2, 'chunk', { content: 'old reply' }),
      ev(3, 'done'),
    ]) {
      state = applyStreamEvent(state, e, opts).state
    }
    const cleared = applyStreamEvent(
      state,
      ev(4, 'cleared', { newId: 'new' }),
      opts
    )
    expect(cleared.state.messages).toEqual([])
    expect(cleared.state.cursor).toBe(4)
    expect(cleared.effects).toEqual([])

    const next = applyStreamEvent(
      cleared.state,
      ev(5, 'user_message', { content: 'hi' }),
      opts
    )
    expect(next.state.messages.map(m => m.content)).toEqual(['hi'])
  })

  it('still follows a clear that moves the page to another session', () => {
    const { effects } = applyStreamEvent(
      fresh,
      ev(1, 'cleared', { newId: 'other' }),
      {
        sessionId: 'old',
      }
    )
    expect(effects).toEqual([{ type: 'cleared', newId: 'other' }])
  })
})

describe('replayed clears', () => {
  it('does not follow a clear that predates the session on screen', () => {
    const seeded: TranscriptState = {
      messages: [],
      streaming: null,
      cursor: 0,
      turnEnded: true,
      queued: [],
      steered: [],
      notes: [],
      turnStartedAt: null,
      seededSeq: 40,
    }
    const opts = { sessionId: 'third' }
    // Replayed: the clear into the second session, then the clear into this one.
    const older = applyStreamEvent(
      seeded,
      ev(10, 'cleared', { newId: 'second' }),
      opts
    )
    expect(older.effects).toEqual([])
    const own = applyStreamEvent(
      older.state,
      ev(30, 'cleared', { newId: 'third' }),
      opts
    )
    expect(own.effects).toEqual([])
    // A clear after the page loaded still moves it along.
    const later = applyStreamEvent(
      own.state,
      ev(41, 'cleared', { newId: 'fourth' }),
      opts
    )
    expect(later.effects).toEqual([{ type: 'cleared', newId: 'fourth' }])
  })
})

describe('a subagent’s frames', () => {
  it('reads a turn prompted on it as a turn of its own', () => {
    expect(
      subagentFrame(
        ev(12, 'chunk', { id: 'task-1', turnId: 'c1', content: 'hi' }),
        'task-1'
      )
    ).toEqual(ev(12, 'chunk', { turnId: 'c1', content: 'hi' }))
  })

  it('reads a note it was handed as a note', () => {
    expect(
      subagentFrame(
        ev(12, 'subagent_user_note', { id: 'task-1', content: 'skip it' }),
        'task-1'
      )
    ).toEqual(ev(12, 'user_note', { content: 'skip it' }))
  })

  it('asks for its history when the task it was given moves on', () => {
    for (const type of ['subagent_start', 'subagent_action', 'subagent_end']) {
      expect(subagentFrame(ev(12, type, { id: 'task-1' }), 'task-1')).toBe(
        'refetch'
      )
    }
  })

  it('pins the list it writes in its own view, leaving the main conversation’s as it was', () => {
    const plan = (content: string) => ({
      toolName: 'TodoWrite',
      toolArgs: JSON.stringify({ todos: [{ content, status: 'in_progress' }] }),
    })
    const main = initialTranscript({
      status: 'running',
      history: [item('tool_call', plan('Plan the change'))],
    })
    const { toolName: name, toolArgs: args } = plan('Map the routes')
    const frame = ev(12, 'tool_start', {
      id: 'task-1',
      turnId: 'c1',
      name,
      args,
    })
    expect(applyStreamEvent(main, frame).state.todos).toEqual([
      { content: 'Plan the change', status: 'in_progress' },
    ])
    const own = subagentFrame(frame, 'task-1')
    if (!own || own === 'refetch') {
      throw new Error('a turn prompted on the subagent is its own')
    }
    const sub = initialTranscript({ status: 'running', history: [] })
    expect(applyStreamEvent(sub, own).state.todos).toEqual([
      { content: 'Map the routes', status: 'in_progress' },
    ])
  })

  it('leaves the main conversation’s and other subagents’ frames out', () => {
    expect(subagentFrame(ev(12, 'chunk', { content: 'main' }), 'task-1')).toBe(
      null
    )
    expect(
      subagentFrame(ev(12, 'chunk', { id: 'task-2', content: 'x' }), 'task-1')
    ).toBe(null)
    expect(
      subagentFrame(ev(12, 'subagent_action', { id: 'task-2' }), 'task-1')
    ).toBe(null)
  })

  it('keeps only the approvals it asked for', () => {
    const asks = (subagentId?: string) =>
      ev(12, 'approval_request', {
        approval: {
          id: 'ap-1',
          kind: 'confirm',
          createdAt: '2026-11-13T10:00:00Z',
          ...(subagentId ? { subagentId } : {}),
        },
      })
    expect(subagentFrame(asks('task-1'), 'task-1')).toEqual(asks('task-1'))
    expect(subagentFrame(asks('task-2'), 'task-1')).toBe(null)
    expect(subagentFrame(asks(), 'task-1')).toBe(null)
    const resolved = ev(13, 'approval_resolved', { approvalId: 'ap-1' })
    expect(subagentFrame(resolved, 'task-1')).toBe(resolved)
  })

  it('draws an approval it asked for in its own reply, not the main conversation’s', () => {
    let child = initialTranscript({ status: 'running', history: [] })
    for (const frame of [
      ev(1, 'chunk', {
        id: 'task-1',
        turnId: 'c1',
        content: 'Checking.',
        replyId: 'r_child',
      }),
      ev(2, 'approval_request', {
        turnId: 'c1',
        replyId: 'msg_main',
        approval: {
          id: 'ap-1',
          kind: 'confirm',
          createdAt: '2026-11-13T10:00:00Z',
          tool: 'Bash',
          command: 'ls',
          subagentId: 'task-1',
        },
      }),
    ]) {
      const own = subagentFrame(frame, 'task-1')
      if (own && own !== 'refetch') {
        child = applyStreamEvent(child, own).state
      }
    }
    expect(child.messages.map(m => m.id)).toEqual([])
    expect(child.streaming?.id).toBe('a:r_child')
    expect(child.streaming?.parts?.map(p => p.kind)).toEqual([
      'text',
      'approval',
    ])
  })

  describe('whose view a frame reaches', () => {
    const asks = (id: string, subagentId?: string) =>
      ev(12, 'approval_request', {
        approval: {
          id,
          kind: 'confirm',
          createdAt: '2026-11-13T10:00:00Z',
          ...(subagentId ? { subagentId } : {}),
        },
      })
    const resolved = (approvalId: string) =>
      ev(13, 'approval_resolved', { approvalId })

    it('names the subagent a frame streams under, and none for the main conversation’s', () => {
      const asked = new Map<string, string>()
      expect(subagentOfFrame(ev(12, 'chunk', { id: 'task-1' }), asked)).toBe(
        'task-1'
      )
      expect(
        subagentOfFrame(ev(12, 'subagent_end', { id: 'task-2' }), asked)
      ).toBe('task-2')
      expect(subagentOfFrame(ev(12, 'chunk', { content: 'x' }), asked)).toBe(
        undefined
      )
      expect(subagentOfFrame(ev(0, 'chunk', { id: 'task-1' }), asked)).toBe(
        undefined
      )
    })

    it('names every subagent for a gap in the feed', () => {
      expect(subagentOfFrame(ev(12, 'replay_truncated'), new Map())).toBe('')
    })

    it('names the one that asked for an approval, and again once it is answered', () => {
      const asked = new Map<string, string>()
      expect(subagentOfFrame(asks('ap-1', 'task-1'), asked)).toBe('task-1')
      expect(subagentOfFrame(asks('ap-2'), asked)).toBe(undefined)
      expect(subagentOfFrame(resolved('ap-1'), asked)).toBe('task-1')
      expect(subagentOfFrame(resolved('ap-2'), asked)).toBe(undefined)
      expect(asked.size).toBe(0)
    })

    it('names every subagent for an answer to an approval asked before the feed was followed', () => {
      expect(subagentOfFrame(resolved('ap-9'), new Map())).toBe('')
    })
  })
})

describe('subagentSessionDetail', () => {
  it('seeds a running subagent as a turn in flight, from when its run began', () => {
    const seeded = initialTranscript(
      subagentSessionDetail({
        id: 'task-1',
        status: 'running',
        startedAt: '2026-11-13T10:00:00Z',
        history: [
          item('user', { text: 'Map the routes', fromMain: true }),
          item('assistant', { text: 'Reading.' }),
        ],
        lastSeq: 40,
      })
    )
    expect(turnRunning(seeded)).toBe(true)
    expect(seeded.turnStartedAt).toBe('2026-11-13T10:00:00Z')
    expect(seeded.cursor).toBe(40)
  })

  it('seeds a finished subagent with nothing running', () => {
    const seeded = initialTranscript(
      subagentSessionDetail({
        id: 'task-1',
        status: 'done',
        startedAt: '2026-11-13T10:00:00Z',
        history: [item('assistant', { text: 'Done.' })],
        lastSeq: 40,
      })
    )
    expect(turnRunning(seeded)).toBe(false)
    expect(seeded.streaming).toBeNull()
  })

  it('shows the approval a subagent waits on', () => {
    const seeded = initialTranscript(
      subagentSessionDetail({
        id: 'task-1',
        status: 'running',
        approvals: [
          {
            id: 'ap-1',
            kind: 'confirm',
            createdAt: '2026-11-13T10:00:00Z',
            command: 'git push',
            subagentId: 'task-1',
          },
        ],
        lastSeq: 40,
      })
    )
    expect(pendingApprovals(seeded).map(p => p.id)).toEqual(['ap-1'])
  })

  it('draws an approval it waits on in its own reply, not under the main conversation’s', () => {
    const asked = {
      id: 'ap-1',
      kind: 'confirm' as const,
      createdAt: '2026-11-13T10:00:00Z',
      command: 'git push',
      subagentId: 'task-1',
      replyId: 'msg_main',
    }
    const seeded = initialTranscript(
      subagentSessionDetail({
        id: 'task-1',
        status: 'running',
        approvals: [asked],
        lastSeq: 40,
      })
    )
    const own = subagentFrame(
      ev(41, 'approval_request', { approval: asked, replyId: 'msg_main' }),
      'task-1'
    )
    const live =
      own && own !== 'refetch'
        ? applyStreamEvent(
            initialTranscript({ status: 'running', history: [] }),
            own
          ).state
        : null
    expect(live?.streaming?.id).not.toBe('a:msg_main')
    expect(seeded.streaming?.id).not.toBe('a:msg_main')
    expect(pendingApprovals(seeded).map(p => p.id)).toEqual(['ap-1'])
  })
})
