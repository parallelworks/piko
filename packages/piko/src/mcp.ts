import { sanitizeLabel } from '@parallelworks/ui/ai/headless'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { useRefreshOn } from './sessionEvents'

type StreamEvent = Schemas['AgentStreamEvent']
type McpServer = Schemas['AgentMCPServer']

type McpAction = 'reconnect' | 'enable' | 'disable'

export type PwCodeMcpStatus = 'connected' | 'connecting' | 'off' | 'failed'

/** A tool or prompt a server offers, by the name it is called by. */
interface PwCodeMcpEntry {
  /** Unique in its list, as two names can mark the same. */
  name: string
  label: string
  description: string
}

export interface PwCodeMcpRow {
  /** What the machine knows it by, for its actions. */
  name: string
  label: string
  status: PwCodeMcpStatus
  statusLabel: string
  /** Its tool and prompt counts, or why it failed, beside its name. */
  summary: string | null
  /** On or off as its switch shows it. */
  on: boolean
  /** Its change is on its way to the machine. */
  changing: boolean
  switchLabel: string
  /** Null while it is off, which its switch turns back on. */
  reconnectLabel: string | null
  transport: { label: string; value: string } | null
  error: { title: string; text: string } | null
  tools: { title: string; items: PwCodeMcpEntry[] } | null
  prompts: { title: string; items: PwCodeMcpEntry[] } | null
}

/** A server as it stands once `action` lands, as the terminal shows it at once. */
function expected(server: McpServer, action: McpAction | undefined): McpServer {
  if (!action) {
    return server
  }
  const { err: _, ...kept } = server
  return action === 'disable'
    ? { ...kept, connected: false, connecting: false, disabled: true }
    : { ...kept, connected: false, connecting: true, disabled: false }
}

function statusOf(server: McpServer): PwCodeMcpStatus {
  if (server.connecting) {
    return 'connecting'
  }
  if (server.disabled) {
    return 'off'
  }
  if (server.connected) {
    return 'connected'
  }
  return server.err ? 'failed' : 'connecting'
}

/** A wrapped Go error's root cause, its last ": " segment, as the terminal's list shows it. */
function rootCause(err: string): string {
  return err.slice(err.lastIndexOf(': ') + 1).trim() || err
}

/** As the machine's `MCPPromptCommands` decides: a name with a space, control byte, or zero-width or bidi mark never dispatches. */
function dispatchable(name: string): boolean {
  for (const char of name) {
    const code = char.codePointAt(0) ?? 0
    if (
      code <= 0x20 ||
      (code >= 0x7f && code <= 0x9f) ||
      (code >= 0x200b && code <= 0x200f) ||
      (code >= 0x202a && code <= 0x202e) ||
      (code >= 0x2066 && code <= 0x2069) ||
      code === 0xfeff
    ) {
      return false
    }
  }
  return true
}

const entries = (
  list: Schemas['AgentMCPEntry'][] | null | undefined,
  name: (entry: Schemas['AgentMCPEntry']) => string
): PwCodeMcpEntry[] =>
  (list ?? []).map(entry => ({
    name: name(entry),
    label: sanitizeLabel(name(entry), { strict: true }),
    description: sanitizeLabel(entry.description ?? ''),
  }))

function rowOf(
  server: McpServer,
  action: McpAction | undefined,
  t: PwCodeTranslator<'agents'>
): PwCodeMcpRow {
  const shown = expected(server, action)
  const status = statusOf(shown)
  const label = sanitizeLabel(server.name, { strict: true })
  const err = shown.err ? sanitizeLabel(shown.err) : ''
  // Only a connected server's tools and prompts run; a reconnecting one still carries its old prompts.
  const connected = status === 'connected'
  const tools = connected ? entries(shown.tools, tool => tool.name) : []
  const prompts = connected
    ? entries(
        shown.prompts?.filter(prompt => dispatchable(prompt.name)),
        prompt => `/mcp__${server.name}__${prompt.name}`
      )
    : []
  return {
    name: server.name,
    label,
    status,
    statusLabel: t('mcp.status', { status }),
    summary: connected
      ? t('mcp.counts', { tools: tools.length, prompts: prompts.length })
      : status === 'failed' && err
        ? rootCause(err)
        : null,
    on: !shown.disabled,
    changing: !!action,
    switchLabel: t('mcp.switch', { name: label }),
    reconnectLabel: status === 'off' ? null : t('mcp.reconnect'),
    transport: shown.transport
      ? { label: t('mcp.transport'), value: shown.transport }
      : null,
    error:
      status === 'failed' && err ? { title: t('mcp.error'), text: err } : null,
    tools: tools.length > 0 ? { title: t('mcp.tools'), items: tools } : null,
    prompts:
      prompts.length > 0 ? { title: t('mcp.prompts'), items: prompts } : null,
  }
}

