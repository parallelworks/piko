import { createTranslator } from 'use-intl'
import agents from '../locales/en/agents.json'
import type { PwCodeTranslator } from './messages'
import type { PwCodeSession } from './session'
import {
  composerState,
  machineHint,
  rememberSentPrompt,
  sessionLabel,
  sessionStateText,
  sessionStatusText,
} from './wording'

const t = ((key: string, vars?: Record<string, string | number>) =>
  vars
    ? `${key}:${Object.values(vars).join(',')}`
    : key) as unknown as PwCodeTranslator<'agents'>

const base = {
  unreachable: false,
  archived: false,
  machineName: 'mac-studio',
  staleFor: 'now',
  liveHost: undefined,
  t,
}

describe('composerState', () => {
  it('lets an archived session be messaged, saying that sending restores it', () => {
    const s = composerState({ ...base, archived: true, status: 'idle' })
    expect(s.locked).toBe(false)
    expect(s.placeholder).toBe('detail.composerArchived')
    expect(s.hint).toBe('detail.footerArchived')
  })

  it('locks an archived session for anything that keeps a message from it', () => {
    const s = composerState({
      ...base,
      archived: true,
      status: 'live_elsewhere',
      liveHost: 'hpc-login-01',
    })
    expect(s.locked).toBe(true)
    expect(s.placeholder).toBe('detail.composerLiveElsewhere:hpc-login-01')
  })

  it('names the dead machine ahead of the archive, since restore needs it', () => {
    const s = composerState({
      ...base,
      archived: true,
      unreachable: true,
      status: 'idle',
    })
    expect(s.placeholder).toBe('detail.composerUnreachable:mac-studio')
  })

  it('lets a live session be messaged', () => {
    const s = composerState({ ...base, status: 'running' })
    expect(s.locked).toBe(false)
    expect(s.hint).toBe('')
  })

  // The daemon refuses a turn while an approval is pending, so an open
  // composer would take text it cannot deliver.
  it('locks while an approval is pending', () => {
    const s = composerState({ ...base, status: 'awaiting_approval' })
    expect(s.locked).toBe(true)
    expect(s.hint).toBe('detail.footerAwaiting')
  })

  it('asks for an answer while only questions are pending', () => {
    const ask = { kind: 'ask' } as const
    const s = composerState({
      ...base,
      status: 'awaiting_approval',
      approvals: [ask, ask],
    })
    expect(s.locked).toBe(true)
    expect(s.placeholder).toBe('detail.composerAwaitingAnswer')
    expect(s.hint).toBe('detail.footerAwaitingAnswer')
    const mixed = composerState({
      ...base,
      status: 'awaiting_approval',
      approvals: [ask, { kind: 'confirm' }],
    })
    expect(mixed.hint).toBe('detail.footerAwaiting')
  })

  it('locks while a ! command runs, naming it', () => {
    const s = composerState({ ...base, status: 'idle', shellRun: 'make test' })
    expect(s.locked).toBe(true)
    expect(s.hint).toBe('detail.footerShellRunning:make test')
  })

  it('locks when another host holds the lease, naming it', () => {
    const s = composerState({
      ...base,
      status: 'live_elsewhere',
      liveHost: 'hpc-login-01',
    })
    expect(s.locked).toBe(true)
    expect(s.placeholder).toBe('detail.composerLiveElsewhere:hpc-login-01')
  })

  // An unreachable machine cannot take a message whatever the session says.
  it('lets the machine outrank the session status', () => {
    const s = composerState({
      ...base,
      unreachable: true,
      staleFor: '14m',
      status: 'running',
    })
    expect(s.locked).toBe(true)
    expect(s.placeholder).toBe('detail.composerUnreachable:mac-studio')
    expect(s.hint).toBe('detail.footerUnreachable:14m')
  })
})

