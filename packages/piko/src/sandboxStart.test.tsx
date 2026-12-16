// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { createTranslator, IntlProvider } from 'use-intl'
import agents from '../locales/en/agents.json'
import jaAgents from '../locales/ja/agents.json'
import { fakeApi, type Reply } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'
import {
  BUILT_IN_SKILLS,
  DAEMON_COMMANDS,
  DAEMON_PROMPT_COMMANDS,
} from './daemonCommands'
import en from './locales/en'
import es from './locales/es'
import ja from './locales/ja'
import ko from './locales/ko'
import zh from './locales/zh'
import { pwCodeLocales } from './messages'
import type { PwCodeSandboxTarget } from './sandboxes'
import {
  sandboxPromptRefusal,
  sandboxSizeMenu,
  sandboxStartControls,
  sandboxStartMenu,
  sandboxStartSources,
  sandboxTargetDescription,
  useSandboxStart,
} from './sandboxStart'

const english = createTranslator({
  locale: 'en',
  messages: { agents },
  namespace: 'agents',
})

const japanese = createTranslator({
  locale: 'ja',
  messages: { agents: jaAgents },
  namespace: 'agents',
})

const format = { list: (values: Iterable<string>) => [...values].join(', ') }

const namespace = {
  name: 'team-a',
  sizes: [
    { name: 'small', cpu: '500m', memory: '512Mi' },
    { name: 'large', cpu: '4', memory: '16Gi' },
  ],
  permissionCeiling: 'auto',
  idleMinutes: 30,
  retentionDays: 7,
  sharedVolumes: [{ claimName: 'datasets', writable: true }],
  groups: [] as string[] | null,
  others: false,
}

const targets = { clusters: [{ name: 'kind-dev', namespaces: [namespace] }] }

const started = {
  id: 'm1',
  name: 'team-a',
  kind: 'pod',
  owner: 'carol',
  status: 'starting',
  claudeCodeAllowed: false,
}

function wrapper({ children }: { children: ReactNode }) {
  return (
    <IntlProvider locale='en' timeZone='UTC' messages={en}>
      <SWRConfig
        value={{
          provider: () => new Map(),
          shouldRetryOnError: false,
          dedupingInterval: 0,
        }}
      >
        {children}
      </SWRConfig>
    </IntlProvider>
  )
}

async function renderStart(
  answered: unknown = targets,
  start: Reply = { body: started }
) {
  const fake = fakeApi(call => {
    if (call.path === '/api/code/sandbox-targets') {
      return { body: answered }
    }
    if (call.method === 'POST' && call.path === '/api/code/sandboxes') {
      return start
    }
    return { status: 404 }
  })
  const api = createPwCodeApi(fake.client)
  const onStarted = vi.fn()
  const hook = renderHook(() => useSandboxStart({ api, onStarted }), {
    wrapper,
  })
  await waitFor(() => expect(hook.result.current.offered).toBe(true))
  return { ...hook, fake, onStarted }
}

function firstTarget(start: { targets: PwCodeSandboxTarget[] }) {
  const target = start.targets[0]
  if (!target) {
    throw new Error('no target')
  }
  return target
}

const session = {
  prompt: 'fix the build',
  model: 'org:openai/gpt-5',
  effort: '' as const,
  allocation: undefined,
  permissionMode: 'auto' as const,
}

