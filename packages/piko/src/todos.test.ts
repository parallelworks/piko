import type { TodoItem } from '@parallelworks/ui/ai/headless'
import { describe, expect, it } from 'vitest'
import { todoLabel, todoWindow } from './todos'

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
