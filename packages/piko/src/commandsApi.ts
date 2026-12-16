// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { ToolCallPart } from '@parallelworks/ui/ai/headless'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { PwCodeClient, PwCodeResult, Schemas } from './apiClient'
import { createQuery } from './query'
import { type SlashAction, shellCommand, slashAction } from './command'

type Palette = Schemas['AgentPalette']

type RoutedAction = Exclude<SlashAction, { kind: 'message' | 'archive' }>

export type CommandOutcome =
  | { kind: 'output'; text: string }
  /** The machine filed the answer in the transcript, which draws it. */
  | { kind: 'filed' }
  | { kind: 'compacted' }
  | { kind: 'cleared'; newId: string }
  | { kind: 'send'; text: string }
  | { kind: 'refused'; error: unknown }
  | { kind: 'none' }

export interface SlashDeps {
  machine: string
  sessionId: string
  palette: Palette | null
  loadPalette: () => Promise<Palette | null>
  planOnMachine: (path: string) => string
  onOutput: (command: string, text: string) => void
  /** stop is why the owner's hook asked that the model not react to the run; replyId is the reply the machine draws it in. */
  onShellRun: (
    command: string,
    output: string,
    stop: string | undefined,
    replyId: string | undefined
  ) => Promise<void> | void
  onCompacted: () => void
  /** A command starts on the machine. The call it may return ends it once the
   *  command settles: `filed`, the machine filed its record for the next read.
   *  The feed's `command_started` names the request by `requestId`. */
  onRunning?: (
    command: string,
    kind: RoutedAction['kind'],
    requestId: string
  ) => ((filed: boolean) => void) | undefined
  onCleared: (newId: string) => void
  /** Archives the open session the way the host's own archive action does, keeping its lists in step. */
  onArchive: () => Promise<void> | void
  onRefused: (error: unknown) => void
}

// The terminal holds its ctrl+b hint back as long, off commands that end before anyone could press it.
export const backgroundOfferDelayMs = 2000

/** The tool whose running calls the machine can move to the background. */
export const BACKGROUND_TOOL = 'Bash'

export function runsInBackgroundTool(
  part: Pick<ToolCallPart, 'name' | 'status'>
): boolean {
  return part.name === BACKGROUND_TOOL && part.status === 'running'
}

/** The offer to move a turn's commands to the background sits under each of
 *  its running `BACKGROUND_TOOL` calls, once the session makes it. */
export function offersBackground(
  part: Pick<ToolCallPart, 'name' | 'status'>,
  background: { offered: boolean } | null | undefined
): boolean {
  return !!background?.offered && runsInBackgroundTool(part)
}

function planOutcome(
  plan: Schemas['AgentPlanResult'],
  args: string,
  planOnMachine: (path: string) => string
): CommandOutcome {
  switch (plan.action) {
    case 'answer':
      return { kind: 'output', text: plan.output ?? '' }
    case 'show':
      return { kind: 'filed' }
    case 'turn':
      return { kind: 'send', text: args }
    case 'open':
      return { kind: 'output', text: planOnMachine(plan.planPath ?? '') }
    default:
      return { kind: 'none' }
  }
}

/** Unique across windows, which may each run commands on one session. `crypto` is not on Hermes. */
function newRequestId(): string {
  return `${Date.now()}-${Math.random()}`
}

/** The machine files the command into the transcript itself, /compact with its summary. */
function filedByMachine(outcome: CommandOutcome): boolean {
  return outcome.kind === 'compacted' || outcome.kind === 'filed'
}

function settle(
  outcome: CommandOutcome,
  command: string,
  deps: SlashDeps
): string | null {
  switch (outcome.kind) {
    case 'send':
      return outcome.text
    case 'output':
      if (outcome.text) {
        deps.onOutput(command, outcome.text)
      }
      return null
    case 'compacted':
      // The refetched transcript shows the /compact with its summary.
      deps.onCompacted()
      return null
    case 'cleared':
      deps.onCleared(outcome.newId)
      return null
    case 'refused':
      deps.onRefused(outcome.error)
      return null
    default:
      return null
  }
}

