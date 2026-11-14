import type { PwCodeTranslator } from './messages'

/** The parts of an AI chat conversation a session started from it reads. */
export interface PwCodeHandoffChat {
  title?: string | null | undefined
  messages?:
    | readonly { role: string; content?: string | null | undefined }[]
    | null
    | undefined
}

// Well under the request limit, and as much earlier talk as a first turn needs.
const HANDOFF_MAX_CHARS = 50_000

/** The first turn of a session started from a chat: the reader's task, then
 *  the conversation it continues, newest messages kept when it is long. */
export function chatHandoffPrompt(
  conversation: PwCodeHandoffChat,
  task: string,
  t: PwCodeTranslator<'agents'>
): string {
  const turns = (conversation.messages ?? []).flatMap(m => {
    const text = m.content?.trim()
    if (!text || (m.role !== 'user' && m.role !== 'assistant')) {
      return []
    }
    const speaker =
      m.role === 'user' ? t('start.handoffUser') : t('start.handoffAssistant')
    return [`## ${speaker}\n\n${text}`]
  })
  const kept: string[] = []
  let size = 0
  for (let i = turns.length - 1; i >= 0; i--) {
    const turn = turns[i] ?? ''
    if (kept.length > 0 && size + turn.length > HANDOFF_MAX_CHARS) {
      break
    }
    kept.unshift(turn)
    size += turn.length
  }
  const omitted = turns.length - kept.length
  return [
    task.trim() || t('start.handoffDefaultTask'),
    t('start.handoffIntro', { title: conversation.title || '' }),
    ...(omitted > 0 ? [t('start.handoffOmitted', { count: omitted })] : []),
    kept.join('\n\n'),
  ].join('\n\n')
}
