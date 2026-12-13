// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import { intlWrapper } from '../test/sessionHost'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import en from './locales/en'
import { useSkillsPanel } from './skills'

type StreamEvent = Schemas['AgentStreamEvent']

const skillsPath = '/api/code/machines/m1/sessions/s1/skills'
const commandsPath = '/api/code/machines/m1/sessions/s1/commands'
const words = en.agents.skills

const listing: Schemas['AgentSkills'] = {
  skills: [
    {
      name: 'activate',
      description: 'Answer questions about ACTIVATE',
      source: 'user',
      path: '/home/a/.agents/skills/activate',
      userInvocable: true,
      modelInvocable: true,
      trust: 'implicit',
      tokens: 344,
    },
    {
      name: 'code-review',
      description: 'Review a diff for bugs',
      source: 'built-in',
      userInvocable: true,
      modelInvocable: true,
      tokens: 1234,
    },
    {
      name: 'deploy',
      argumentHint: '[env]',
      description: 'Ships the service to staging',
      source: 'project',
      path: '/repo/.agents/skills/deploy',
      disabled: true,
      userInvocable: true,
      modelInvocable: true,
      tokens: 12,
    },
    {
      name: 'impeccable',
      description: 'Designs interfaces',
      source: 'project',
      path: '/repo/.agents/skills/impeccable',
      userInvocable: true,
      modelInvocable: true,
      active: true,
      trust: 'required',
      allowedTools: ['Bash(node *)', 'Read'],
      tokens: 1200,
    },
    {
      name: 'lint',
      description: 'Lints on its own',
      source: 'project',
      path: '/repo/.agents/skills/lint',
      modelInvocable: true,
      overModelLimit: true,
      tokens: 80,
    },
    {
      name: 'release',
      command: true,
      source: 'project',
      path: '/repo/.claude/commands/release.md',
      userInvocable: true,
      trust: 'required',
      allowedTools: ['Bash(git *)'],
    },
  ],
  problems: [
    {
      path: '/repo/.agents/skills/impeccable/reference/broken.md',
      reason: 'bad front matter',
    },
    { path: '/repo/.agents/skills/broken/SKILL.md', reason: 'missing name' },
  ],
}

function feed() {
  const listeners = new Set<(event: StreamEvent) => void>()
  return {
    subscribe: (listener: (event: StreamEvent) => void) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    emit: (event: StreamEvent) => {
      for (const listener of listeners) {
        listener(event)
      }
    },
    listening: () => listeners.size,
  }
}

function renderSkills(
  command: (call: Call) => Reply | Promise<Reply> = () => ({
    body: { output: 'ok' },
  }),
  initial: { open: boolean; running: boolean } = {
    open: true,
    running: false,
  },
  read: () => Reply = () => ({ body: listing })
) {
  const fake = fakeApi(call =>
    call.path === skillsPath ? read() : command(call)
  )
  const api = createPwCodeApi(fake.client)
  const events = feed()
  const hook = renderHook(
    props =>
      useSkillsPanel(api, {
        machine: 'm1',
        sessionId: 's1',
        machineName: 'lab-workstation',
        subscribe: events.subscribe,
        ...props,
      }),
    { initialProps: initial, wrapper: intlWrapper() }
  )
  const reads = () => fake.calls.filter(c => c.path === skillsPath)
  const sent = () =>
    fake.calls.filter(c => c.path === commandsPath).map(c => c.body)
  return { ...fake, ...hook, events, reads, sent }
}

const names = (panel: ReturnType<typeof useSkillsPanel>) =>
  panel.groups.map(g => [g.label, g.rows.map(r => r.name)])

const row = (panel: ReturnType<typeof useSkillsPanel>, name: string) =>
  panel.groups.flatMap(g => g.rows).find(r => r.name === name)

