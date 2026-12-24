import {
  sanitizePanelText,
  summarizeToolArgs,
  toolHeaderFor,
} from '@parallelworks/ui/ai/headless'
import type { Schemas } from './apiClient'
import { historyToMessages } from './transcript'

type SessionDetail = Schemas['AgentSessionDetail']

/** More than a peek's lines hold, so a long reply is not laid out to be cut off. */
const PEEK_TEXT_MAX = 600
/** How much of a text, and of each line, is looked at for a peek: a model can
 *  write a line long enough to hold up the page while its marks are matched. */
const READ_MAX = 20_000
const LINE_MAX = 2000

function cutToFit(text: string): string {
  return text.length > PEEK_TEXT_MAX
    ? `${text.slice(0, PEEK_TEXT_MAX).trimEnd()}…`
    : text
}

function withoutInlineMarks(text: string): string {
  return text
    .replace(
      /!?\[([^\]]*)\]\((?:[^()\s]|\([^()\s]*\))*(?:\s+"[^"]*")?\)/g,
      '$1'
    )
    .replace(/<(https?:\/\/[^>\s]+)>/g, '$1')
    .replace(/(\*\*|__)(\S(?:.*?\S)?)\1/g, '$2')
    .replace(/~~(\S(?:.*?\S)?)~~/g, '$1')
    .replace(/(^|[\s(])([*_])(\S(?:.*?\S)?)\2(?=$|[\s).,;:!?])/g, '$1$3')
}

function plainLine(line: string): string {
  const marked = line
    .replace(/^\s{0,3}#{1,6}\s+/, '')
    .replace(/^\s{0,3}(?:>\s?)+/, '')
    .replace(/^(\s*)[-*+]\s+(?:\[[ xX]\]\s+)?/, '$1• ')
  const row = /^\s*\|(.+)\|\s*$/.exec(marked)?.[1]
  const cells = row
    ? row
        .split('|')
        .map(cell => cell.trim())
        .filter(Boolean)
        .join(' · ')
    : marked
  // Marks inside code are what the code says.
  return cells
    .split(/(`+[^`]+`+)/)
    .map((part, i) =>
      i % 2 === 1 ? part.replace(/^`+|`+$/g, '') : withoutInlineMarks(part)
    )
    .join('')
    .trimEnd()
}

/** Whether a line only draws a rule or the line under a table's heading. */
function drawsRule(line: string): boolean {
  const marks = line.replace(/\s+/g, '')
  return (
    (marks.includes('---') && /^[|:-]+$/.test(marks)) ||
    /^(?:\*{3,}|_{3,})$/.test(marks)
  )
}

function closesFence(line: string, fence: string): boolean {
  const marks = line.trim()
  return (
    marks.startsWith(fence) && marks === fence.charAt(0).repeat(marks.length)
  )
}

/** A command or a call as it runs, short enough for a peek, with whatever
 *  would hide or reorder part of it marked. */
export function peekCode(code: string): string {
  return cutToFit(
    sanitizePanelText(code.slice(0, READ_MAX), { strict: true }).trim()
  )
}

/** What Markdown says, as plain text short enough for a peek: no marks, links
 *  or images to load, and nothing hidden in it. */
export function peekText(markdown: string): string {
  const lines: string[] = []
  let fence: string | undefined
  let length = 0
  const read = sanitizePanelText(markdown.slice(0, READ_MAX))
  for (const whole of read.split('\n')) {
    const line = whole.slice(0, LINE_MAX)
    if (fence) {
      if (closesFence(line, fence)) {
        fence = undefined
        continue
      }
    } else {
      // Backticks after the opening ones make it code within a line instead.
      fence = /^\s*(`{3,}(?=[^`]*$)|~{3,})/.exec(line)?.[1]
      if (fence || drawsRule(line)) {
        continue
      }
    }
    const shown = fence ? line.trimEnd() : plainLine(line)
    if (!shown.trim()) {
      continue
    }
    lines.push(shown)
    length += shown.length + 1
    if (length > PEEK_TEXT_MAX) {
      break
    }
  }
  return cutToFit(lines.join('\n').trim())
}

/** Where a session's conversation stands. */
export interface PwCodeLastExchange {
  /** The last prompt the reader sent. */
  prompt: string | undefined
  /** The last thing said since that prompt. */
  reply: string | undefined
  /** What the agent did after it last spoke, such as `Bash(go test ./...)`. */
  step: string | undefined
}

/** The last prompt and what came of it, from the end of a session's history. */
export function lastExchange(detail: SessionDetail): PwCodeLastExchange {
  const messages = historyToMessages(detail.history ?? [], {
    historyStart: detail.historyStart ?? 0,
  })
  const asked = messages.findLastIndex(
    m => m.role === 'user' && !m.pseudo && !m.commandAnswer
  )
  const prompt = messages[asked]?.content ?? detail.earlier?.prompt
  let reply: string | undefined
  let step: string | undefined
  for (const part of messages.slice(asked + 1).flatMap(m => m.parts ?? [])) {
    if (part.kind === 'text' && part.text.trim()) {
      reply = part.text
      step = undefined
    } else if (part.kind === 'tool_call') {
      const { label, arg, argOnly } = toolHeaderFor(part.name)
      const args = summarizeToolArgs(arg, part.args, argOnly)
      step = args ? `${label}(${args})` : label
    } else if (part.kind === 'subagent') {
      step = part.description && peekCode(part.description)
    }
  }
  return {
    prompt: (prompt && peekText(prompt)) || undefined,
    reply: (reply && peekText(reply)) || undefined,
    step,
  }
}