describe('useSandboxStart', () => {
  it('offers each namespace under New sandbox, and starts at its first size', async () => {
    const { result } = await renderStart()
    const menu = sandboxStartMenu(result.current, english, format)
    expect(menu?.label).toBe('New sandbox')
    expect(menu?.targets.map(t => [t.label, t.description])).toEqual([
      ['team-a on kind-dev', 'A new Kubernetes sandbox'],
    ])
    act(() => menu?.targets[0]?.pick())
    expect(result.current.choice).toMatchObject({
      cluster: 'kind-dev',
      namespace: 'team-a',
      size: 'small',
      permissionCeiling: 'auto',
    })
    expect(
      sandboxStartMenu(result.current, english, format)?.targets[0]?.checked
    ).toBe(true)
  })

  it('lists a cluster that did not answer, disabled, and offers none of it', async () => {
    const { result } = await renderStart({
      clusters: [
        ...targets.clusters,
        { name: 'eks-prod', namespaces: null, error: 'dial tcp: i/o timeout' },
      ],
    })
    const menu = sandboxStartMenu(result.current, english, format)
    expect(menu?.targets.map(t => t.label)).toEqual(['team-a on kind-dev'])
    expect(menu?.down.map(d => [d.label, d.description])).toEqual([
      ['eks-prod', english('start.sandboxClusterDown')],
    ])
  })

  it('offers no sandbox where no cluster lets the reader start one', async () => {
    const fake = fakeApi(() => ({ body: { clusters: [] } }))
    const api = createPwCodeApi(fake.client)
    const { result } = renderHook(
      () => useSandboxStart({ api, onStarted: vi.fn() }),
      { wrapper }
    )
    await waitFor(() => expect(fake.calls).toHaveLength(1))
    expect(result.current.offered).toBe(false)
    expect(sandboxStartMenu(result.current, english, format)).toBeNull()
  })

  it('starts it with what the route takes, and opens its page', async () => {
    const { result, fake, onStarted } = await renderStart()
    act(() => result.current.choose(firstTarget(result.current)))
    act(() => result.current.pickSize('large'))
    let ok = false
    await act(async () => {
      ok = await result.current.start({
        ...session,
        effort: 'high',
        allocation: 'alloc-1',
      })
    })
    expect(ok).toBe(true)
    expect(fake.calls.find(c => c.method === 'POST')?.body).toEqual({
      cluster: 'kind-dev',
      namespace: 'team-a',
      size: 'large',
      model: 'org:openai/gpt-5',
      prompt: 'fix the build',
      allocation: 'alloc-1',
      effort: 'high',
      permissionMode: 'auto',
    })
    expect(onStarted).toHaveBeenCalledWith(started)
  })

  it("bills no allocation to the reader's own provider", async () => {
    const { result, fake } = await renderStart()
    act(() => result.current.choose(firstTarget(result.current)))
    await act(async () => {
      await result.current.start({
        ...session,
        model: 'josh:local/qwen',
        allocation: 'alloc-1',
      })
    })
    expect(fake.calls.find(c => c.method === 'POST')?.body).not.toHaveProperty(
      'allocation'
    )
  })

  it('uses read-only when the composer hands it an unsupported plan mode', async () => {
    const { result, fake } = await renderStart()
    act(() => result.current.choose(firstTarget(result.current)))
    await act(async () => {
      expect(
        await result.current.start({ ...session, permissionMode: 'plan' })
      ).toBe(true)
    })
    expect(fake.calls.find(c => c.method === 'POST')?.body).toMatchObject({
      permissionMode: 'read-only',
    })
  })

  it('needs a prompt, a model, no images and no command, and keeps the prompt when refused', async () => {
    const { result, fake, onStarted } = await renderStart(targets, {
      status: 403,
      body: { code: 'agents_sandbox_forbidden', message: 'no' },
    })
    act(() => result.current.choose(firstTarget(result.current)))
    const refused = async (
      over: Partial<typeof session> & { images?: number }
    ) => {
      let ok = true
      await act(async () => {
        ok = await result.current.start({ ...session, ...over })
      })
      expect(ok).toBe(false)
      return result.current.refusal
    }
    expect(await refused({ prompt: ' ' })).toBe(
      english('start.sandboxNeedsPrompt')
    )
    expect(await refused({ model: 'gpt-5' })).toBe(
      english('start.sandboxNeedsModel')
    )
    expect(await refused({ images: 1 })).toBe(english('start.sandboxNoImages'))
    expect(await refused({ prompt: '/goal tests pass' })).toBe(
      english('start.sandboxNoCommand', { command: '/goal' })
    )
    expect(await refused({ prompt: '/help me' })).toBe(
      english('start.sandboxNoCommand', { command: '/help' })
    )
    expect(await refused({ prompt: '/deploy staging' })).toBe(
      english('start.sandboxUnsupportedCommand', { command: '/deploy' })
    )
    expect(await refused({ prompt: '/loop /code-review 12' })).toBe(
      english('start.sandboxSecondCommand', {
        command: '/loop',
        next: '/code-review',
      })
    )
    expect(await refused({ prompt: '/code-review run !`date`' })).toBe(
      english('start.sandboxNoShell', { command: '/code-review' })
    )
    expect(fake.calls.filter(c => c.method === 'POST')).toEqual([])
    expect(await refused({})).toBeNull()
    expect(result.current.error).toMatchObject({
      code: 'agents_sandbox_forbidden',
    })
    expect(onStarted).not.toHaveBeenCalled()
  })

  it('refuses a source the start would refuse beside those picked, and keeps shared volumes only in their namespace', async () => {
    const { result } = await renderStart({
      clusters: [
        {
          name: 'kind-dev',
          namespaces: [namespace, { ...namespace, name: 'team-b' }],
        },
      ],
    })
    act(() => result.current.choose(firstTarget(result.current)))
    act(() => {
      expect(
        result.current.addSource({ kind: 'repository', url: 'acme/app' })
      ).toBeUndefined()
      result.current.addSource({ kind: 'volume', volume: 'datasets' })
    })
    let refusal: string | undefined
    act(() => {
      refusal = result.current.addSource({
        kind: 'repository',
        url: 'acme/app',
      })
    })
    expect(refusal).toBe(english('sources.alreadyPicked'))
    expect(result.current.sources).toHaveLength(2)
    act(() => result.current.choose(result.current.targets[1] ?? null))
    expect(result.current.sources).toEqual([
      { kind: 'repository', url: 'acme/app' },
    ])
    act(() => result.current.choose(null))
    expect(result.current.sources).toEqual([])
  })
})