/** The session's MCP servers for a panel that reconnects them and turns them on or off, as /mcp does. */
export function useMcpPanel(
  api: Pick<
    PwCodeApi,
    'useSessionMcpServers' | 'reconnectMcpServer' | 'setMcpServerEnabled'
  >,
  {
    machine,
    sessionId,
    open,
    subscribe,
  }: {
    machine: string
    sessionId: string
    open: boolean
    /** The session's feed, as `usePwCodeConversation`'s `subscribe` gives it. */
    subscribe: (listener: (event: StreamEvent) => void) => () => void
  }
) {
  const t = usePwCodeTranslations('agents')
  const { data, error, isLoading, mutate } = api.useSessionMcpServers(
    machine,
    sessionId,
    open
  )
  const [pending, setPending] = useState<ReadonlyMap<string, McpAction>>(
    () => new Map()
  )
  const [refusal, setRefusal] = useState<unknown>(null)
  const shown = useRef(open)

  useEffect(() => {
    shown.current = open
    if (!open) {
      setRefusal(null)
    }
  }, [open])

  // The machine sends a changed server's status before it answers; the read after the answer covers it.
  const answering = useRef(new Set<string>())
  // A server that connects, fails or changes in another window reads again.
  useRefreshOn(
    open,
    subscribe,
    ['mcp_status'],
    mutate,
    event => !!event.mcp && answering.current.has(event.mcp.server)
  )

  const run = useCallback(
    (name: string, action: McpAction) => {
      if (pending.has(name)) {
        return
      }
      setPending(current => new Map(current).set(name, action))
      answering.current.add(name)
      setRefusal(null)
      const sent =
        action === 'reconnect'
          ? api.reconnectMcpServer(machine, sessionId, name)
          : api.setMcpServerEnabled(
              machine,
              sessionId,
              name,
              action === 'enable'
            )
      // A reconnect can take a minute; its refusal no longer belongs once the panel closed.
      const refuse = (error: unknown) => {
        if (shown.current) {
          setRefusal(error)
        }
      }
      void sent
        .then(({ error }) => {
          if (error) {
            refuse(error)
          }
        }, refuse)
        .then(() => {
          answering.current.delete(name)
          return mutate()
        })
        .finally(() =>
          setPending(current => {
            const rest = new Map(current)
            rest.delete(name)
            return rest
          })
        )
    },
    [api, machine, sessionId, pending, mutate]
  )

  const toggle = useCallback(
    (name: string) => {
      const server = data?.find(s => s.name === name)
      if (server) {
        run(name, server.disabled ? 'enable' : 'disable')
      }
    },
    [data, run]
  )
  const reconnect = useCallback((name: string) => run(name, 'reconnect'), [run])

  const rows = useMemo(
    () =>
      (data ?? []).map(server => rowOf(server, pending.get(server.name), t)),
    [data, pending, t]
  )
  return {
    title: t('mcp.title'),
    description: t('mcp.description'),
    /** Nothing read yet. */
    loading: open && !data && isLoading,
    /** Why the list couldn't be read. */
    error,
    rows,
    /** Why the list shows nothing, and the command that adds a server. */
    empty:
      data && rows.length === 0
        ? {
            title: t('mcp.empty'),
            terminal: {
              label: t('mcp.addInTerminal'),
              command: 'pw piko mcp add',
            },
          }
        : null,
    /** Why the machine refused the last change. */
    refusal,
    toggle,
    reconnect,
  }
}