export function commandsApi(client: PwCodeClient) {
  const useQuery = createQuery(client)
  // Kept for the visit, so a session opened again lists its commands at once while they refresh.
  const palettes = new Map<string, Palette>()
  // Each session's latest palette read; an older one that answers after it would keep a stale menu.
  const newestPalettes = new Map<string, Promise<Palette | null>>()
  const keepPalette = (
    key: string,
    request: Promise<Palette | null>,
    data: Palette | undefined
  ) => {
    if (data && newestPalettes.get(key) === request) {
      palettes.set(key, data)
    }
  }

  /** Runs /goal with the terminal's arguments, answering with the goal as the
   *  call left it. A bare `edit` only reads it. */
  function runGoal(
    machine: string,
    id: string,
    args: string
  ): Promise<PwCodeResult<Schemas['AgentGoalResult']>> {
    return client.POST('/api/code/machines/{machine}/sessions/{id}/goal', {
      params: { path: { machine, id } },
      body: { args },
    })
  }

  function runCommand(
    machine: string,
    id: string,
    name: string,
    args: string
  ): Promise<PwCodeResult<Schemas['AgentCommandOutput']>> {
    return client.POST('/api/code/machines/{machine}/sessions/{id}/commands', {
      params: { path: { machine, id } },
      body: { name, args },
    })
  }

  /** Runs a command against the session's daemon, answering with what the
   *  host owes next. /plan's actions follow the terminal's, except that opening
   *  the plan file needs the machine's own editor. */
  async function runSlashAction(
    machine: string,
    id: string,
    action: RoutedAction,
    planOnMachine: (path: string) => string,
    requestId?: string
  ): Promise<CommandOutcome> {
    const path = { params: { path: { machine, id } } }
    switch (action.kind) {
      case 'clear': {
        const { data, error } = await client.POST(
          '/api/code/machines/{machine}/sessions/{id}/clear',
          path
        )
        return error
          ? { kind: 'refused', error }
          : { kind: 'cleared', newId: data.id }
      }
      case 'compact': {
        const { data, error } = await client.POST(
          '/api/code/machines/{machine}/sessions/{id}/compact',
          {
            ...path,
            body: {
              focus: action.focus,
              ...(requestId ? { client: requestId } : {}),
            },
          }
        )
        if (error) {
          return { kind: 'refused', error }
        }
        return data.compacted
          ? { kind: 'compacted' }
          : { kind: 'output', text: data.output }
      }
      case 'goal': {
        const { error } = await runGoal(machine, id, action.args)
        return error ? { kind: 'refused', error } : { kind: 'filed' }
      }
      case 'plan': {
        const { data, error } = await client.POST(
          '/api/code/machines/{machine}/sessions/{id}/plan',
          { ...path, body: { args: action.args } }
        )
        return error
          ? { kind: 'refused', error }
          : planOutcome(data, action.args, planOnMachine)
      }
      case 'command': {
        const { data, error } = await runCommand(
          machine,
          id,
          action.name,
          action.args
        )
        return error
          ? { kind: 'refused', error }
          : {
              kind: 'output',
              text: [data.output, data.note].filter(Boolean).join('\n\n'),
            }
      }
    }
  }

  async function runShell(command: string, deps: SlashDeps): Promise<void> {
    const { data, error } = await client.POST(
      '/api/code/machines/{machine}/sessions/{id}/shell',
      {
        params: { path: { machine: deps.machine, id: deps.sessionId } },
        body: { command },
      }
    )
    if (error) {
      deps.onRefused(error)
      return
    }
    await deps.onShellRun(command, data.output, data.stop, data.replyId)
  }

  /** Runs typed text that is a command or a `!` shell escape, answering with
   *  what still goes to the session as a message, or null once it was taken. */
  async function resolveTyped(
    text: string,
    deps: SlashDeps
  ): Promise<string | null> {
    const command = shellCommand(text)
    if (command !== null) {
      if (command) {
        await runShell(command, deps)
      }
      return null
    }
    if (!text.trimStart().startsWith('/')) {
      return text
    }
    const action = slashAction(text, deps.palette ?? (await deps.loadPalette()))
    if (action.kind === 'message') {
      return text
    }
    if (action.kind === 'archive') {
      await deps.onArchive()
      return null
    }
    const typed = text.trim()
    const requestId = newRequestId()
    const end = deps.onRunning?.(typed, action.kind, requestId)
    let outcome: CommandOutcome = { kind: 'none' }
    try {
      outcome = await runSlashAction(
        deps.machine,
        deps.sessionId,
        action,
        deps.planOnMachine,
        requestId
      )
    } finally {
      end?.(filedByMachine(outcome))
    }
    return settle(outcome, typed, deps)
  }

  /** The session's palette, loaded the first time the composer reads as a
   *  command: loading attaches a saved session, which viewing must not do. */
  function usePalette(
    machine: string,
    sessionId: string
  ): {
    palette: Palette | null
    loading: boolean
    load: () => Promise<Palette | null>
    /** Drops the kept palette, and reads it again if it was read. */
    reload: () => void
  } {
    const key = `${machine}/${sessionId}`
    const [palette, setPalette] = useState(() => palettes.get(key) ?? null)
    const [fetching, setFetching] = useState(false)
    const loading = useRef<Promise<Palette | null> | null>(null)

    useEffect(() => {
      setPalette(palettes.get(key) ?? null)
      setFetching(false)
      loading.current = null
    }, [key])

    const load = useCallback(() => {
      if (!loading.current) {
        setFetching(true)
        const request: Promise<Palette | null> = client
          .GET('/api/code/machines/{machine}/sessions/{id}/palette', {
            params: { path: { machine, id: sessionId } },
          })
          .then(
            ({ data }) => {
              keepPalette(key, request, data)
              if (loading.current === request) {
                setFetching(false)
                if (data) {
                  setPalette(data)
                } else {
                  // A failed load is retried on the next command.
                  loading.current = null
                }
              }
              return data ?? null
            },
            (error: unknown) => {
              if (loading.current === request) {
                setFetching(false)
                loading.current = null
              }
              throw error
            }
          )
        loading.current = request
        newestPalettes.set(key, request)
      }
      return loading.current
    }, [key, machine, sessionId])

    const reload = useCallback(() => {
      palettes.delete(key)
      if (loading.current) {
        loading.current = null
        void load().catch(() => {})
      }
    }, [key, load])

    // A palette kept from before stands while it refreshes.
    return { palette, loading: fetching && !palette, load, reload }
  }

  /** What a session started in workspace could run first, loaded once the composer reads as a command. */
  function useWorkspacePalette(
    machine: string | undefined,
    workspace: string,
    model: string | null | undefined
  ): { palette: Palette | null; loading: boolean; load: () => void } {
    const [wanted, setWanted] = useState(false)
    const load = useCallback(() => setWanted(true), [])
    const { data, isLoading } = useQuery(
      '/api/code/machines/{machine}/palette',
      wanted && machine && workspace.startsWith('/')
        ? {
            params: {
              path: { machine },
              query: { workspace, ...(model ? { model } : {}) },
            },
          }
        : null,
      { shouldRetryOnError: false }
    )
    return { palette: data ?? null, loading: isLoading, load }
  }

  /** Offers to move the Bash commands a turn waits on to the background, as
   *  ctrl+b does in the terminal. */
  function useBackgroundCommands({
    machine,
    sessionId,
    running,
    onError,
  }: {
    machine: string
    sessionId: string
    running: boolean
    onError: (error: unknown) => void
  }): { offered: boolean; moving: boolean; move: () => Promise<void> } {
    const [offered, setOffered] = useState(false)
    const [moving, setMoving] = useState(false)
    useEffect(() => {
      setOffered(false)
      if (!running) {
        return
      }
      const timer = setTimeout(() => setOffered(true), backgroundOfferDelayMs)
      return () => clearTimeout(timer)
    }, [running])
    const move = useCallback(async () => {
      setMoving(true)
      const { error } = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/background',
        { params: { path: { machine, id: sessionId } } }
      )
      setMoving(false)
      if (error) {
        onError(error)
      }
    }, [machine, onError, sessionId])
    const shown = running && offered
    return useMemo(
      () => ({ offered: shown, moving, move }),
      [shown, moving, move]
    )
  }

  /** Asks the session for a recap of where it stands, which arrives on its
   *  event feed. The machine declines while its recaps are off. */
  function requestRecap(
    machine: string,
    id: string,
    signal?: AbortSignal
  ): Promise<PwCodeResult<undefined>> {
    return client.POST('/api/code/machines/{machine}/sessions/{id}/recap', {
      params: { path: { machine, id } },
      ...(signal ? { signal } : {}),
    })
  }

  return {
    runGoal,
    runCommand,
    runSlashAction,
    resolveTyped,
    usePalette,
    useWorkspacePalette,
    useBackgroundCommands,
    requestRecap,
  }
}
