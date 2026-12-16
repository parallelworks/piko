/** A node of the page's accessibility tree, as DevTools gives it. */
export interface AXNode {
  nodeId: string
  ignored: boolean
  role?: { value?: unknown }
  name?: { value?: unknown }
  value?: { value?: unknown }
  properties?: { name: string; value: { value?: unknown } }[]
  childIds?: string[]
  backendDOMNodeId?: number
}

export interface SnapshotOptions {
  filter: 'interactive' | 'all'
  depth: number
  /** Shows only this element and what it holds. */
  ref?: string
  maxChars: number
}

export const defaultSnapshot: SnapshotOptions = {
  filter: 'all',
  depth: 15,
  maxChars: 40_000,
}

const interactiveRoles = new Set([
  'button',
  'checkbox',
  'combobox',
  'link',
  'listbox',
  'menuitem',
  'menuitemcheckbox',
  'menuitemradio',
  'option',
  'radio',
  'searchbox',
  'slider',
  'spinbutton',
  'switch',
  'tab',
  'textbox',
  'treeitem',
])

// Containers that say nothing themselves; their children take their place.
const silentRoles = new Set(['generic', 'none', 'presentation', 'LineBreak'])

const shownStates = [
  'checked',
  'pressed',
  'selected',
  'expanded',
  'disabled',
  'required',
  'focused',
]

const maxNameChars = 200

/** The ref that the action tools take for an element. */
export function refOf(node: AXNode): string | undefined {
  return node.backendDOMNodeId === undefined
    ? undefined
    : `e${node.backendDOMNodeId}`
}

/** The node that a ref names, as a snapshot shows it or without brackets. */
export function nodeOf(ref: string): number {
  const match = /^\[?e(\d+)\]?$/.exec(ref.trim())
  if (!match) {
    throw new Error(`${ref} isn't a ref, such as e12.`)
  }
  return Number(match[1])
}

export function refGone(node: number): Error {
  return new Error(`e${node} is gone from the page. Take a new snapshot.`)
}

/**
 * The tree as lines of `- role "name" state [ref]`, indented by level, or the
 * interactive elements alone. It throws when ref names no element.
 */
export function renderSnapshot(
  nodes: AXNode[],
  options: SnapshotOptions
): string {
  let root = nodes[0]
  if (options.ref !== undefined) {
    const node = nodeOf(options.ref)
    root = nodes.find(n => n.backendDOMNodeId === node)
    if (!root) {
      throw refGone(node)
    }
  }
  const walk: Walk = {
    byId: new Map(nodes.map(n => [n.nodeId, n])),
    options,
    lines: [],
    deeper: false,
  }
  if (root) {
    visit(walk, root, 0, '')
  }
  let text = walk.lines.join('\n')
  if (walk.deeper) {
    text += `\n(Elements deeper than ${options.depth} levels are left out. Pass a larger depth, or the ref of a part of the page.)`
  }
  return cut(
    text,
    options.maxChars,
    'Pass a larger maxChars, a smaller depth, filter "interactive", or a ref.'
  )
}

interface Walk {
  byId: Map<string, AXNode>
  options: SnapshotOptions
  lines: string[]
  /** Set when depth left out a shown element. */
  deeper: boolean
}

function visit(w: Walk, node: AXNode, level: number, parentName: string) {
  const role = String(node.role?.value ?? '')
  const name = String(node.name?.value ?? '')
  const shown = isShown(node, role, name, parentName, w.options.filter)
  if (shown && !place(w, node, role, name, level)) {
    return
  }
  const childLevel = shown ? level + 1 : level
  const childParent = shown ? name : parentName
  for (const id of node.childIds ?? []) {
    const child = w.byId.get(id)
    if (child) {
      visit(w, child, childLevel, childParent)
    }
  }
}