describe('sandboxPromptRefusal', () => {
  const refusal = (prompt: string) => sandboxPromptRefusal(prompt, english)

  it("refuses each of the daemon's built-ins but those it runs as a message", () => {
    expect(DAEMON_COMMANDS).toEqual(
      expect.arrayContaining(['help', 'rc', 'claude-code', 'retry'])
    )
    for (const name of DAEMON_COMMANDS) {
      expect(refusal(`/${name} now`)).toBe(
        english('start.sandboxNoCommand', { command: `/${name}` })
      )
    }
  })

  it('starts from /loop and each skill compiled into piko', () => {
    expect(DAEMON_PROMPT_COMMANDS).toContain('loop')
    expect(BUILT_IN_SKILLS).toContain('code-review')
    for (const name of [...DAEMON_PROMPT_COMMANDS, ...BUILT_IN_SKILLS]) {
      expect(refusal(`/${name} now`)).toBeUndefined()
    }
  })

  it.each(pwCodeLocales)(
    'names each command a sandbox can start from in %s',
    locale => {
      const t = createTranslator({
        locale,
        messages: { en, es, ja, ko, zh }[locale],
        namespace: 'agents',
      })
      expect(
        t('start.sandboxUnsupportedCommand', { command: '/x' }).match(
          /\/[\w-]+/g
        )
      ).toEqual([
        '/x',
        ...DAEMON_PROMPT_COMMANDS.map(name => `/${name}`),
        ...BUILT_IN_SKILLS.map(name => `/${name}`),
      ])
    }
  )

  it.each([
    '/loop 10m check the build',
    '/loop 10m then /code-review',
    '/code-review /help',
    'Fix the failing test',
    '/home/ada/repo has a failing test',
    '/foo.bar is broken',
    'Run /help for me',
    '/help﻿me',
  ])('starts a sandbox from %s', prompt => {
    expect(refusal(prompt)).toBeUndefined()
  })

  it.each([
    ['/Help', '/Help'],
    ['/exit', '/exit'],
    ['/plugin:deploy now', '/plugin:deploy'],
    ['/mcp__github__pr 12', '/mcp__github__pr'],
    ['/models x', '/models'],
    ['/code-reviewer', '/code-reviewer'],
  ])('refuses %s, which a sandbox has no skill for', (prompt, command) => {
    expect(refusal(prompt)).toBe(
      english('start.sandboxUnsupportedCommand', { command })
    )
  })

  it.each([
    ['/loop\n/code-review', '/loop', '/code-review'],
    ['/code-review /loop 5m check', '/code-review', '/loop'],
  ])(
    'refuses %s, which the session refuses as stacking',
    (prompt, command, next) => {
      expect(refusal(prompt)).toBe(
        english('start.sandboxSecondCommand', { command, next })
      )
    }
  )

  it.each([
    ['/loop 5m check !`git status`', '/loop'],
    ['/activate ```!\nls\n```', '/activate'],
  ])(
    "refuses %s, whose shell a remotely started session won't run",
    (prompt, command) => {
      expect(refusal(prompt)).toBe(english('start.sandboxNoShell', { command }))
    }
  )

  it('keeps the shell markers it refuses as they are typed', () => {
    expect(refusal('/loop !`date`')).toBe(
      "A new sandbox's session won't run shell (!` or ```!) given to /loop. Remove it to start the sandbox."
    )
    expect(sandboxPromptRefusal('/loop !`date`', japanese)).toBe(
      '新しいサンドボックスのセッションは、/loop に渡されたシェル（!` または ```!）を実行しません。削除してからサンドボックスを起動してください。'
    )
  })

  it('splits a command from its words on the spaces the daemon splits on', () => {
    expect(refusal('\u0085/help\u0085me')).toBe(
      english('start.sandboxNoCommand', { command: '/help' })
    )
  })
})