describe('useSkillsPanel', () => {
  it('reads the skills only once the panel opens', async () => {
    const { result, rerender, reads } = renderSkills(undefined, {
      open: false,
      running: false,
    })
    expect(reads()).toHaveLength(0)
    expect(result.current.groups).toEqual([])

    rerender({ open: true, running: false })
    expect(result.current.loading).toBe(true)
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(reads()).toHaveLength(1)
  })

  it('groups the skills by where each comes from, then the custom commands', async () => {
    const { result } = renderSkills()
    await waitFor(() => expect(result.current.groups).not.toEqual([]))
    expect(names(result.current)).toEqual([
      ['Project', ['deploy', 'impeccable', 'lint']],
      ['Personal', ['activate']],
      ['Built-in', ['code-review']],
      ['Custom commands', ['release']],
    ])
    expect(result.current.title).toBe(words.title)
    expect(result.current.description).toBe(
      'Turning a skill on or off applies to every session on lab-workstation.'
    )
  })

  it("tags each row with what keeps it from running, a command's row having no switch", async () => {
    const { result } = renderSkills()
    await waitFor(() => expect(result.current.groups).not.toEqual([]))
    const tags = (name: string) =>
      row(result.current, name)?.tags.map(t => [t.label, t.tone])

    expect(row(result.current, 'deploy')?.on).toBe(false)
    expect(tags('deploy')).toEqual([['Off', 'muted']])
    expect(tags('impeccable')).toEqual([
      ['Needs trust', 'warning'],
      ['In use', 'info'],
    ])
    expect(tags('lint')).toEqual([["Can't be run", 'warning']])
    expect(tags('activate')).toEqual([])
    expect(row(result.current, 'release')?.on).toBeNull()
    expect(tags('release')).toEqual([['Needs trust', 'warning']])
  })

  it('details a skill as the terminal does', async () => {
    const { result } = renderSkills()
    await waitFor(() => expect(result.current.groups).not.toEqual([]))

    const impeccable = row(result.current, 'impeccable')
    expect(impeccable?.facts.map(f => [f.label, f.value])).toEqual([
      ['Usage', '/impeccable'],
      ['Who can run it', 'You and the model'],
      ['Context', 'About 1.2K tokens'],
      ['Allowed tools', 'Bash(node *), Read'],
      ['Path', '/repo/.agents/skills/impeccable'],
    ])
    expect(impeccable?.trust).toEqual({
      label: 'Trust',
      text: 'Needed before its shell commands and allowed tools run.',
      warning: true,
      terminal: {
        label: words.trustInTerminal,
        command: '/skills trust impeccable',
      },
    })
    expect(impeccable?.problems).toEqual({
      title: words.ownProblems,
      items: [
        {
          path: '/repo/.agents/skills/impeccable/reference/broken.md',
          reason: 'bad front matter',
        },
      ],
    })

    expect(
      row(result.current, 'deploy')?.facts.map(f => [f.label, f.value])
    ).toEqual([
      ['Usage', '/deploy [env]'],
      ['Context', 'Under 20 tokens'],
      ['Path', '/repo/.agents/skills/deploy'],
    ])
    expect(
      row(result.current, 'code-review')?.facts.map(f => [f.label, f.value])
    ).toEqual([
      ['Usage', '/code-review'],
      ['Who can run it', 'You and the model'],
      ['Context', 'About 1.2K tokens'],
      ['Path', 'Built into pw'],
    ])
    expect(row(result.current, 'activate')?.trust?.text).toBe(
      'Trusted, as a personal skill.'
    )
    expect(row(result.current, 'lint')?.notes).toEqual([words.hiddenNoName])
    expect(
      row(result.current, 'release')?.facts.map(f => [f.label, f.value])
    ).toEqual([
      ['Usage', '/release'],
      ['Source', 'Project'],
      ['Who can run it', 'Only you'],
      ['Allowed tools', 'Bash(git *)'],
      ['Path', '/repo/.claude/commands/release.md'],
    ])
  })

  it('lists the files no skill owns that failed to load', async () => {
    const { result } = renderSkills()
    await waitFor(() => expect(result.current.problems).not.toBeNull())
    expect(result.current.problems).toEqual({
      title: "1 skill file didn't load",
      items: [
        {
          path: '/repo/.agents/skills/broken/SKILL.md',
          reason: 'missing name',
        },
      ],
    })
  })

  it('searches names and descriptions', async () => {
    const { result } = renderSkills()
    await waitFor(() => expect(result.current.groups).not.toEqual([]))

    act(() => result.current.setQuery('IMP'))
    expect(names(result.current)).toEqual([['Project', ['impeccable']]])
    act(() => result.current.setQuery('staging'))
    expect(names(result.current)).toEqual([['Project', ['deploy']]])
    expect(result.current.empty).toBeNull()

    act(() => result.current.setQuery(' nothing '))
    expect(result.current.groups).toEqual([])
    expect(result.current.empty).toBe('No skills match “nothing”.')
  })

  it('says where to add a skill when the session has none', async () => {
    const { result } = renderSkills(undefined, undefined, () => ({ body: {} }))
    await waitFor(() => expect(result.current.empty).toBe(words.empty))
    expect(result.current.problems).toBeNull()
  })

  it("turns a skill off at once, then shows the machine's answer", async () => {
    const held = heldAnswers()
    let disabled = false
    const { result, reads, sent } = renderSkills(
      held.answer,
      undefined,
      () => ({
        body: {
          ...listing,
          skills: listing.skills?.map(s =>
            s.name === 'impeccable' ? { ...s, disabled } : s
          ),
        },
      })
    )
    await waitFor(() => expect(result.current.groups).not.toEqual([]))

    act(() => result.current.toggle('impeccable'))
    expect(row(result.current, 'impeccable')).toMatchObject({
      on: false,
      changing: true,
    })
    expect(row(result.current, 'impeccable')?.tags[0]?.label).toBe('Off')
    await waitFor(() =>
      expect(sent()).toEqual([{ name: 'skills', args: 'disable impeccable' }])
    )

    disabled = true
    await act(async () =>
      held.release({ body: { output: 'Disabled skill /impeccable.' } })
    )
    await waitFor(() =>
      expect(row(result.current, 'impeccable')?.changing).toBe(false)
    )
    expect(row(result.current, 'impeccable')?.on).toBe(false)
    expect(result.current.note).toBe('Disabled skill /impeccable.')
    expect(reads()).toHaveLength(2)
  })

  it('turns a skill that is off back on', async () => {
    const { result, sent } = renderSkills()
    await waitFor(() => expect(result.current.groups).not.toEqual([]))
    act(() => result.current.toggle('deploy'))
    expect(row(result.current, 'deploy')?.on).toBe(true)
    await waitFor(() =>
      expect(sent()).toEqual([{ name: 'skills', args: 'enable deploy' }])
    )
  })

  it('puts the switch back when the machine refuses', async () => {
    const { result } = renderSkills(() => ({
      status: 403,
      body: { code: 'forbidden', message: 'drive it from the machine' },
    }))
    await waitFor(() => expect(result.current.groups).not.toEqual([]))

    act(() => result.current.toggle('impeccable'))
    await waitFor(() =>
      expect(result.current.refusal).toMatchObject({ code: 'forbidden' })
    )
    await waitFor(() =>
      expect(row(result.current, 'impeccable')?.changing).toBe(false)
    )
    expect(row(result.current, 'impeccable')?.on).toBe(true)
    expect(result.current.note).toBeNull()
  })

  it('reloads the skills as /skills reload does', async () => {
    const held = heldAnswers()
    const { result, sent } = renderSkills(held.answer)
    await waitFor(() => expect(result.current.groups).not.toEqual([]))

    act(() => result.current.reload())
    expect(result.current.reloading).toBe(true)
    await waitFor(() =>
      expect(sent()).toEqual([{ name: 'skills', args: 'reload' }])
    )
    await act(async () =>
      held.release({ body: { output: 'Reloaded 6 skill(s).' } })
    )
    await waitFor(() => expect(result.current.reloading).toBe(false))
    expect(result.current.note).toBe('Reloaded 6 skill(s).')
  })

  it('changes nothing while a turn runs', async () => {
    const { result, sent } = renderSkills(undefined, {
      open: true,
      running: true,
    })
    await waitFor(() => expect(result.current.groups).not.toEqual([]))
    expect(result.current.locked).toBe(words.locked)

    act(() => {
      result.current.toggle('impeccable')
      result.current.reload()
    })
    expect(row(result.current, 'impeccable')?.on).toBe(true)
    expect(sent()).toEqual([])
  })

  it('reads the list again when a skill changes elsewhere, only while open', async () => {
    const { result, rerender, reads, events } = renderSkills()
    await waitFor(() => expect(result.current.groups).not.toEqual([]))
    expect(reads()).toHaveLength(1)

    act(() => events.emit({ seq: 1, type: 'skills_changed' }))
    await waitFor(() => expect(reads()).toHaveLength(2))
    act(() => events.emit({ seq: 2, type: 'turn_start' }))

    rerender({ open: false, running: false })
    expect(events.listening()).toBe(0)
    expect(reads()).toHaveLength(2)
  })
})
