import type { ChatMessage, SubagentNotice } from '@parallelworks/ui/ai/headless'
import { describe, expect, it } from 'vitest'
import {
  appendShellRun,
  applyStreamEvent,
  historyToMessages,
  initialTranscript,
  joinHistoryPages,
  liveSessionStatus,
  pendingApprovals,
  prependHistory,
  reduceHistoryPage,
  settlesTurns,
  type TranscriptState,
} from './transcript'
import type {
  PwCodeAllowedDirectory,
  PwCodeHistoryItem,
  PwCodeSessionDetail,
  PwCodeStreamEvent,
  PwCodeTurnEnd,
} from './types'

const options = {
  compactionNotice: { command: 'Compacted', automatic: 'Compacted it' },
  recapNotice: (recap: string) => `Recap: ${recap}`,
  words: {
    goalDetail: () => null,
    turnEnd: (te: PwCodeTurnEnd, _verb: string, waiting: boolean) =>
      `worked for ${te.durationMs}ms${waiting ? ', waiting' : ''}`,
    planAnswer: (path: string) => path,
    deliveryLine: (n: SubagentNotice) => n.description,
    allowDirectory: (d: PwCodeAllowedDirectory) => d.path,
    mainConversation: 'Main',
    skillActivated: () => 'skill on',
    scheduledRun: () => 'scheduled',
  },
}

const item = (
  kind: PwCodeHistoryItem['kind'],
  rest: Partial<PwCodeHistoryItem> = {}
): PwCodeHistoryItem => ({ kind, ...rest })

const skillLine = (name: string) =>
  `⚡ activated skill /${name} · project skill`

const ranLs = '<shell-input>ls</shell-input><shell-stdout>a</shell-stdout>'

// A small deterministic PRNG, so a failure names the seed that found it.
function random(seed: number) {
  let s = seed >>> 0
  const next = () => {
    s = (s + 0x6d2b79f5) >>> 0
    let t = s
    t = Math.imul(t ^ (t >>> 15), t | 1)
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61)
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
  return {
    below: (n: number) => Math.floor(next() * n),
    chance: (p: number) => next() < p,
  }
}

/** A session's history as a machine records it: turns of a prompt and a reply
 *  of thoughts, text and calls, some left waiting on background agents. From
 *  the turn `upgradedAt` on, items name their reply as the daemon names it: a
 *  prompt or a ! run begins one, a typed command ends it, and the rest join
 *  it. Turns an older pw recorded before then name nothing. */
function history(seed: number, upgradedAt?: number): PwCodeHistoryItem[] {
  const r = random(seed)
  const out: PwCodeHistoryItem[] = []
  let call = 0
  const turns = 2 + r.below(6)
  const upgraded = r.below(turns + 1)
  let named = false
  let reply: string | undefined
  const joins = (
    kind: PwCodeHistoryItem['kind'],
    rest: Partial<PwCodeHistoryItem> = {}
  ) => {
    reply ??= `r_${out.length}`
    out.push(item(kind, named ? { ...rest, replyId: reply } : rest))
  }
  const opens = (rest: Partial<PwCodeHistoryItem>, id: string) => {
    reply = id
    out.push(item('user', named ? { ...rest, replyId: id } : rest))
  }
  const prompt = (rest: Partial<PwCodeHistoryItem>) => {
    const id = `msg_${out.length}`
    opens(named ? { ...rest, messageId: id } : rest, id)
  }
  for (let turn = 0; turn < turns; turn++) {
    named = turn >= (upgradedAt ?? upgraded)
    if (r.chance(0.15)) {
      prompt({ text: '/tidy', turnId: `t${turn}` })
      joins('notice', { text: skillLine('tidy') })
    } else if (r.chance(0.1)) {
      prompt({ text: 'wake', scheduled: { taskId: 'k' } })
    } else {
      prompt({ text: `ask ${turn}`, turnId: `t${turn}` })
    }
    for (let step = 0, steps = r.below(12); step < steps; step++) {
      switch (r.below(9)) {
        case 0:
          joins('thinking', { text: `plan ${step}`, durationMs: 9 })
          break
        case 1:
        case 2: {
          const calls = 1 + r.below(3)
          for (let c = 0; c < calls; c++) {
            joins('tool_call', {
              toolName: r.chance(0.2) ? 'Task' : 'Bash',
              toolArgs: `{"command":"ls ${call}","description":"d${call}"}`,
              callId: `c${call++}`,
            })
          }
          for (let c = 0; c < calls; c++) {
            joins('tool_result', { text: `out ${c}` })
          }
          break
        }
        case 3:
          joins('tool_call', {
            toolName: 'TodoWrite',
            toolArgs: `{"todos":[{"content":"step ${step}","status":"pending"}]}`,
          })
          joins('tool_result', { text: 'ok' })
          break
        case 4:
          joins('notice', { text: `note ${step}` })
          break
        case 5:
          joins('warning', { text: `careful ${step}` })
          break
        case 6:
          opens(
            {
              text: `<shell-input>ls</shell-input><shell-stdout>${step}</shell-stdout>`,
            },
            `run_${out.length}`
          )
          break
        case 7:
          reply = undefined
          out.push(item('compaction', { toolName: '/compact', text: '# Sum' }))
          break
        default:
          joins('assistant', { text: `said ${turn}.${step}` })
      }
    }
    if (r.chance(0.8)) {
      joins('turn_end', {
        turnEnd: {
          durationMs: turn,
          endedAt: '2026-12-01T10:00:00Z',
          ...(r.chance(0.4) ? { pendingAgents: 2 } : {}),
        },
      })
    }
    if (r.chance(0.2)) {
      joins('recap', { text: `recap ${turn}` })
    }
  }
  return out
}