/** Adds node's line, or returns false when depth leaves it out. */
function place(
  w: Walk,
  node: AXNode,
  role: string,
  name: string,
  level: number
): boolean {
  const { filter, depth } = w.options
  if (filter === 'all' && level >= depth) {
    w.deeper = true
    return false
  }
  const indent = filter === 'all' ? '  '.repeat(level) : ''
  w.lines.push(`${indent}- ${line(node, role, name)}`)
  return true
}

// A text that only repeats its parent's name, such as a link's, adds nothing.
function isShown(
  node: AXNode,
  role: string,
  name: string,
  parentName: string,
  filter: SnapshotOptions['filter']
): boolean {
  if (node.ignored || role === 'InlineTextBox') {
    return false
  }
  if (filter === 'interactive') {
    return interactiveRoles.has(role)
  }
  return (
    !(silentRoles.has(role) && !name) &&
    !(role === 'StaticText' && name === parentName)
  )
}

function line(node: AXNode, role: string, name: string): string {
  let out = role === 'StaticText' ? 'text' : role
  if (name) {
    out += ` ${quote(name)}`
  }
  const value = node.value?.value
  if (value !== undefined && value !== '' && String(value) !== name) {
    out += ` value=${quote(String(value))}`
  }
  out += states(node)
  const ref = refOf(node)
  if (ref && role !== 'StaticText') {
    out += ` [${ref}]`
  }
  return out
}

function states(node: AXNode): string {
  let out = ''
  for (const p of node.properties ?? []) {
    const v = p.value.value
    if (p.name === 'level') {
      out += ` level=${String(v)}`
    } else if (shownStates.includes(p.name) && v !== false && v !== 'false') {
      out += v === true || v === 'true' ? ` ${p.name}` : ` ${p.name}=${v}`
    }
  }
  return out
}

function quote(text: string): string {
  return JSON.stringify(
    text.length > maxNameChars ? `${text.slice(0, maxNameChars)}…` : text
  )
}

// Roles whose text starts on a line of its own.
const blockRoles = new Set([
  'alert',
  'article',
  'banner',
  'blockquote',
  'caption',
  'cell',
  'columnheader',
  'complementary',
  'contentinfo',
  'definition',
  'dialog',
  'figure',
  'form',
  'heading',
  'LineBreak',
  'list',
  'listitem',
  'main',
  'navigation',
  'paragraph',
  'region',
  'row',
  'rowheader',
  'separator',
  'table',
  'term',
])

/**
 * The text that the page shows, from its main landmark when it marks one.
 * Hidden text is left out, as the tree leaves it out.
 */
export function renderText(nodes: AXNode[]): string {
  const byId = new Map(nodes.map(n => [n.nodeId, n]))
  const root =
    nodes.find(n => !n.ignored && n.role?.value === 'main') ?? nodes[0]
  const parts: string[] = []
  if (root) {
    collectText(byId, root, parts)
  }
  return parts
    .join(' ')
    .replace(/ +([.,;:!?)\]])/g, '$1')
    .replace(/[ \t]*\n\s*/g, '\n')
    .replace(/ {2,}/g, ' ')
    .trim()
}

function collectText(
  byId: Map<string, AXNode>,
  node: AXNode,
  parts: string[]
): void {
  const role = String(node.role?.value ?? '')
  const block = !node.ignored && blockRoles.has(role)
  if (block) {
    parts.push('\n')
  }
  if (!node.ignored && role === 'StaticText') {
    parts.push(String(node.name?.value ?? ''))
  }
  for (const id of node.childIds ?? []) {
    const child = byId.get(id)
    if (child) {
      collectText(byId, child, parts)
    }
  }
  if (block) {
    parts.push('\n')
  }
}

/** Cuts text at the last whole line within maxChars, with hint on how to get less. */
export function cut(text: string, maxChars: number, hint: string): string {
  if (text.length <= maxChars) {
    return text
  }
  const end = text.lastIndexOf('\n', maxChars)
  return `${text.slice(0, end > 0 ? end : maxChars)}\n(Cut at ${maxChars} of ${text.length} characters. ${hint})`
}