describe('sessionStatusText', () => {
  it('names the host that holds a session', () => {
    expect(
      sessionStatusText({ status: 'live_elsewhere', liveHost: 'laptop' }, t)
    ).toBe('status.live_elsewhere:laptop')
  })

  it('reads a session held only by questions as needing an answer', () => {
    const status = 'awaiting_approval'
    expect(sessionStatusText({ status, approvals: [{ kind: 'ask' }] }, t)).toBe(
      'status.awaiting_answer'
    )
    expect(
      sessionStatusText({ status, approvals: [{ kind: 'plan' }] }, t)
    ).toBe('status.awaiting_approval:')
    expect(sessionStatusText({ status, approvals: [] }, t)).toBe(
      'status.awaiting_approval:'
    )
  })
})

describe('sessionLabel', () => {
  const session = (over: Partial<PwCodeSession>) => over as PwCodeSession

  it('prefers the name, then the auto name, then the first message', () => {
    expect(
      sessionLabel(session({ name: 'n', autoName: 'a', preview: 'p' }), t)
    ).toBe('n')
    expect(sessionLabel(session({ autoName: 'a', preview: 'p' }), t)).toBe('a')
    expect(sessionLabel(session({ preview: 'p' }), t)).toBe('p')
  })

  it.each(['name', 'autoName', 'preview'] as const)(
    'renders emoji shortcodes in the %s without changing stored text',
    field => {
      const value = ':eyes: Review :thumbsup: :+1:'
      const s = session({ [field]: value })
      expect(sessionLabel(s, t)).toBe('👀 Review 👍 👍')
      expect(s[field]).toBe(value)
    }
  )

  it.each([
    [':EYES: Review :Woman_Technologist:', '👀 Review 👩‍💻'],
    ['Fix (:eyes:)! :rocket::tada:', 'Fix (👀)! 🚀🎉'],
    ['👀 Review :heart:', '👀 Review ❤️'],
    [
      ':unknown: :eyes :constructor: :__proto__:',
      ':unknown: :eyes :constructor: :__proto__:',
    ],
    [
      'https://example.com:8080/path 12:30',
      'https://example.com:8080/path 12:30',
    ],
  ])('renders %s as %s', (name, expected) => {
    expect(sessionLabel(session({ name }), t)).toBe(expected)
  })

  it('shows a prompt sent from here until the machine lists one', () => {
    const started = session({ machineId: 'm1', id: 'sent-1' })
    rememberSentPrompt('m1', 'sent-1', '  Fix the\n\n  flaky build [Image #1] ')
    expect(sessionLabel(started, t)).toBe('Fix the flaky build')
    expect(sessionLabel({ ...started, preview: 'listed' }, t)).toBe('listed')
    expect(sessionLabel({ ...started, autoName: 'Flaky build' }, t)).toBe(
      'Flaky build'
    )
    expect(sessionLabel(session({ machineId: 'm2', id: 'sent-1' }), t)).toBe(
      'sidebar.untitled'
    )
  })

  it('previews a sent prompt the way the machine will', () => {
    rememberSentPrompt('m1', 'sent-2', '[Image #1] [Image #2]')
    expect(sessionLabel(session({ machineId: 'm1', id: 'sent-2' }), t)).toBe(
      '[Image #1] [Image #2]'
    )
    rememberSentPrompt('m1', 'sent-3', 'x'.repeat(81))
    expect(sessionLabel(session({ machineId: 'm1', id: 'sent-3' }), t)).toBe(
      `${'x'.repeat(80)}...`
    )
    rememberSentPrompt('m1', 'sent-4', ' \n ')
    expect(sessionLabel(session({ machineId: 'm1', id: 'sent-4' }), t)).toBe(
      'sidebar.untitled'
    )
  })

  // The id reads as a machine artefact, not a name.
  it('never falls back to the id', () => {
    expect(sessionLabel(session({ id: '20260914-163622-5c8d9abc' }), t)).toBe(
      'sidebar.untitled'
    )
  })
})

const messages = { agents }

describe('sessionStateText', () => {
  const english = createTranslator({
    locale: 'en',
    messages,
    namespace: 'agents',
  })

  it('reads the machine when it is down, and the session otherwise', () => {
    const s = { status: 'running' } as const
    expect(sessionStateText(s, { status: 'connected' }, english)).toBe(
      'running'
    )
    expect(sessionStateText(s, undefined, english)).toBe('running')
    expect(sessionStateText(s, { status: 'no_daemon' }, english)).toBe(
      'piko not running'
    )
  })

  it('reads a machine status it does not know as unreachable', () => {
    expect(
      sessionStateText({ status: 'idle' }, { status: 'rebooting' }, english)
    ).toBe('unreachable')
  })
})

