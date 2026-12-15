import type { EffortLevel, PermissionMode } from '@parallelworks/ui/ai/headless'
import { useState } from 'react'
import type { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import {
  type PwCodeSandboxSourceBody,
  type PwCodeSandboxTarget,
  type PwCodeSharedVolume,
  sandboxClustersDown,
  sandboxTargetKey,
  sandboxTargets,
} from './sandboxes'
import {
  type PwCodeSourceRow,
  pickedSourceRow,
  sourcePickRefusal,
} from './sandboxSources'
import type { PwCodeStartControls } from './startSession'

type Translate = PwCodeTranslator<'agents'>
type ListFormat = Pick<ReturnType<typeof useFormatter>, 'list'>

// Go's unicode.IsSpace, which the daemon splits a command from its words on: \s without U+FEFF, and with U+0085.
const GO_SPACE =
  '\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000'
const INVOCATION = new RegExp(`^[${GO_SPACE}]*\\/([^${GO_SPACE}]+)([\\s\\S]*)$`)
const COMMAND_NAME = /^[\w:-]+$/

/** The daemon's built-in commands and aliases but /loop, which a session refuses as a message. */
const BUILT_IN_COMMANDS = new Set([
  'add-dir',
  'agents',
  'allocation',
  'approve',
  'archive',
  'auth',
  'autocompact',
  'claude-code',
  'clear',
  'compact',
  'cost',
  'diff',
  'effort',
  'fork',
  'goal',
  'help',
  'hooks',
  'mcp',
  'model',
  'permissions',
  'plan',
  'rc',
  'recap',
  'remote-control',
  'rename',
  'resume',
  'retry',
  'rewind',
  'settings',
  'skills',
  'status',
  'subtask',
  'tasks',
  'upgrade',
  'usage',
  'version',
  'web',
])

/** What a new sandbox's session runs as a command: /loop and the skills compiled into piko. */
const SANDBOX_COMMANDS = [
  'loop',
  'activate',
  'code-review',
  'diagnose-run',
  'security-review',
]

/** Why a new sandbox's session would refuse a prompt as its first message, said only once its pod runs. */
export function sandboxPromptRefusal(
  prompt: string,
  t: Translate
): string | undefined {
  const sent = INVOCATION.exec(prompt)
  const name = sent?.[1] ?? ''
  if (!(COMMAND_NAME.test(name) || name.startsWith('mcp__'))) {
    return undefined
  }
  const command = `/${name}`
  if (BUILT_IN_COMMANDS.has(name)) {
    return t('start.sandboxNoCommand', { command })
  }
  if (!SANDBOX_COMMANDS.includes(name)) {
    return t('start.sandboxUnsupportedCommand', { command })
  }
  const rest = sent?.[2] ?? ''
  const next = INVOCATION.exec(rest)?.[1]
  if (next !== undefined && SANDBOX_COMMANDS.includes(next)) {
    return t('start.sandboxSecondCommand', { command, next: `/${next}` })
  }
  // A session the platform starts is driven remotely, and the daemon runs no shell given to a command remotely.
  if (rest.includes('!`') || rest.includes('```!')) {
    return t('start.sandboxNoShell', { command })
  }
  return undefined
}

/** A namespace picked for a new sandbox, and the size it starts at. */
export interface PwCodeSandboxChoice extends PwCodeSandboxTarget {
  size: string
}

/** The first session of a new sandbox, as the start page's composer has it. */
export interface PwCodeSandboxSession {
  prompt: string
  /** Images waiting to go with the prompt, which a sandbox can't take. */
  images?: number | undefined
  model: string | undefined
  effort: EffortLevel | ''
  allocation: string | undefined
  permissionMode: PermissionMode
}

/** The namespaces a new sandbox can start in, the one picked, what it starts with, and starting it. `onStarted`
 *  opens the new sandbox's page, where it's followed while it starts. */
export function useSandboxStart({
  api,
  onStarted,
}: {
  api: Pick<PwCodeApi, 'useSandboxTargets' | 'startSandbox'>
  onStarted: (machine: Schemas['AgentMachine']) => void
}) {
  const t = usePwCodeTranslations('agents')
  const { data, mutate } = api.useSandboxTargets()
  const targets = sandboxTargets(data?.clusters)
  const down = sandboxClustersDown(data?.clusters)
  const [choice, setChoice] = useState<PwCodeSandboxChoice | null>(null)
  const [sources, setSources] = useState<PwCodeSandboxSourceBody[]>([])
  const [starting, setStarting] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [refusal, setRefusal] = useState<string | null>(null)

  const choose = (target: PwCodeSandboxTarget | null) => {
    setError(null)
    setRefusal(null)
    setChoice(target && { ...target, size: target.sizes[0]?.name ?? '' })
    const sameNamespace =
      !!target &&
      !!choice &&
      sandboxTargetKey(target) === sandboxTargetKey(choice)
    // A shared volume belongs to its namespace.
    setSources(current =>
      !target
        ? []
        : sameNamespace
          ? current
          : current.filter(s => s.kind !== 'volume')
    )
  }

  /** Starts a sandbox for the prompt and opens its page; false keeps the prompt. */
  const start = async (session: PwCodeSandboxSession): Promise<boolean> => {
    if (!choice) {
      return false
    }
    setError(null)
    if (!session.prompt.trim()) {
      setRefusal(t('start.sandboxNeedsPrompt'))
      return false
    }
    if (session.images) {
      setRefusal(t('start.sandboxNoImages'))
      return false
    }
    const promptRefusal = sandboxPromptRefusal(session.prompt, t)
    if (promptRefusal) {
      setRefusal(promptRefusal)
      return false
    }
    if (!session.model?.includes('/')) {
      setRefusal(t('start.sandboxNeedsModel'))
      return false
    }
    setRefusal(null)
    const body: Schemas['StartSandboxBody'] = {
      cluster: choice.cluster,
      namespace: choice.namespace,
      model: session.model,
      prompt: session.prompt,
      ...(choice.size ? { size: choice.size } : {}),
      ...(sources.length > 0 ? { sources } : {}),
      ...(session.allocation ? { allocation: session.allocation } : {}),
      ...(session.effort ? { effort: session.effort } : {}),
      permissionMode: session.permissionMode,
    }
    setStarting(true)
    const { data: machine, error: refused } = await api
      .startSandbox(body)
      .catch((thrown: unknown) => ({ data: undefined, error: thrown }))
      .finally(() => setStarting(false))
    if (refused || !machine) {
      setError(refused)
      return false
    }
    onStarted(machine)
    return true
  }

  return {
    targets,
    /** The clusters that didn't say which namespaces the reader may use. */
    down,
    /** Something to list under New sandbox, if only why there is nothing. */
    offered: targets.length > 0 || down.length > 0,
    /** Asks the clusters again. */
    recheck: () => void mutate(),
    choice,
    choose,
    pickSize: (size: string) =>
      setChoice(current => current && { ...current, size }),
    /** What goes in the new sandbox's work directory before its session starts. */
    sources,
    /** Picks a source, or says, in words, why the start would refuse it beside the others. */
    addSource: (source: PwCodeSandboxSourceBody): string | undefined => {
      const refused = sourcePickRefusal(sources, source, t)
      if (!refused) {
        setSources(current => [...current, source])
      }
      return refused
    },
    removeSource: (index: number) =>
      setSources(current => current.filter((_, i) => i !== index)),
    start,
    starting,
    /** A refusal from the platform, for the host's error message. */
    error,
    /** What the composer still needs, in words. */
    refusal,
  }
}

export type PwCodeSandboxStart = ReturnType<typeof useSandboxStart>

/** What a new sandbox's start lets the composer change: a model as soon as one can be picked, and no Claude Code
 *  account, which a sandbox can't sign in with yet. */
export function sandboxStartControls(starting: boolean): PwCodeStartControls {
  return {
    disabled: {
      model: starting,
      effort: starting,
      allocation: starting,
      account: true,
      accountChip: true,
      images: starting,
    },
    canStart: true,
  }
}

/** A namespace as the start page's menu describes it: who else can reach a sandbox there, as far as the platform
 *  could check. */
export function sandboxTargetDescription(
  target: Pick<PwCodeSandboxTarget, 'groups' | 'others'>,
  t: Translate,
  format: ListFormat
): string {
  const { groups, others } = target
  if (!groups) {
    return t('start.sandboxTargetUnchecked')
  }
  if (groups.length === 0) {
    return others
      ? t('start.sandboxTargetOthers')
      : t('start.sandboxTargetDescription')
  }
  const list = format.list(groups)
  return others
    ? t('start.sandboxTargetSharedOthers', { groups: list })
    : t('start.sandboxTargetShared', { groups: list })
}

/** The start page's New sandbox submenu: each namespace a sandbox can start in, then the clusters that didn't say,
 *  disabled. Null when there's nothing to list. */
export interface PwCodeSandboxStartMenu {
  label: string
  targets: {
    key: string
    label: string
    description: string
    checked: boolean
    pick: () => void
  }[]
  down: { label: string; description: string; recheck: () => void }[]
}

export function sandboxStartMenu(
  start: Pick<
    PwCodeSandboxStart,
    'offered' | 'targets' | 'down' | 'choice' | 'choose' | 'recheck'
  >,
  t: Translate,
  format: ListFormat
): PwCodeSandboxStartMenu | null {
  if (!start.offered) {
    return null
  }
  const picked = start.choice && sandboxTargetKey(start.choice)
  return {
    label: t('start.newSandbox'),
    targets: start.targets.map(target => ({
      key: sandboxTargetKey(target),
      label: sandboxChoiceLabel(target, t),
      description: sandboxTargetDescription(target, t, format),
      checked: sandboxTargetKey(target) === picked,
      pick: () => start.choose(target),
    })),
    down: start.down.map(cluster => ({
      label: cluster,
      description: t('start.sandboxClusterDown'),
      recheck: start.recheck,
    })),
  }
}

/** What the composer's machine chip says for the namespace picked, in place of a machine. */
export function sandboxChoiceLabel(
  choice: Pick<PwCodeSandboxChoice, 'namespace' | 'cluster'>,
  t: Translate
): string {
  return t('start.sandboxTarget', {
    namespace: choice.namespace,
    cluster: choice.cluster,
  })
}

/** Which of the picked namespace's sizes the new sandbox starts at; null without a namespace or sizes to pick. */
export function sandboxSizeMenu(
  start: Pick<PwCodeSandboxStart, 'choice' | 'pickSize'>,
  t: Translate
): {
  label: string
  current: string
  options: { name: string; label: string; checked: boolean; pick: () => void }[]
} | null {
  const { choice } = start
  if (!choice || choice.sizes.length === 0) {
    return null
  }
  return {
    label: t('start.sizeLabel'),
    current: choice.size,
    options: choice.sizes.map(s => ({
      name: s.name,
      label: t('start.sizeOption', {
        name: s.name,
        cpu: s.cpu,
        memory: s.memory,
      }),
      checked: s.name === choice.size,
      pick: () => start.pickSize(s.name),
    })),
  }
}

/** What the new sandbox starts with in its work directory, for the composer's chip and the list it opens: the
 *  sources picked, and the namespace's shared volumes not picked yet. Null without a namespace. */
export function sandboxStartSources(
  start: Pick<PwCodeSandboxStart, 'choice' | 'sources'>,
  t: Translate
): {
  label: string
  rows: PwCodeSourceRow[]
  volumes: PwCodeSharedVolume[]
} | null {
  const { choice, sources } = start
  if (!choice) {
    return null
  }
  return {
    label: t('sources.chip', { count: sources.length }),
    rows: sources.map(pickedSourceRow),
    volumes: choice.sharedVolumes.filter(
      v => !sources.some(s => s.kind === 'volume' && s.volume === v.claimName)
    ),
  }
}