describe('sandboxTargetDescription', () => {
  it('names who else can reach a namespace’s sandboxes, or that the platform couldn’t check', () => {
    expect(
      sandboxTargetDescription(
        { groups: ['ml', 'ops'], others: false },
        english,
        format
      )
    ).toBe(english('start.sandboxTargetShared', { groups: 'ml, ops' }))
    expect(
      sandboxTargetDescription(
        { groups: ['ml'], others: true },
        english,
        format
      )
    ).toBe(english('start.sandboxTargetSharedOthers', { groups: 'ml' }))
    expect(
      sandboxTargetDescription({ groups: [], others: true }, english, format)
    ).toBe(english('start.sandboxTargetOthers'))
    expect(
      sandboxTargetDescription(
        { groups: undefined, others: false },
        english,
        format
      )
    ).toBe(english('start.sandboxTargetUnchecked'))
  })
})

describe('a picked namespace’s size and sources', () => {
  const choice = {
    cluster: 'kind-dev',
    namespace: 'team-a',
    sizes: namespace.sizes,
    permissionCeiling: 'auto',
    sharedVolumes: [
      { claimName: 'datasets', writable: true },
      { claimName: 'models', writable: false },
    ],
    groups: [],
    others: false,
    size: 'large',
  }

  it('offers each size, with the one picked checked', () => {
    const pickSize = vi.fn()
    const menu = sandboxSizeMenu({ choice, pickSize }, english)
    expect(menu?.current).toBe('large')
    expect(menu?.options.map(o => [o.label, o.checked])).toEqual([
      ['small · 500m CPU · 512Mi', false],
      ['large · 4 CPU · 16Gi', true],
    ])
    menu?.options[0]?.pick()
    expect(pickSize).toHaveBeenCalledWith('small')
    expect(sandboxSizeMenu({ choice: null, pickSize }, english)).toBeNull()
    expect(
      sandboxSizeMenu({ choice: { ...choice, sizes: [] }, pickSize }, english)
    ).toBeNull()
  })

  it('counts the sources picked, and offers only the shared volumes not picked yet', () => {
    const sources = sandboxStartSources(
      {
        choice,
        sources: [{ kind: 'volume', volume: 'datasets', writable: true }],
      },
      english
    )
    expect(sources?.label).toBe('1 source')
    expect(sources?.rows.map(r => [r.folder, r.pending])).toEqual([
      ['datasets', true],
    ])
    expect(sources?.volumes.map(v => v.claimName)).toEqual(['models'])
    expect(
      sandboxStartSources({ choice: null, sources: [] }, english)
    ).toBeNull()
  })
})

describe('sandboxStartControls', () => {
  it('takes no Claude Code account, which a sandbox can’t sign in with, and holds the rest while it starts', () => {
    expect(sandboxStartControls(false)).toEqual({
      disabled: {
        model: false,
        effort: false,
        allocation: false,
        account: true,
        accountChip: true,
        images: false,
      },
      canStart: true,
    })
    expect(sandboxStartControls(true).disabled.model).toBe(true)
  })
})