describe('machineHint', () => {
  const english = createTranslator({
    locale: 'en',
    messages,
    namespace: 'agents',
  })

  it('says nothing about a connected machine', () => {
    expect(machineHint({ status: 'connected' }, english)).toBeNull()
  })

  it('says a computer reconnecting is back in a moment', () => {
    expect(
      machineHint(
        { status: 'reconnecting', error: 'daemon is reconnecting' },
        english
      )
    ).toEqual({ text: 'Reconnecting. Its sessions are back in a moment.' })
  })

  it('names the agent version that is too old, with what went wrong', () => {
    expect(
      machineHint(
        { status: 'unsupported_agent', agentVersion: '1.2', error: 'boom' },
        english
      )
    ).toEqual({
      text: 'Agent 1.2 is too old. Sessions cannot be read from it.',
      detail: 'boom',
    })
  })

  it("says a computer's own pw is too old, with no agent to blame", () => {
    expect(
      machineHint(
        { kind: 'local', status: 'unsupported_agent', agentVersion: 'v7.90.0' },
        english
      )?.text
    ).toBe(
      'pw v7.90.0 on this computer is too old for sessions on the web. Run pw upgrade there to update it.'
    )
    expect(
      machineHint({ kind: 'local', status: 'unsupported_agent' }, english)?.text
    ).toBe(
      'pw on this computer is too old for sessions on the web. Run pw upgrade there to update it.'
    )
  })

  it('reads any other status as not responding', () => {
    expect(machineHint({ status: 'rebooting' }, english)?.text).toBe(
      'Not responding. Its sessions cannot be read until it is back.'
    )
  })

  it('says a workspace not answering is starting, or how to update its pw', () => {
    expect(
      machineHint({ kind: 'workspace', status: 'unreachable' }, english)?.text
    ).toBe(
      "Your workspace isn't running yet. It starts while this app is open, which can take a minute."
    )
    expect(
      machineHint(
        { kind: 'workspace', status: 'unsupported_agent', agentVersion: '1.2' },
        english
      )?.text
    ).toBe(
      'The pw in your workspace is too old for piko sessions. Restart your workspace to update it.'
    )
  })

  it('says a workspace that is starting is on its way', () => {
    expect(
      machineHint({ kind: 'workspace', status: 'starting' }, english)?.text
    ).toBe('Your workspace is starting, which can take a minute.')
    expect(
      sessionStateText({ status: 'idle' }, { status: 'starting' }, english)
    ).toBe('starting')
  })

  it('says a running workspace whose daemon did not start is not running piko', () => {
    expect(
      machineHint({ kind: 'workspace', status: 'no_daemon' }, english)?.text
    ).toBe(
      'piko is not running on this machine. Run pw piko in a terminal there to start it.'
    )
  })

  // The platform's own words for a sandbox's state are English only.
  it('says what a sandbox is doing, and why one failed', () => {
    expect(
      machineHint({ status: 'stopped', error: 'stopped (en)' }, english)
    ).toEqual({
      text: 'The sandbox is stopped. Start it again to continue its sessions.',
    })
    expect(machineHint({ status: 'starting' }, english)?.text).toBe(
      'The sandbox is starting. Its sessions can be read once it runs.'
    )
    expect(
      machineHint({ status: 'failed', error: 'ImagePullBackOff' }, english)
    ).toEqual({
      text: "The sandbox didn't start. Start it again to retry.",
      detail: 'ImagePullBackOff',
    })
  })
})

describe('sessionStateText for a sandbox', () => {
  const english = createTranslator({
    locale: 'en',
    messages,
    namespace: 'agents',
  })

  it("names a sandbox's state rather than calling it unreachable", () => {
    const session = { status: 'idle' as const }
    expect(sessionStateText(session, { status: 'stopped' }, english)).toBe(
      'stopped'
    )
    expect(sessionStateText(session, { status: 'starting' }, english)).toBe(
      'starting'
    )
  })
})
