import { describe, expect, it } from 'vitest'
import { parseKeys } from './keys'

describe('parseKeys', () => {
  it('types a character and presses a named key, in any case', () => {
    expect(parseKeys('a ENTER', false)).toEqual([
      {
        key: 'a',
        code: 'KeyA',
        windowsVirtualKeyCode: 65,
        text: 'a',
        modifiers: 0,
      },
      {
        key: 'Enter',
        code: 'Enter',
        windowsVirtualKeyCode: 13,
        text: '\r',
        modifiers: 0,
      },
    ])
  })

  it('holds modifiers, and types nothing while ctrl, alt or meta is down', () => {
    expect(parseKeys('shift+a ctrl+shift+Tab cmd+1', false)).toEqual([
      {
        key: 'A',
        code: 'KeyA',
        windowsVirtualKeyCode: 65,
        text: 'A',
        modifiers: 8,
      },
      { key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9, modifiers: 10 },
      { key: '1', code: 'Digit1', windowsVirtualKeyCode: 49, modifiers: 4 },
    ])
  })

  it('presses + itself, alone or with modifiers', () => {
    expect(parseKeys('+ ctrl++', false).map(p => [p.key, p.modifiers])).toEqual(
      [
        ['+', 0],
        ['+', 2],
      ]
    )
  })

  it("adds a Mac's editing command to its shortcut, there only", () => {
    expect(parseKeys('cmd+a cmd+shift+z ctrl+a', true)).toMatchObject([
      { commands: ['selectAll'] },
      { commands: ['redo'] },
      {},
    ])
    expect(parseKeys('cmd+a ctrl+a', true)[1]).not.toHaveProperty('commands')
    expect(parseKeys('cmd+a', false)[0]).not.toHaveProperty('commands')
  })

  it("refuses every key that pastes the user's clipboard", () => {
    for (const combo of ['ctrl+v', 'cmd+v', 'ctrl+shift+V', 'shift+Insert']) {
      for (const mac of [true, false]) {
        expect(() => parseKeys(`a ${combo}`, mac)).toThrow(
          `${combo} pastes the user's clipboard`
        )
      }
    }
    expect(parseKeys('v shift+v ctrl+Insert', false)).toHaveLength(3)
  })

  it('refuses a modifier or a key that it does not know', () => {
    expect(() => parseKeys('hyper+a', false)).toThrow(
      "hyper in hyper+a isn't ctrl, alt, shift or meta."
    )
    expect(() => parseKeys('Launch', false)).toThrow(
      "Launch isn't a key piko knows."
    )
    expect(() => parseKeys('  ', false)).toThrow('keys names no key.')
  })
})