/** Where a machine may start a page: every call before it has its result. */
function cleanStarts(items: PwCodeHistoryItem[]): number[] {
  const starts: number[] = []
  let open = 0
  items.forEach((it, at) => {
    if (open === 0 && it.kind !== 'tool_result' && at > 0) {
      starts.push(at)
    }
    if (it.kind === 'tool_call') {
      open++
    } else if (it.kind === 'tool_result') {
      open = Math.max(open - 1, 0)
    }
  })
  return starts
}

function cuts(seed: number, items: PwCodeHistoryItem[]): number[] {
  const r = random(seed * 31 + 7)
  return cleanStarts(items).filter(() => r.chance(0.35))
}

const all = (state: TranscriptState) => [
  ...state.messages,
  ...(state.streaming ? [state.streaming] : []),
]

const unsplit = (id: string) => id.replace(/~+$/, '')

/** The end of `items` from `at` as a machine answers it, idle or mid-turn, with what else `read` says. */
const tail = (
  items: PwCodeHistoryItem[],
  at: number,
  running: boolean,
  read: Partial<PwCodeSessionDetail> = {}
): PwCodeSessionDetail => ({
  status: running ? 'running' : 'idle',
  ...(running ? { turnId: 'live' } : {}),
  lastSeq: 50,
  ...read,
  history: items.slice(at),
  historyStart: at,
})

/** The page of `items` from `start` up to `end`, as it is prepended to what follows it. */
const page = (items: PwCodeHistoryItem[], start: number, end: number) => ({
  start,
  ...reduceHistoryPage(items.slice(start, end), {
    ...options,
    historyStart: start,
    settledLater: settlesTurns(items.slice(end)),
  }),
})

/** The end, then each page above it, as a reader scrolling up loads them. */
function scrolledUp(
  items: PwCodeHistoryItem[],
  boundaries: number[],
  running: boolean,
  read: Partial<PwCodeSessionDetail> = {}
): TranscriptState {
  const starts = [0, ...boundaries]
  let state = initialTranscript(
    tail(items, starts.at(-1) ?? 0, running, read),
    options
  )
  for (let i = starts.length - 2; i >= 0; i--) {
    state = prependHistory(
      state,
      page(items, starts[i] ?? 0, starts[i + 1] ?? items.length)
    )
  }
  return state
}

/** The end read again under the pages above it it had loaded, as a read after a gap in the feed draws it. */
function readUnderPages(
  items: PwCodeHistoryItem[],
  boundaries: number[],
  running: boolean,
  read: Partial<PwCodeSessionDetail> = {}
): TranscriptState {
  const starts = [0, ...boundaries]
  const above = joinHistoryPages(
    starts
      .slice(0, -1)
      .map((start, i) => page(items, start, starts[i + 1] ?? items.length))
  )
  return initialTranscript(tail(items, starts.at(-1) ?? 0, running, read), {
    ...options,
    above,
  })
}

/** A reply the pages split, drawn back as one message: under the name its halves share, which the lowest keeps, or else the first's. */
function joined(messages: TranscriptState['messages']) {
  const out: TranscriptState['messages'] = []
  for (const m of messages) {
    const prev = out.at(-1)
    if (m.continues && prev && m.historyIndex !== undefined) {
      out[out.length - 1] = {
        ...prev,
        id: unsplit(prev.id) === unsplit(m.id) ? unsplit(m.id) : prev.id,
        historyIndex: m.historyIndex,
        parts: [...(prev.parts ?? []), ...(m.parts ?? [])],
      }
    } else {
      const { continues: _, ...rest } = m
      out.push(rest)
    }
  }
  return out
}

// PROPERTY_SEEDS runs more sessions, as a search for a rare failure does.
const SEEDS = Array.from(
  { length: Number(process.env['PROPERTY_SEEDS']) || 300 },
  (_, i) => i + 1
)

