// @vitest-environment jsdom
import type { TodoItem } from '@parallelworks/ui/ai/headless'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import { describe, expect, it } from 'vitest'
import agents from '../locales/en/agents.json'
import agentTranscript from '../locales/en/agentTranscript.json'
import { todoLabel, todosFromHistory, todoWindow, useTodoPanel } from './todos'

const todos = (statuses: TodoItem['status'][]): TodoItem[] =>
  statuses.map((status, i) => ({ content: `task ${i}`, status }))

describe('todoWindow', () => {
  it('shows a list that fits whole', () => {
    const list = todos(['completed', 'in_progress', 'pending'])
    expect(todoWindow(list, 3)).toEqual({
      visible: list,
      hiddenDone: 0,
      hiddenOther: 0,
    })
  })

  it('starts one before the running task and counts what it leaves out by status', () => {
    const list = todos([
      'completed',
      'completed',
      'completed',
      'in_progress',
      'pending',
      'pending',
      'pending',
    ])
    const { visible, hiddenDone, hiddenOther } = todoWindow(list, 3)
    expect(visible.map(t => t.content)).toEqual(['task 2', 'task 3', 'task 4'])
    expect({ hiddenDone, hiddenOther }).toEqual({
      hiddenDone: 2,
      hiddenOther: 2,
    })
  })

  it('keeps a full window when the running task is near the end, and starts at the top with none running', () => {
    const late = todos(['completed', 'completed', 'completed', 'in_progress'])
    expect(todoWindow(late, 3).visible.map(t => t.content)).toEqual([
      'task 1',
      'task 2',
      'task 3',
    ])
    const idle = todos(['pending', 'pending', 'pending', 'pending'])
    expect(todoWindow(idle, 2)).toEqual({
      visible: idle.slice(0, 2),
      hiddenDone: 0,
      hiddenOther: 2,
    })
  })
})

describe('todosFromHistory', () => {
  const write = (content: string, status = 'pending') => ({
    kind: 'tool_call' as const,
    toolName: 'TodoWrite',
    toolArgs: JSON.stringify({ todos: [{ content, status }] }),
  })

  // The end of a long session can hold no task list of its own: the one pinned came before it.
  it('pins the list from before the end of a history when the end writes none', () => {
    expect(
      todosFromHistory(
        [{ kind: 'assistant', text: 'still going' }],
        write('Map routes').toolArgs
      )
    ).toEqual([{ content: 'Map routes', status: 'pending' }])
  })

  it('pins the end’s own list over the one before it', () => {
    expect(
      todosFromHistory([write('Ship it')], write('Map routes').toolArgs)
    ).toEqual([{ content: 'Ship it', status: 'pending' }])
    expect(
      todosFromHistory([write('Ship it', 'completed')], write('Map').toolArgs)
    ).toEqual([])
  })
})

describe('todoLabel', () => {
  it('reads a running task by what it is doing, and any other by what it is', () => {
    expect(
      todoLabel({
        content: 'Run tests',
        status: 'in_progress',
        activeForm: 'Running tests',
      })
    ).toBe('Running tests')
    expect(
      todoLabel({
        content: 'Run tests',
        status: 'pending',
        activeForm: 'Running tests',
      })
    ).toBe('Run tests')
    expect(todoLabel({ content: 'Run tests', status: 'in_progress' })).toBe(
      'Run tests'
    )
  })
})

describe('useTodoPanel', () => {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <IntlProvider locale='en' messages={{ agents, agentTranscript }}>
      {children}
    </IntlProvider>
  )
  const panel = (list: TodoItem[]) =>
    renderHook(() => useTodoPanel(list), { wrapper }).result

  it('words a list that fits, naming the running task by what it is doing', () => {
    const shown = panel([
      { content: 'Write the test', status: 'completed' },
      {
        content: 'Fix the bug',
        status: 'in_progress',
        activeForm: 'Fixing the bug',
      },
      { content: 'Open the PR', status: 'pending' },
    ]).current
    expect(shown.title).toBe('Tasks')
    expect(shown.progress).toBe('1 of 3 done')
    expect(shown.running).toBe('Fixing the bug')
    expect(shown.rows.map(r => [r.statusWord, r.label])).toEqual([
      ['Done', 'Write the test'],
      ['In progress', 'Fixing the bug'],
      ['To do', 'Open the PR'],
    ])
    expect(shown.more).toBeNull()
  })

  it('names no running task while none runs', () => {
    expect(panel(todos(['completed', 'pending'])).current.running).toBeNull()
  })

  it('fits a list of six whole', () => {
    const shown = panel(todos(Array(6).fill('pending'))).current
    expect(shown.rows).toHaveLength(6)
    expect(shown.more).toBeNull()
  })

  it('shows six rows of a longer list, counting every task left out, and the rest on asking', () => {
    const list = todos([
      'completed',
      'completed',
      'in_progress',
      'pending',
      'pending',
      'pending',
      'pending',
      'pending',
      'pending',
    ])
    const result = panel(list)
    expect(result.current.rows.map(r => r.label)).toEqual([
      'task 1',
      'task 2',
      'task 3',
      'task 4',
      'task 5',
      'task 6',
    ])
    expect(result.current.more).toMatchObject({ label: '+3 more', all: false })

    act(() => result.current.more?.toggle())
    expect(result.current.rows).toHaveLength(9)
    expect(result.current.more).toMatchObject({
      label: 'Show fewer',
      all: true,
    })

    act(() => result.current.more?.toggle())
    expect(result.current.rows).toHaveLength(6)
  })

  it('says only completed tasks are left out when no other is', () => {
    const result = panel(
      todos([
        'completed',
        'completed',
        'completed',
        'in_progress',
        'pending',
        'pending',
        'pending',
      ])
    )
    expect(result.current.more?.label).toBe('+1 completed')
  })
})
