/** One key press, as Input.dispatchKeyEvent takes it. */
export interface KeyPress {
  key: string
  code: string
  windowsVirtualKeyCode: number
  /** What the key types; none while ctrl, alt or meta is down. */
  text?: string
  /** Alt 1, Ctrl 2, Meta 4, Shift 8. */
  modifiers: number
  /**
   * The editing command that a Mac runs for the shortcut: the browser runs it
   * there only for keys from the keyboard.
   */
  commands?: string[]
}

type Key = Pick<KeyPress, 'key' | 'code' | 'windowsVirtualKeyCode' | 'text'>

const alt = 1
const ctrl = 2
const meta = 4
const shift = 8

const modifierNames: Record<string, number> = {
  alt,
  option: alt,
  ctrl,
  control: ctrl,
  meta,
  cmd: meta,
  command: meta,
  win: meta,
  windows: meta,
  shift,
}

function key(name: string, keyCode: number, text?: string): Key {
  return {
    key: name,
    code: name,
    windowsVirtualKeyCode: keyCode,
    ...(text === undefined ? {} : { text }),
  }
}

const namedKeys: Record<string, Key> = {
  enter: key('Enter', 13, '\r'),
  return: key('Enter', 13, '\r'),
  tab: key('Tab', 9),
  space: { ...key(' ', 32, ' '), code: 'Space' },
  backspace: key('Backspace', 8),
  delete: key('Delete', 46),
  del: key('Delete', 46),
  escape: key('Escape', 27),
  esc: key('Escape', 27),
  insert: key('Insert', 45),
  home: key('Home', 36),
  end: key('End', 35),
  pageup: key('PageUp', 33),
  pagedown: key('PageDown', 34),
  arrowup: key('ArrowUp', 38),
  up: key('ArrowUp', 38),
  arrowdown: key('ArrowDown', 40),
  down: key('ArrowDown', 40),
  arrowleft: key('ArrowLeft', 37),
  left: key('ArrowLeft', 37),
  arrowright: key('ArrowRight', 39),
  right: key('ArrowRight', 39),
  ...Object.fromEntries(
    Array.from({ length: 12 }, (_, i) => [
      `f${i + 1}`,
      key(`F${i + 1}`, 112 + i),
    ])
  ),
}

// The US keyboard's punctuation keys, unshifted.
const punctuation: Record<string, [code: string, keyCode: number]> = {
  '-': ['Minus', 189],
  '=': ['Equal', 187],
  '[': ['BracketLeft', 219],
  ']': ['BracketRight', 221],
  '\\': ['Backslash', 220],
  ';': ['Semicolon', 186],
  "'": ['Quote', 222],
  ',': ['Comma', 188],
  '.': ['Period', 190],
  '/': ['Slash', 191],
  '`': ['Backquote', 192],
}

const macCommands: Record<string, string> = {
  a: 'selectAll',
  c: 'copy',
  x: 'cut',
  z: 'undo',
}

/**
 * Reads keys such as "Enter", "ctrl+a" or "shift+Tab", separated by spaces,
 * into the presses that type them on mac or another OS.
 */
export function parseKeys(keys: string, mac: boolean): KeyPress[] {
  const combos = keys.split(/\s+/).filter(Boolean)
  if (combos.length === 0) {
    throw new Error('keys names no key.')
  }
  return combos.map(combo => press(combo, mac))
}

function press(combo: string, mac: boolean): KeyPress {
  // The last part is the key, which may be "+" itself.
  const parts = combo.split('+')
  const name = combo.endsWith('+') ? '+' : parts.pop()!
  const held = combo.endsWith('+') ? parts.slice(0, -2) : parts
  let modifiers = 0
  for (const part of held) {
    const bit = modifierNames[part.toLowerCase()]
    if (bit === undefined) {
      throw new Error(`${part} in ${combo} isn't ctrl, alt, shift or meta.`)
    }
    modifiers |= bit
  }
  if (pastes(name.toLowerCase(), modifiers)) {
    throw new Error(
      `${combo} pastes the user's clipboard, which piko doesn't read. Type the text with BrowserType.`
    )
  }
  const base = keyNamed(name, modifiers & shift ? name.toUpperCase() : name)
  if (!base) {
    throw new Error(`${name} isn't a key piko knows.`)
  }
  const { text, ...rest } = base
  const typing = text !== undefined && !(modifiers & (ctrl | alt | meta))
  const command = mac ? macCommand(name.toLowerCase(), modifiers) : undefined
  return {
    ...rest,
    modifiers,
    ...(typing ? { text } : {}),
    ...(command ? { commands: [command] } : {}),
  }
}

// The clipboard is the user's, under no site's permission, and a page reads
// what a trusted paste key gives it.
function pastes(key: string, modifiers: number): boolean {
  return (
    (key === 'v' && (modifiers & (ctrl | meta)) !== 0) ||
    (key === 'insert' && (modifiers & shift) !== 0)
  )
}

function macCommand(letter: string, modifiers: number): string | undefined {
  if (modifiers === meta) {
    return macCommands[letter]
  }
  return modifiers === (meta | shift) && letter === 'z' ? 'redo' : undefined
}

/** The key that name presses, typing shown, or undefined if piko knows none. */
function keyNamed(name: string, shown: string): Key | undefined {
  const named = namedKeys[name.toLowerCase()]
  if (named) {
    return named
  }
  if ([...name].length !== 1) {
    return undefined
  }
  if (/^[a-z]$/i.test(name)) {
    const upper = name.toUpperCase()
    return {
      key: shown,
      code: `Key${upper}`,
      windowsVirtualKeyCode: upper.charCodeAt(0),
      text: shown,
    }
  }
  if (/^\d$/.test(name)) {
    return {
      key: name,
      code: `Digit${name}`,
      windowsVirtualKeyCode: name.charCodeAt(0),
      text: name,
    }
  }
  const [code, keyCode] = punctuation[name] ?? ['', 0]
  return { key: name, code, windowsVirtualKeyCode: keyCode, text: name }
}