describe('a history read a page at a time', () => {
  it('reduces, page by page from the end, to the whole history cut where the pages start', () => {
    for (const seed of SEEDS) {
      const items = history(seed)
      const boundaries = cuts(seed, items)
      for (const running of [false, true]) {
        const whole = historyToMessages(items, {
          ...options,
          boundaries,
          finalizeOpen: !running,
        })
        expect(
          all(scrolledUp(items, boundaries, running)),
          `seed ${seed}`
        ).toEqual(whole)
        expect(
          all(readUnderPages(items, boundaries, running)),
          `seed ${seed}`
        ).toEqual(whole)
      }
    }
  })

  it('names every message apart when the machine names its replies, page by page from an end named by its items', () => {
    let apart = 0
    for (const seed of SEEDS) {
      const items = history(seed, 0)
      const boundaries = cuts(seed, items)
      for (const running of [false, true]) {
        const ids = all(scrolledUp(items, boundaries, running)).map(m => m.id)
        expect(new Set(ids).size, `seed ${seed}`).toBe(ids.length)
        const first = ids[0] ?? ''
        expect(unsplit(first), `seed ${seed}`).toMatch(/^[ua]:msg_0$/)
        // A reply's half above a page start takes a ~ for each half below it.
        const below =
          ids.filter(id => unsplit(id) === unsplit(first)).length - 1
        expect(first, `seed ${seed}`).toBe(
          `${unsplit(first)}${'~'.repeat(below)}`
        )
        apart += ids.filter(id => id.endsWith('~')).length
      }
    }
    // Some ends begin partway through a reply whose start a page above holds.
    expect(apart).toBeGreaterThan(0)
  })

  it('splits a reply only where a page starts, marking the half that continues it', () => {
    for (const seed of SEEDS) {
      const items = history(seed)
      // A skill's line hangs under its /name, which a page between the two leaves apart.
      const boundaries = cuts(seed, items).filter(
        at => !items[at]?.text?.startsWith('⚡')
      )
      const cut = historyToMessages(items, { ...options, boundaries })
      expect(joined(cut), `seed ${seed}`).toEqual(
        historyToMessages(items, options)
      )
    }
  })

  it('names every message from where a page starts alike, whether the page above is loaded or not', () => {
    for (const seed of SEEDS) {
      const items = history(seed)
      const boundaries = cuts(seed, items)
      const whole = historyToMessages(items, { ...options, boundaries })
      for (const [i, at] of boundaries.entries()) {
        const end = historyToMessages(items.slice(at), {
          ...options,
          historyStart: at,
          boundaries: boundaries.slice(i + 1),
        })
        const same = whole.slice(whole.length - end.length)
        const named = `seed ${seed} at ${at}`
        expect(
          end.map(m => m.id),
          named
        ).toEqual(same.map(m => m.id))
        expect(end.slice(1), named).toEqual(same.slice(1))
        // Whether the first continues a reply is the page above's to say: a
        // reply that does is never taken for one that does not.
        const [first, known] = [end[0], same[0]]
        if (known?.continues) {
          expect(first, named).toEqual(known)
        } else if (first) {
          const { continues: _, ...rest } = first
          expect(rest, named).toEqual(known)
        }
      }
    }
  })

  it("draws an automatic compaction's line in the reply it cut, where the feed drew it, a page starting there or not", () => {
    const items = [
      item('user', { text: 'map the routes', messageId: 'p', replyId: 'p' }),
      item('compaction', { text: '# Sum', replyId: 'p' }),
      item('assistant', { text: 'There are 21.', replyId: 'p' }),
    ]
    const live = applyStreamEvent(
      initialTranscript(
        { status: 'running', turnId: 't1', history: items.slice(0, 1) },
        options
      ),
      {
        seq: 1,
        type: 'notice',
        content: 'Compacted',
        recorded: true,
        replyId: 'p',
      },
      options
    ).state
    expect(all(live).map(m => m.id)).toEqual(['u:p', 'a:p'])
    expect(historyToMessages(items, options).map(m => m.id)).toEqual([
      'u:p',
      'a:p',
    ])
    expect(joined(all(scrolledUp(items, [1], false))).map(m => m.id)).toEqual([
      'u:p',
      'a:p',
    ])
  })

  it('takes a reply that begins at a page start for one of its own when the reply open above it is another', () => {
    const items = [
      item('user', { text: 'ship it' }),
      item('assistant', { text: 'shipped' }),
      item('assistant', { text: 'step one', replyId: 'r1' }),
      item('assistant', { text: 'step two', replyId: 'r1' }),
    ]
    const whole = historyToMessages(items, { ...options, boundaries: [2] })
    expect(whole.map(m => [m.id, !!m.continues])).toEqual([
      ['h-u-0', false],
      ['h-a-1', false],
      ['a:r1', false],
    ])
    expect(all(scrolledUp(items, [2], false))).toEqual(whole)
    expect(all(readUnderPages(items, [2], false))).toEqual(whole)
    const split = historyToMessages(items, { ...options, boundaries: [3] })
    expect(split.map(m => [m.id, !!m.continues])).toEqual([
      ['h-u-0', false],
      ['h-a-1', false],
      ['a:r1~', false],
      ['a:r1', true],
    ])
    expect(all(scrolledUp(items, [3], false))).toEqual(split)
  })
  it('draws a reply that crosses where a page starts as two that continue one another', () => {
    const items = [
      item('user', { text: 'map the routes' }),
      item('assistant', { text: 'Looking.' }),
      item('tool_call', { toolName: 'Bash', toolArgs: '{}', callId: 'c1' }),
      item('tool_result', { text: 'routes.go' }),
      item('assistant', { text: 'Found them.' }),
      item('tool_call', { toolName: 'Bash', toolArgs: '{}', callId: 'c2' }),
      item('tool_result', { text: '21' }),
      item('assistant', { text: 'There are 21.' }),
    ]
    const end = initialTranscript(tail(items, 4, false), options)
    expect(end.messages).toMatchObject([{ id: 'h-a-4', continues: true }])
    const state = prependHistory(end, {
      start: 0,
      ...reduceHistoryPage(items.slice(0, 4), { ...options, historyStart: 0 }),
    })
    expect(all(state)).toEqual(all(scrolledUp(items, [4], false)))
    expect(state.messages.map(m => [m.id, !!m.continues])).toEqual([
      ['h-u-0', false],
      ['h-a-1', false],
      ['h-a-4', true],
    ])
    expect(state.messages[2]).toBe(end.messages[0])
  })

  it('keeps a closing tool result as the branch point of a continued reply', () => {
    const items = [
      item('user', { text: 'list files' }),
      item('assistant', { text: 'Looking.' }),
      item('tool_call', { toolName: 'Bash', callId: 'c1' }),
      item('tool_result', { callId: 'c1', text: 'routes.go' }),
    ]
    const { messages } = scrolledUp(items, [2], false)
    expect(messages.at(-1)).toMatchObject({ continues: true, historyIndex: 3 })
    expect(joined(messages).at(-1)).toMatchObject({
      id: 'h-a-1',
      historyIndex: 3,
      parts: [{ kind: 'text' }, { kind: 'tool_call', result: 'routes.go' }],
    })
  })

  it('takes back the guess that a page starts partway through a reply once the page above says it does not', () => {
    const items = [
      item('user', { text: 'first' }),
      item('assistant', { text: 'One.' }),
      item('user', { text: 'second' }),
      item('assistant', { text: 'Two.' }),
    ]
    const end = initialTranscript(tail(items, 3, false), options)
    expect(end.messages[0]).toMatchObject({ id: 'h-a-3', continues: true })
    const state = scrolledUp(items, [3], false)
    expect(state.messages.map(m => [m.id, !!m.continues])).toEqual([
      ['h-u-0', false],
      ['h-a-1', false],
      ['h-u-2', false],
      ['h-a-3', false],
    ])
  })

  it('leaves a skill’s line apart from its /name when a page starts between them', () => {
    const items = [
      item('user', { text: '/tidy' }),
      item('notice', { text: skillLine('tidy') }),
      item('assistant', { text: 'Tidied.' }),
    ]
    expect(historyToMessages(items, options)[0]).toMatchObject({
      commandAnswer: { text: 'skill on' },
    })
    const state = scrolledUp(items, [1], false)
    expect(state.messages[0]).not.toHaveProperty('commandAnswer')
    expect(state.messages[1]).toMatchObject({
      id: 'h-a-1',
      parts: [
        { kind: 'notice', text: skillLine('tidy') },
        { kind: 'text', text: 'Tidied.' },
      ],
    })
    expect(all(state)).toEqual(
      historyToMessages(items, { ...options, boundaries: [1] })
    )
  })

  it('says a turn above still waits on its agents only while no later turn has ended without them', () => {
    const waiting = item('turn_end', {
      turnEnd: {
        durationMs: 1,
        endedAt: '2026-12-01T10:00:00Z',
        pendingAgents: 1,
      },
    })
    const settled = item('turn_end', {
      turnEnd: { durationMs: 2, endedAt: '2026-12-01T10:01:00Z' },
    })
    const text = (state: TranscriptState) =>
      state.messages.flatMap(m =>
        (m.parts ?? []).map(p => 'text' in p && p.text)
      )
    const items = [
      item('user', { text: 'go' }),
      waiting,
      item('user', { text: 'again' }),
      item('assistant', { text: 'Done.' }),
    ]
    expect(text(scrolledUp(items, [2], false))).toContain(
      'worked for 1ms, waiting'
    )
    const later = [...items, settled]
    expect(text(scrolledUp(later, [2], false))).toContain('worked for 1ms')
    expect(text(scrolledUp(later, [2], false))).not.toContain(
      'worked for 1ms, waiting'
    )
  })

  it('leaves the reply streaming and the feed’s place as they were when a page arrives after many frames', () => {
    const items = [
      item('user', { text: 'first' }),
      item('assistant', { text: 'One.' }),
      item('user', { text: 'second' }),
      item('assistant', { text: 'Working.' }),
    ]
    let state = initialTranscript(tail(items, 2, true), options)
    for (let seq = 51; seq < 300; seq++) {
      state = applyStreamEvent(
        state,
        { seq, type: 'chunk', content: '.', turnId: 'live' },
        options
      ).state
    }
    const streaming = state.streaming
    const after = prependHistory(state, {
      start: 0,
      ...reduceHistoryPage(items.slice(0, 2), { ...options, historyStart: 0 }),
    })
    expect(after.streaming).toBe(streaming)
    expect(after.cursor).toBe(299)
    expect(after.messages.map(m => m.id)).toEqual(['h-u-0', 'h-a-1', 'h-u-2'])
    expect(after.messages[2]).toBe(state.messages[0])
  })

  it('prepends a page once, however often it is handed over', () => {
    const items = [
      item('user', { text: 'first' }),
      item('assistant', { text: 'One.' }),
      item('user', { text: 'second' }),
    ]
    const page = {
      start: 0,
      ...reduceHistoryPage(items.slice(0, 2), { ...options, historyStart: 0 }),
    }
    const once = prependHistory(
      initialTranscript(tail(items, 2, false), options),
      page
    )
    expect(prependHistory(once, page)).toBe(once)
    expect(once.start).toBe(0)
  })

  it('joins many pages looking at each message a few times, not once per page below it', () => {
    let looks = 0
    const pages = Array.from({ length: 100 }, (_, p) => {
      const at = p * 4
      const reduced = reduceHistoryPage(
        [
          item('assistant', { text: 'and more', replyId: `r${p - 1}` }),
          item('user', { text: 'ask', messageId: `r${p}`, replyId: `r${p}` }),
          item('assistant', { text: 'said', replyId: `r${p}` }),
        ],
        { ...options, historyStart: at }
      )
      return {
        start: at,
        ...reduced,
        messages: reduced.messages.map(
          m =>
            new Proxy(m, {
              get: (target, key) => {
                if (key === 'id') {
                  looks++
                }
                return Reflect.get(target, key)
              },
            })
        ),
      }
    })
    const joined = joinHistoryPages(pages)
    expect(joined?.messages.at(-1)?.id).toBe('a:r99')
    expect(joined?.messages.filter(m => m.id === 'a:r50~')).toHaveLength(1)
    expect(looks).toBeLessThan(pages.length * 3 * 10)
  })
})

