import type { SubagentNotice } from '@parallelworks/ui/ai/headless'
import { describe, expect, it } from 'vitest'
import {
  applyStreamEvent,
  historyToMessages,
  initialTranscript,
  prependHistory,
  reduceHistoryPage,
  settlesTurns,
  type TranscriptState,
} from './transcript'
import type {
  PwCodeAllowedDirectory,
  PwCodeHistoryItem,
  PwCodeSessionDetail,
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
 *  of thoughts, text and calls, some left waiting on background agents. */
function history(seed: number): PwCodeHistoryItem[] {
  const r = random(seed)
  const out: PwCodeHistoryItem[] = []
  let call = 0
  for (let turn = 0, turns = 2 + r.below(6); turn < turns; turn++) {
    if (r.chance(0.15)) {
      out.push(item('user', { text: '/tidy', turnId: `t${turn}` }))
      out.push(item('notice', { text: skillLine('tidy') }))
    } else if (r.chance(0.1)) {
      out.push(item('user', { text: 'wake', scheduled: { taskId: 'k' } }))
    } else {
      out.push(item('user', { text: `ask ${turn}`, turnId: `t${turn}` }))
    }
    for (let step = 0, steps = r.below(12); step < steps; step++) {
      switch (r.below(9)) {
        case 0:
          out.push(item('thinking', { text: `plan ${step}`, durationMs: 9 }))
          break
        case 1:
        case 2: {
          const calls = 1 + r.below(3)
          for (let c = 0; c < calls; c++) {
            out.push(
              item('tool_call', {
                toolName: r.chance(0.2) ? 'Task' : 'Bash',
                toolArgs: `{"command":"ls ${call}","description":"d${call}"}`,
                callId: `c${call++}`,
              })
            )
          }
          for (let c = 0; c < calls; c++) {
            out.push(item('tool_result', { text: `out ${c}` }))
          }
          break
        }
        case 3:
          out.push(
            item('tool_call', {
              toolName: 'TodoWrite',
              toolArgs: `{"todos":[{"content":"step ${step}","status":"pending"}]}`,
            }),
            item('tool_result', { text: 'ok' })
          )
          break
        case 4:
          out.push(item('notice', { text: `note ${step}` }))
          break
        case 5:
          out.push(item('warning', { text: `careful ${step}` }))
          break
        case 6:
          out.push(
            item('user', {
              text: `<shell-input>ls</shell-input><shell-stdout>${step}</shell-stdout>`,
            })
          )
          break
        case 7:
          out.push(item('compaction', { toolName: '/compact', text: '# Sum' }))
          break
        default:
          out.push(item('assistant', { text: `said ${turn}.${step}` }))
      }
    }
    if (r.chance(0.8)) {
      out.push(
        item('turn_end', {
          turnEnd: {
            durationMs: turn,
            endedAt: '2026-12-01T10:00:00Z',
            ...(r.chance(0.4) ? { pendingAgents: 2 } : {}),
          },
        })
      )
    }
    if (r.chance(0.2)) {
      out.push(item('recap', { text: `recap ${turn}` }))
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

/** The end of `items` from `at` as a machine answers it, idle or mid-turn. */
const tail = (
  items: PwCodeHistoryItem[],
  at: number,
  running: boolean
): PwCodeSessionDetail => ({
  status: running ? 'running' : 'idle',
  ...(running ? { turnId: 'live' } : {}),
  history: items.slice(at),
  historyStart: at,
  lastSeq: 50,
})

/** The end, then each page above it, as a reader scrolling up loads them. */
function scrolledUp(
  items: PwCodeHistoryItem[],
  boundaries: number[],
  running: boolean
): TranscriptState {
  const starts = [0, ...boundaries]
  let state = initialTranscript(
    tail(items, starts.at(-1) ?? 0, running),
    options
  )
  for (let i = starts.length - 2; i >= 0; i--) {
    const start = starts[i] ?? 0
    const end = starts[i + 1] ?? items.length
    state = prependHistory(state, {
      start,
      ...reduceHistoryPage(items.slice(start, end), {
        ...options,
        historyStart: start,
        settledLater: settlesTurns(items.slice(end)),
      }),
    })
  }
  return state
}

/** A reply the pages split, drawn back as one message. */
function joined(messages: TranscriptState['messages']) {
  const out: TranscriptState['messages'] = []
  for (const m of messages) {
    const prev = out.at(-1)
    if (m.continues && prev && m.historyIndex !== undefined) {
      out[out.length - 1] = {
        ...prev,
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

const SEEDS = Array.from({ length: 300 }, (_, i) => i + 1)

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
      }
    }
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
})
