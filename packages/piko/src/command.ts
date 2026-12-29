import type { ChatMessage } from '@parallelworks/ui/ai/headless'
import { DAEMON_COMMANDS } from './daemonCommands'

/** A command a session's palette lists. */
export interface PwCodeSlashCommand {
  name: string
  description?: string | undefined
  usage?: string | undefined
}

/** A palette entry with what it takes after its name, for the composer to show. */
export interface PwCodePaletteOption extends PwCodeSlashCommand {
  argumentHint?: string | undefined
}

/** What a session can run from a slash, as far as typed text is dispatched by
 *  it. A host that types its API from a spec asserts its type extends this. */
export interface PwCodePalette {
  commands?: readonly PwCodeSlashCommand[] | null | undefined
  mcpPrompts?: readonly PwCodeSlashCommand[] | null | undefined
  prompts?: readonly string[] | null | undefined
}

export type SlashAction =
  | { kind: 'message' }
  | { kind: 'clear' }
  | { kind: 'compact'; focus: string }
  | { kind: 'goal'; args: string }
  | { kind: 'plan'; args: string }
  | { kind: 'archive' }
  | { kind: 'command'; name: string; args: string }

// A command name, as the daemon reads one; a path such as /etc/hosts is prose.
const INVOCATION = /^\/([A-Za-z0-9_:-]+)(?:\s+([\s\S]*))?$/

/** The command typed text runs, without its slash; undefined for prose. */
export function invocationName(text: string): string | undefined {
  return INVOCATION.exec(text.trim())?.[1]
}

/** Where typed text goes, in the order the terminal dispatches it: skills,
 *  custom commands, and MCP prompts expand into a turn, so they are messages;
 *  built-ins run as commands, five of them on routes of their own. */
export function slashAction(
  text: string,
  palette: PwCodePalette | null
): SlashAction {
  const match = INVOCATION.exec(text.trim())
  const name = match?.[1]
  if (!match || !name || !palette) {
    return { kind: 'message' }
  }
  const args = (match[2] ?? '').trim()
  if (name.startsWith('mcp__') || (palette.prompts ?? []).includes(name)) {
    return { kind: 'message' }
  }
  switch (name) {
    case 'clear':
      return { kind: 'clear' }
    case 'compact':
      return { kind: 'compact', focus: args }
    case 'goal':
      return { kind: 'goal', args }
    case 'plan':
      return { kind: 'plan', args }
    case 'archive':
      return { kind: 'archive' }
  }
  if ((palette.commands ?? []).some(c => c.name === name)) {
    return { kind: 'command', name, args }
  }
  // The daemon names what is unknown, so a typo answers as a refused message.
  return { kind: 'message' }
}

const accountsCommand = 'accounts'
export const accountsCommands = [
  accountsCommand,
  'claude-code',
  'claude-code use',
  'antigravity',
]

export function folderCommands(
  options: PwCodePaletteOption[],
  description: string,
  available: boolean | undefined
): PwCodePaletteOption[] {
  if (available === undefined) {
    return options
  }
  if (!available) {
    return options.filter(c => c.name !== 'add-dir')
  }
  // The daemon's terminal usage offers --remember, which remote clients cannot use.
  const folder = { name: 'add-dir', description, usage: '/add-dir' }
  if (options.some(c => c.name === folder.name)) {
    return options.map(c => (c.name === folder.name ? folder : c))
  }
  const commands = [...options]
  commands.splice(options[0]?.name === accountsCommand ? 1 : 0, 0, folder)
  return commands
}

/** `options` for a host where a bare `/rename` asks for the name, in place of having one generated. */
export function promptedRenameCommand(
  options: PwCodePaletteOption[],
  description: string
): PwCodePaletteOption[] {
  return options.map(c => (c.name === 'rename' ? { ...c, description } : c))
}

export function paletteOptions(
  palette: PwCodePalette | null,
  accountsDescription?: string,
  archiveDescription?: string,
  branchDescription?: string
): PwCodePaletteOption[] {
  const commands: PwCodePaletteOption[] = [
    ...(palette?.commands ?? []),
    ...(palette?.mcpPrompts ?? []),
  ]
    .filter(
      c =>
        !accountsCommands.includes(c.name) &&
        !(branchDescription && c.name === 'branch')
    )
    .map(c => ({
      name: c.name,
      description: c.description,
      usage: c.usage,
      argumentHint: argumentHint(c),
    }))
  // The host runs these through dedicated routes even on a pw that doesn't list them.
  for (const [name, description] of [
    ['archive', archiveDescription],
    ['branch', branchDescription],
  ] as const) {
    if (description !== undefined && !commands.some(c => c.name === name)) {
      const at = commands.findIndex(c => c.name > name)
      commands.splice(at === -1 ? commands.length : at, 0, {
        name,
        description,
        usage: `/${name}`,
      })
    }
  }
  return accountsDescription === undefined
    ? commands
    : [{ name: accountsCommand, description: accountsDescription }, ...commands]
}

// The daemon's usage is the whole invocation, such as `/goal [condition|pause]`.
function argumentHint(c: PwCodeSlashCommand): string | undefined {
  const name = `/${c.name} `
  return c.usage?.startsWith(name)
    ? c.usage.slice(name.length).trim() || undefined
    : undefined
}

/** The command a `!` line runs, read as the terminal reads it: empty for a bare
 *  `!`, which runs nothing, and null for text that is not a shell escape. */
export function shellCommand(text: string): string | null {
  const trimmed = text.trim()
  return trimmed.startsWith('!') ? trimmed.slice(1).trim() : null
}

// The built-ins history records in place of a message; a skill's /name hangs its answer too, but was sent as one.
const RECORDED_COMMAND = /^\/(?:compact|goal|plan)(?:\s|$)/

/** Whether a user message is the record of a built-in the reader ran. */
export function recordedCommand({ content, commandAnswer }: ChatMessage) {
  return !!commandAnswer && RECORDED_COMMAND.test(content ?? '')
}

/** Whether a user message opens a command with no record that the reader typed
 *  it, as one a prompt hook wrote can: a composer handed it back would run it.
 *  The machine marks these `untyped`. Text that opens with `!` or a built-in a
 *  session refuses as a message counts without the mark, so what the reader
 *  sent as `piko -p '!ls'` does too. */
export function untypedCommand(
  message: ChatMessage & { untyped?: boolean }
): boolean {
  const text = message.content ?? ''
  const name = invocationName(text)
  return (
    !recordedCommand(message) &&
    (!!message.untyped ||
      shellCommand(text) !== null ||
      (name !== undefined && DAEMON_COMMANDS.includes(name)))
  )
}

/** A proxy's 502 or 504 is not a problem, so it has no type: like the platform's no answer, it may have landed. */
export function steerMayHaveLanded(error: {
  code?: string | undefined
  type?: string | undefined
  status?: number | undefined
}): boolean {
  return (
    error.code === 'upstream_no_answer' ||
    (!error.code &&
      !error.type &&
      (error.status === 502 || error.status === 504))
  )
}