const delivered = (n: number) =>
  `[Background subagent task-${n} (Map routes) completed]\nThere are ${n}.\n(pass task-${n} as task_id for follow-up work in the same context)`

// A stopped agent's notice, which the model is told and no window draws.
const stopped = (n: number) =>
  `[Background command b${n} (Map routes) was stopped by the user]\n(use BashOutput with bash_id b${n} to read its output)`

/** A session as a page watching it draws it from the feed, with the history
 *  the machine records, step by step. The machine names each reply as the
 *  daemon does: a prompt, a note, a ! run or a goal step's hidden prompt begins
 *  one, a typed command ends it, and every other record and the frames drawn
 *  with it join the last. A request's thought and words are recorded only once
 *  it ends, so a read while it streams serves them after the history, naming
 *  the turn streaming them; a line filed meanwhile is recorded ahead of them,
 *  and a compaction a turn's first request forces, ahead of its prompt. A read
 *  mid-batch serves the results it holds naming no reply, and a request, the
 *  turn's own or a subagent's asked as a turn runs or between turns, can wait
 *  across reads. A rewind takes a prompt and what followed it out of the
 *  history, and its undo puts them back, each under the names it had. The page
 *  reads the session again where it would: after a command, whose record only
 *  a read brings, after a rewind or its undo, and now and then besides.
 *  History an older pw recorded can come first. */
