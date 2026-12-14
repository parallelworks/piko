import { createTranslator } from 'use-intl'
import agents from '../locales/en/agents.json'
import ja from '../locales/ja/agents.json'
import type { Schemas } from './apiClient'
import type { PwCodeTranslator } from './messages'
import { machineSetupGuide, RC_SETUP, setupGuideShown } from './setupGuide'

const translator = (locale: string, messages: typeof agents) =>
  createTranslator({
    locale,
    messages: { agents: messages },
    namespace: 'agents',
  }) as unknown as PwCodeTranslator<'agents'>

const t = translator('en', agents)

type Machine = Schemas['AgentMachine']

const machine = (over: Partial<Machine> = {}): Machine => ({
  id: 'm1',
  name: 'mac-studio',
  kind: 'local',
  owner: 'carol',
  status: 'connected',
  remoteStart: false,
  claudeCodeAllowed: false,
  ...over,
})

const workspace = machine({
  id: 'workspace',
  name: 'workspace',
  kind: 'workspace',
  remoteStart: true,
})

describe('setupGuideShown', () => {
  it('stands until one of the reader’s computers lets a session start here', () => {
    expect(setupGuideShown([])).toBe(true)
    expect(setupGuideShown([workspace])).toBe(true)
    expect(
      setupGuideShown([machine({ kind: 'cloud', remoteStart: true })])
    ).toBe(true)
    expect(setupGuideShown([machine()])).toBe(true)
    expect(setupGuideShown([workspace, machine({ remoteStart: true })])).toBe(
      false
    )
  })

  // A sleeping laptop that was set up reports remote start off, so asking to connect a computer would be wrong.
  it('waits while one of the reader’s computers is listed but not answering', () => {
    expect(
      setupGuideShown([workspace, machine({ status: 'unreachable' })])
    ).toBe(false)
    expect(
      setupGuideShown([
        workspace,
        machine({ kind: 'cloud', status: 'unreachable' }),
      ])
    ).toBe(true)
  })

  it('waits while one of the reader’s computers is reconnecting', () => {
    expect(
      setupGuideShown([workspace, machine({ status: 'reconnecting' })])
    ).toBe(false)
  })
})

describe('machineSetupGuide', () => {
  it('starts by connecting a computer, with the command that does all of it', () => {
    const guide = machineSetupGuide([workspace], t)
    expect(guide.title).toBe('Use piko on your own computer')
    expect(guide.progress).toBe('0 of 2 done')
    expect(guide.hide).toBe('Hide this guide')
    expect(guide.steps.map(s => [s.key, s.state])).toEqual([
      ['connect', 'current'],
      ['start', 'pending'],
    ])
    expect(guide.steps[0]?.text).toEqual({
      before: 'In piko on the computer, run ',
      command: RC_SETUP,
      after: '. It shows up here within a few seconds.',
    })
    expect(guide.steps[1]?.text).toBeUndefined()
    expect(guide.ceiling.text).toEqual({
      before: 'Up to Auto, unless you choose otherwise in ',
      command: RC_SETUP,
      after:
        '. File edits are applied without asking. An automatic reviewer approves or denies most actions that would ask you.',
    })
  })

  it('ticks off a connected computer and names it in the step left', () => {
    const guide = machineSetupGuide(
      [
        workspace,
        machine({ id: 'gone', name: 'old-box', status: 'unreachable' }),
        machine({ remoteMaxPermissionMode: 'accept-edits' }),
      ],
      t
    )
    expect(guide.progress).toBe('1 of 2 done')
    expect(guide.steps.map(s => s.state)).toEqual(['done', 'current'])
    expect(guide.steps[0]?.text).toEqual({
      before: 'mac-studio is connected.',
    })
    expect(guide.steps[1]?.text).toEqual({
      before: "mac-studio doesn't allow it yet. Run ",
      command: RC_SETUP,
      after: ' there and answer Yes to its first question.',
    })
    expect(guide.ceiling.text).toEqual({
      before:
        'On mac-studio, up to Accept edits. File edits are applied without asking. The workspace can be changed without your review. ',
      command: RC_SETUP,
      after: ' changes it.',
    })
  })

  it('falls back to the default ceiling when the computer reports none it knows', () => {
    const guide = machineSetupGuide(
      [machine({ remoteMaxPermissionMode: '' })],
      t
    )
    expect(guide.ceiling.text.before).toBe(
      'Up to Auto, unless you choose otherwise in '
    )
  })

  // Japanese puts the command mid-sentence, so the text around it must stay whole on both sides.
  it('keeps the command where the language puts it', () => {
    const guide = machineSetupGuide([], translator('ja', ja))
    expect(guide.steps[0]?.text).toEqual({
      before: 'そのコンピューターの piko で ',
      command: RC_SETUP,
      after: ' を実行します。数秒でここに表示されます。',
    })
  })
})
