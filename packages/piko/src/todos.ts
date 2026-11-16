import type { TodoItem } from '@parallelworks/ui/ai/headless'
import type { PwCodeHistoryItem } from './types'

const TODO_STATUSES: ReadonlySet<string> = new Set([
  'pending',
  'in_progress',
  'completed',
])

/** TodoWrite's whole list, which its arguments carry; null when they hold none. */
export function todosFromArgs(argsJSON: string): TodoItem[] | null {
  let args: unknown
  try {
    args = JSON.parse(argsJSON)
  } catch {
    return null
  }
  const raw =
    args && typeof args === 'object'
      ? (args as Record<string, unknown>)['todos']
      : undefined
  if (!Array.isArray(raw)) {
    return null
  }
  return raw.flatMap((t: unknown): TodoItem[] => {
    const todo =
      t && typeof t === 'object' ? (t as Record<string, unknown>) : {}
    const { content, status, activeForm } = todo
    if (
      typeof content !== 'string' ||
      typeof status !== 'string' ||
      !TODO_STATUSES.has(status)
    ) {
      return []
    }
    return [
      {
        content,
        status: status as TodoItem['status'],
        ...(typeof activeForm === 'string' ? { activeForm } : {}),
      },
    ]
  })
}

/** The list a TodoWrite call pins above the composer: empty once every task
 *  is done, as the terminal drops it, and null for arguments that hold no
 *  list, which leave the pinned one as it was. */
export function pinnedTodos(argsJSON: string): TodoItem[] | null {
  const todos = todosFromArgs(argsJSON)
  if (!todos) {
    return null
  }
  return todos.some(t => t.status !== 'completed') ? todos : []
}

/** The list a conversation's history leaves pinned: its last TodoWrite's. */
export function todosFromHistory(history: PwCodeHistoryItem[]): TodoItem[] {
  let pinned: TodoItem[] = []
  for (const item of history) {
    if (item.kind === 'tool_call' && item.toolName === 'TodoWrite') {
      pinned = pinnedTodos(item.toolArgs ?? '') ?? pinned
    }
  }
  return pinned
}

/** What a task reads as: what it is doing while it runs, otherwise what it is. */
export function todoLabel(todo: TodoItem): string {
  return todo.status === 'in_progress' && todo.activeForm
    ? todo.activeForm
    : todo.content
}

/** At most `limit` tasks, from the one before the running one, and how many
 *  are left out by whether they are done, since the tail can hide pending ones. */
export function todoWindow(
  todos: TodoItem[],
  limit: number
): { visible: TodoItem[]; hiddenDone: number; hiddenOther: number } {
  const size = Math.max(limit, 1)
  if (todos.length <= size) {
    return { visible: todos, hiddenDone: 0, hiddenOther: 0 }
  }
  const running = todos.findIndex(t => t.status === 'in_progress')
  const start = Math.min(Math.max(running - 1, 0), todos.length - size)
  const visible = todos.slice(start, start + size)
  const hidden = [...todos.slice(0, start), ...todos.slice(start + size)]
  const hiddenDone = hidden.filter(t => t.status === 'completed').length
  return { visible, hiddenDone, hiddenOther: hidden.length - hiddenDone }
}