// The turn's own frames, on which the daemon leaves out a reply the feed named last.
const turnFrames = new Set([
  'chunk',
  'reasoning',
  'retract',
  'tool_start',
  'tool_end',
])

// What a read draws as the feed did: each row's name and the words, lines and calls in it. A request's card is left
// out, since a read can't say where among the reply's parts the feed drew it, and finds only those still waiting: a
// reply with nothing else in it is left out once its requests are answered, as is one a retried request took
// everything back from until it writes again. So is whether a turn's line still waits, which a read knows of turns
// after it.
const drawnRows = (messages: ChatMessage[]) =>
  messages.flatMap(m => {
    const parts = (m.parts ?? []).flatMap(p =>
      p.kind === 'approval'
        ? []
        : [`${p.kind}:${'text' in p ? p.text.replace(/, waiting$/, '') : ''}`]
    )
    const waits = m.parts?.some(p => p.kind === 'approval' && !p.resolved)
    return m.role === 'assistant' && parts.length === 0 && !waits
      ? []
      : [[m.id, ...parts].join(' ')]
  })

const rows = (state: TranscriptState) =>
  drawnRows([...all(state), ...state.notes])

const named = (lines: string[]) => lines.map(line => line.split(' ')[0])

function watched(seed: number) {
  const r = random(seed * 17 + 3)
  const items: PwCodeHistoryItem[] = r.chance(0.3)
    ? history(seed, Number.POSITIVE_INFINITY)
    : []
  let seq = 0
  let running: string | undefined
  let turns = 0
  let calls = 0
  const seen = {
    rereadsMidTurn: 0,
    rereadsMidReply: 0,
    lateRuns: 0,
    unnamedResults: 0,
    goalSteps: 0,
    compactions: 0,
    firstRequestCompactions: 0,
    unlinedEnds: 0,
    waitingRequests: 0,
    waitingTurnRequests: 0,
    midTurnSubagentRequests: 0,
    rewinds: 0,
    undoneRewinds: 0,
    retries: 0,
  }
  // The reply the feed named last, which, as the daemon does, it leaves out of the frames after it until it changes.
  let feedReply: string | undefined
  // Results the batch running holds until it joins the conversation, which a read meanwhile serves naming no reply.
  const settled = new Set<PwCodeHistoryItem>()
  // The request streaming: its thought and words so far, which reach the history once it ends, in the reply they named.
  let thought = ''
  let words = ''
  let speaking: string | undefined
  // A subagent's requests still waiting.
  const waiting: NonNullable<PwCodeSessionDetail['approvals']> = []
  const streamed = (): PwCodeHistoryItem[] => {
    const turnId = running
    return turnId && speaking
      ? [
          ...(thought
            ? [item('thinking', { text: thought, replyId: speaking, turnId })]
            : []),
          ...(words
            ? [item('assistant', { text: words, replyId: speaking, turnId })]
            : []),
        ]
      : []
  }
  const detail = (): PwCodeSessionDetail => ({
    status: waiting.length ? 'awaiting_approval' : running ? 'running' : 'idle',
    ...(running ? { turnId: running } : {}),
    ...(feedReply ? { replyId: feedReply } : {}),
    ...(waiting.length ? { approvals: [...waiting] } : {}),
    history: [
      ...items.map(it => {
        if (!settled.has(it)) {
          return it
        }
        seen.unnamedResults++
        const { replyId: _held, ...result } = it
        return result
      }),
      ...streamed(),
    ],
    lastSeq: seq,
  })
  let state = initialTranscript(detail(), options)
  // The page waits on every request the daemon waits on, wherever it was asked, and reads as waiting while one does.
  const waitsAlike = () => {
    const label = `seed ${seed} at ${seq}`
    expect(
      pendingApprovals(state)
        .map(p => p.id)
        .sort(),
      label
    ).toEqual(waiting.map(w => w.id).sort())
    expect(
      liveSessionStatus(running ? 'running' : 'idle', state) ===
        'awaiting_approval',
      label
    ).toBe(waiting.length > 0)
  }
  const reread = () => {
    state = initialTranscript(detail(), options)
    if (running) {
      seen.rereadsMidTurn++
    }
    if (thought || words) {
      seen.rereadsMidReply++
    }
    waitsAlike()
  }
  // A read with nothing new to bring draws every row the feed drew, under the same names and with the same words.
  const sometimesReread = () => {
    waitsAlike()
    if (r.chance(0.1)) {
      const drawn = rows(state)
      reread()
      expect(rows(state), `seed ${seed} at ${seq}`).toEqual(drawn)
    }
  }

  let reply: string | undefined
  // The reply a recorded command names for what follows it, before anything is drawn in it.
  let next: string | undefined
  let fresh = 0
  // Replies no drawn message opens: a goal step's, and one begun where the last reply was never named.
  const unopened = new Set<string>()
  // Replies a read draws something in besides a request.
  const visible = new Set<string>()
  // Replies the history holds something drawn in, which a retry can't take back.
  const kept = new Set<string>()
  const current = () => {
    if (reply === undefined && next === undefined) {
      unopened.add(`r${fresh}`)
    }
    reply ??= next ?? `r${fresh++}`
    next = undefined
    return reply
  }
  // A frame the session sends outside the turn names none.
  const send = (
    type: string,
    rest: Partial<PwCodeStreamEvent> = {},
    turnless = false
  ) => {
    seq += 1
    const { replyId, ...frame } = rest
    const repeated = !frame.id && replyId === feedReply && turnFrames.has(type)
    if (!frame.id && replyId) {
      feedReply = replyId
    }
    const ev = {
      seq,
      type,
      ...(running && !turnless ? { turnId: running } : {}),
      ...frame,
      ...(replyId && !repeated ? { replyId } : {}),
    }
    state = applyStreamEvent(state, ev, options).state
  }
  const drawn = (
    type: string,
    rest: Partial<PwCodeStreamEvent> = {},
    turnless = false
  ) => send(type, { ...rest, replyId: current() }, turnless)
  const joins = (
    kind: PwCodeHistoryItem['kind'],
    rest: Partial<PwCodeHistoryItem> = {}
  ) => {
    visible.add(current())
    kept.add(current())
    items.push(item(kind, { ...rest, replyId: current() }))
  }
  const opens = (rest: Partial<PwCodeHistoryItem>, id: string) => {
    reply = id
    items.push(item('user', { ...rest, replyId: id }))
  }
  // The request ends, and the history records what it said.
  const recorded = () => {
    const said = speaking
    if (said && thought) {
      items.push(item('thinking', { text: thought, replyId: said }))
    }
    if (said && words) {
      items.push(item('assistant', { text: words, replyId: said }))
    }
    if (said && (thought || words)) {
      kept.add(said)
    }
    thought = ''
    words = ''
    speaking = undefined
  }
  const streams = (
    type: 'reasoning' | 'chunk',
    content: string,
    reads = true
  ) => {
    speaking = current()
    visible.add(speaking)
    spoke = true
    drawn(type, { content })
    if (type === 'reasoning') {
      thought += content
    } else {
      words += content
    }
    if (reads) {
      sometimesReread()
    }
  }
  // A retried request takes back what it said, and only that: the page then draws what a read of the history draws.
  const retry = () => {
    drawn('retract')
    thought = ''
    words = ''
    expect(rows(state), `seed ${seed} at ${seq}`).toEqual(
      rows(initialTranscript(detail(), options))
    )
    seen.retries++
  }
  // A turn's own line comes between its requests; the session's, which names no turn, can come as one streams.
  const line = (type: 'notice' | 'warning', session = false) => {
    if (!session) {
      recorded()
    }
    const text = `${type} ${seq}`
    drawn(type, { content: text, recorded: true }, session)
    joins(type, { text })
  }
  const delivery = () => {
    const notice = delivered(seq)
    drawn('subagent_delivered', { id: 'task-1', notice })
    joins('notice', { text: notice })
  }
  const approval = (rest: { callId?: string; subagentId?: string }) => {
    const id = `ap_${seq}`
    const request = {
      id,
      kind: 'confirm' as const,
      createdAt: '2026-12-01T10:00:00Z',
      tool: 'Bash',
      command: 'ls',
      ...(rest.subagentId ? { agent: 'Map routes' } : {}),
      ...rest,
      replyId: current(),
    }
    drawn('approval_request', { approval: request })
    if (rest.subagentId && r.chance(0.5)) {
      waiting.push(request)
      seen.waitingRequests++
      return
    }
    // The turn's own request holds its call until it is answered, which a read can come before.
    if (!rest.subagentId && r.chance(0.5)) {
      waiting.push(request)
      sometimesReread()
      waiting.splice(waiting.indexOf(request), 1)
      seen.waitingTurnRequests++
    }
    send('approval_resolved', { approvalId: id })
  }
  const answer = () => {
    const request = waiting.shift()
    if (request) {
      send('approval_resolved', { approvalId: request.id })
    }
  }

  // Where each prompt a rewind goes back to was recorded, and the reply the daemon would draw in next before it.
  type Checkpoint = {
    at: number
    reply: string | undefined
    next: string | undefined
  }
  const checkpoints: Checkpoint[] = []
  // What the last rewind took, which its undo brings back, and the rows the page drew of it.
  let undone:
    | (Omit<Checkpoint, 'at'> & {
        items: PwCodeHistoryItem[]
        checkpoints: Checkpoint[]
        rows: string[]
      })
    | undefined
  // A rewind goes back to before a prompt, which a read draws no more of, and the daemon goes on in the reply before it.
  // The page reads the session again, keeping every row above the prompt as it drew it.
  const rewind = () => {
    const point = checkpoints[r.below(checkpoints.length)]
    if (!point || running || waiting.length > 0) {
      return
    }
    const drawn = rows(state)
    undone = {
      items: [...items],
      checkpoints: [...checkpoints],
      reply,
      next,
      rows: drawn,
    }
    items.splice(point.at)
    checkpoints.splice(checkpoints.indexOf(point))
    reply = point.reply
    next = point.next
    send('history_changed', {}, true)
    reread()
    const kept = rows(state)
    expect(kept.length, `seed ${seed} at ${seq}`).toBeLessThan(drawn.length)
    expect(kept, `seed ${seed} at ${seq}`).toEqual(drawn.slice(0, kept.length))
    seen.rewinds++
  }
  // Its undo brings back the conversation it took, which a read draws as the page drew it before.
  const undo = () => {
    if (!undone || running || waiting.length > 0) {
      return
    }
    items.splice(0, items.length, ...undone.items)
    checkpoints.splice(0, checkpoints.length, ...undone.checkpoints)
    reply = undone.reply
    next = undone.next
    send('history_changed', {}, true)
    reread()
    expect(rows(state), `seed ${seed} at ${seq}`).toEqual(undone.rows)
    undone = undefined
    seen.undoneRewinds++
  }

  // A wake that delivers nothing new can end with no line, though not with nothing said; a turn a message started
  // always gets one.
  let woken = false
  let spoke = false
  const begin = () => {
    running = `t${turns++}`
    woken = false
    spoke = false
    const id = `msg_${seq}`
    switch (r.below(10)) {
      case 0: {
        const scheduled = { taskId: 'nightly' }
        send('user_message', { content: 'check', messageId: id, scheduled })
        opens({ text: 'check', messageId: id, scheduled }, id)
        return
      }
      case 1: {
        // A note a stopped turn left leads the next off, recorded ahead of its prompt.
        const note = `note_${seq}`
        send('user_message', { content: 'ask', messageId: id })
        send('user_note', { content: 'also', messageId: note, before: id })
        opens({ text: 'also', messageId: note }, note)
        opens({ text: 'ask', messageId: id }, id)
        return
      }
      case 7: {
        // A result delivered as the turn begins, recorded ahead of its prompt.
        const notice = delivered(seq)
        send('user_message', { content: 'ask', messageId: id })
        drawn('subagent_delivered', { id: 'task-1', notice, before: id })
        joins('notice', { text: notice })
        opens({ text: 'ask', messageId: id }, id)
        return
      }
      case 8: {
        // The first request overflows, and the compaction that makes room runs before the prompt reaches the history:
        // its line goes in the reply it cut, ahead of the prompt.
        send('user_message', { content: `ask ${turns}`, messageId: id })
        const cut = reply ?? next
        if (cut) {
          reply = cut
          next = undefined
          send('notice', {
            content: 'Compacted it',
            recorded: true,
            replyId: cut,
            before: id,
          })
          items.push(item('compaction', { text: '# Sum', replyId: cut }))
          seen.firstRequestCompactions++
        }
        opens({ text: `ask ${turns}`, messageId: id }, id)
        return
      }
      case 2:
        send('user_message', { content: '/tidy', messageId: id })
        opens({ text: '/tidy', messageId: id }, id)
        drawn('notice', { content: skillLine('tidy'), recorded: true })
        joins('notice', { text: skillLine('tidy') })
        return
      case 3:
      case 4:
        // A turn no message started: a wake goes on with the reply before it, and a goal's next step begins its own
        // under a prompt nobody is shown.
        send('turn_start')
        woken = true
        if (r.chance(0.5)) {
          reply = `goal_${seq}`
          unopened.add(reply)
          seen.goalSteps++
          woken = false
        } else if (r.chance(0.3)) {
          // Delivered to the model alone, as a stopped agent's notice is.
          items.push(item('notice', { text: stopped(seq), replyId: current() }))
        }
        return
      default:
        checkpoints.push({ at: items.length, reply, next })
        send('user_message', { content: `ask ${turns}`, messageId: id })
        opens({ text: `ask ${turns}`, messageId: id }, id)
    }
  }

  const step = () => {
    switch (r.below(12)) {
      case 0:
        // A thought comes before the words of its request.
        if (!words) {
          streams('reasoning', 'plan')
          streams('reasoning', ' more')
        }
        return
      case 1:
        // Taken back and written again, as when a request is retried: a read meanwhile serves none of it.
        streams('chunk', 'sai')
        retry()
        sometimesReread()
        streams('chunk', 'said')
        return
      case 10:
        // A request retried wherever the turn is: after a thought, a line or a call, or before it says anything. Taking
        // back all of a reply no drawn message opens would leave a read nowhere to place a request waiting in it.
        if (reply && unopened.has(reply) && !kept.has(reply)) {
          return
        }
        retry()
        return
      case 2: {
        recorded()
        const ids = Array.from({ length: 1 + r.below(3) }, () => `c${calls++}`)
        const args = '{"command":"ls"}'
        for (const callId of ids) {
          drawn('tool_start', { name: 'Bash', args, callId })
          joins('tool_call', { toolName: 'Bash', toolArgs: args, callId })
        }
        sometimesReread()
        if (r.chance(0.3)) {
          approval(ids[0] ? { callId: ids[0] } : {})
        }
        const shot = { mime: 'image/png', data: 'iVBORw0KGgo=' }
        for (const callId of ids) {
          // A call's pictures, a frame that names no reply.
          const images = r.chance(0.2) ? [shot] : undefined
          if (images) {
            send('images', { callId, images })
          }
          drawn('tool_end', { name: 'Bash', callId, result: 'a.txt' })
          joins('tool_result', { text: 'a.txt', ...(images ? { images } : {}) })
          const result = items.at(-1)
          if (result) {
            settled.add(result)
          }
          sometimesReread()
        }
        settled.clear()
        return
      }
      case 9:
        // A background subagent asks between the turn's requests, and its request can outlive the turn.
        recorded()
        approval({ subagentId: 'task-1' })
        seen.midTurnSubagentRequests++
        return
      case 8:
        // An automatic compaction between requests, whose line a read draws in the reply it cut, which the turn goes on with.
        recorded()
        drawn('notice', { content: 'Compacted it', recorded: true })
        joins('compaction', { text: '# Sum' })
        seen.compactions++
        return
      case 3:
        line('notice')
        return
      case 4:
        // Filed while a request streams, the session's line is recorded ahead of what it says.
        line('warning', true)
        return
      case 5:
        // Delivered where the next request begins.
        recorded()
        delivery()
        return
      case 6: {
        // A note steered into the turn, handed to the model where it next asks: after a request, which draws something
        // in a reply no drawn message opened first.
        if (reply && unopened.has(reply) && !visible.has(reply)) {
          return
        }
        recorded()
        const note = `note_${seq}`
        send('user_note', { content: 'and the tests', messageId: note })
        opens({ text: 'and the tests', messageId: note }, note)
        return
      }
      default:
        streams('chunk', 'sai')
        streams('chunk', 'd')
    }
  }

  const work = () => {
    for (let i = 0, n = r.below(6); i < n; i++) {
      step()
      sometimesReread()
    }
  }

  const end = () => {
    const lined = !woken || r.chance(0.6)
    if (!lined && !spoke) {
      streams('chunk', 'nothing new')
    }
    recorded()
    if (r.chance(0.85)) {
      // A turn whose line would repeat the wait the one before it showed ends with none.
      const turnEnd = {
        durationMs: 1,
        endedAt: '2026-12-01T10:00:00Z',
        ...(r.chance(0.3) ? { pendingAgents: 1 } : {}),
      }
      drawn('done', lined ? { turnEnd } : {})
      if (lined) {
        joins('turn_end', { turnEnd })
      } else {
        seen.unlinedEnds++
      }
    } else {
      drawn('error', { content: 'model unavailable' })
      joins('error', { text: 'model unavailable' })
    }
    running = undefined
    woken = false
  }

  const between = () => {
    switch (r.below(11)) {
      case 0: {
        // A ! run this page ran; the machine records it, then starts the reply that reads its output.
        const run = `run_${items.length}`
        opens({ text: ranLs }, run)
        if (!r.chance(0.6)) {
          state = appendShellRun(state, 'ls', 'a', run)
          return
        }
        if (r.chance(0.4)) {
          // The reply's frames can reach the page before the run's answer, which a read in between holds already.
          running = `t${turns++}`
          send('turn_start')
          streams('chunk', 'one file', false)
          state = appendShellRun(state, 'ls', 'a', run)
          seen.lateRuns++
        } else {
          state = appendShellRun(state, 'ls', 'a', run)
          running = `t${turns++}`
          send('turn_start')
        }
        work()
        end()
        return
      }
      case 1:
        line('notice')
        return
      case 2:
        line('warning')
        return
      case 3:
        delivery()
        return
      case 4:
        drawn('recap', { content: 'Shipped.' })
        joins('recap', { text: 'Shipped.' })
        return
      case 5:
        // A background subagent's request, in the reply drawn last or the one a command named after it.
        if (reply !== undefined || next !== undefined) {
          approval({ subagentId: 'task-1' })
        }
        return
      case 6: {
        // A recorded command names the reply that follows it; a /compact's line, which no message records, names none.
        const recorded = r.below(3)
        const command = [
          item('goal_view', { toolName: '/goal', text: 'Goal: ship' }),
          item('user', {
            text: '<command-input>/status</command-input>\n<command-stdout>Model: test</command-stdout>',
          }),
          item('compaction', { toolName: '/compact', text: '# Sum' }),
        ][recorded]
        if (command) {
          reply = undefined
          next = recorded < 2 ? `r${fresh++}` : undefined
          items.push(next ? { ...command, replyId: next } : command)
          reread()
        }
        return
      }
      case 7:
        answer()
        return
      case 9:
        rewind()
        return
      case 10:
        undo()
        return
      default:
    }
  }

  for (let i = 0, n = 2 + r.below(6); i < n; i++) {
    for (let j = 0, m = r.below(3); j < m; j++) {
      between()
      sometimesReread()
    }
    begin()
    sometimesReread()
    work()
    // The session can be read while its last turn still runs.
    if (i < n - 1 || r.chance(0.7)) {
      end()
      sometimesReread()
    }
  }
  // A read of the end alone can't place a request waiting in a reply above it, so the pages are read with none.
  while (waiting.length > 0) {
    answer()
  }
  return { state, items, running: !!running, detail: detail(), seen }
}

describe('a session streamed live and read again', () => {
  it('names and orders its rows alike live and read again, whole and a page at a time', () => {
    let split = 0
    const seen: Record<string, number> = {}
    for (const seed of SEEDS) {
      const session = watched(seed)
      const label = `seed ${seed}`
      const live = rows(session.state)
      expect(rows(initialTranscript(session.detail, options)), label).toEqual(
        live
      )
      // A skill's line hangs under its /name, which a page between the two leaves apart.
      const boundaries = cuts(seed, session.items).filter(
        at => !session.items[at]?.text?.startsWith('⚡')
      )
      const { history: recorded, historyStart: _, ...read } = session.detail
      const history = recorded ?? []
      for (const paged of [
        scrolledUp(history, boundaries, session.running, read),
        readUnderPages(history, boundaries, session.running, read),
      ]) {
        split += all(paged).filter(m => m.id.endsWith('~')).length
        expect(named(drawnRows(joined(all(paged)))), label).toEqual(named(live))
      }
      for (const [key, count] of Object.entries(session.seen)) {
        seen[key] = (seen[key] ?? 0) + count
      }
    }
    // The sessions read pages that split a reply, read again mid-turn and mid-reply, drew a ! run after its reply
    // began, read a batch's results before it joined the conversation, began goal steps, compacted as a turn ran and
    // as its first request did, ended turns with no line, read with the turn's own request or a subagent's waiting,
    // one asked as the turn ran among them, and rewound and undid rewinds.
    expect(split).toBeGreaterThan(0)
    for (const [key, count] of Object.entries(seen)) {
      expect(count, key).toBeGreaterThan(0)
    }
  })
})
