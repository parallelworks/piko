// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { createTranslator } from 'use-intl'
import messages from '../locales/en'
import { intlWrapper } from '../test/sessionHost'
import type { PwCodeMachine } from './machine'
import { pwUpdateNotice, usePwUpdate } from './pwUpdate'

const english = createTranslator({
  locale: 'en',
  messages,
  namespace: 'agents',
})

type Machine = Pick<
  PwCodeMachine,
  'id' | 'name' | 'os' | 'pwVersion' | 'pwBuild' | 'pwUpdate' | 'pwUpgrade'
>

const machine = (over: Partial<Machine> = {}): Machine => ({
  id: 'm1',
  name: 'lab-workstation',
  pwVersion: 'v7.142.0',
  pwBuild: 'v7.142.0',
  pwUpgrade: true,
  pwUpdate: { version: 'v7.143.0', state: 'available' },
  ...over,
})

describe('pwUpdateNotice', () => {
  it('says nothing when the machine runs the newest pw', () => {
    expect(pwUpdateNotice(machine({ pwUpdate: undefined }), english)).toBeNull()
    expect(pwUpdateNotice(undefined, english)).toBeNull()
  })

  it('offers the newer pw, and the button that installs it', () => {
    expect(pwUpdateNotice(machine(), english)).toEqual({
      key: 'm1:v7.143.0:available',
      state: 'available',
      tone: 'neutral',
      text: 'pw v7.143.0 is available for lab-workstation, which runs v7.142.0.',
      progress: undefined,
      action: 'Update pw',
    })
  })

  it('names a canary build by build, since builds share a release', () => {
    const canary = machine({
      pwBuild: 'v7.142.0-build.20',
      pwUpdate: {
        version: 'v7.142.0-build.21',
        canary: true,
        state: 'available',
      },
    })
    expect(pwUpdateNotice(canary, english)?.text).toBe(
      'pw v7.142.0-build.21 is available for lab-workstation, which runs v7.142.0-build.20.'
    )
  })

  it('says how to install it where its daemon predates /upgrade', () => {
    const notice = pwUpdateNotice(machine({ pwUpgrade: false }), english)
    expect(notice?.text).toBe(
      'pw v7.143.0 is available for lab-workstation, which runs v7.142.0. Run pw upgrade there to install it.'
    )
    expect(notice?.action).toBeUndefined()
  })

  it('warns that the last install failed, and offers another try', () => {
    const notice = pwUpdateNotice(
      machine({
        pwUpdate: {
          version: 'v7.143.0',
          state: 'available',
          error: 'download: status 502',
        },
      }),
      english
    )
    expect(notice).toMatchObject({
      tone: 'warning',
      text: "pw v7.143.0 didn't install on lab-workstation: download: status 502",
      action: 'Try again',
    })
  })

  it('follows an install from download to the switch', () => {
    const installing = pwUpdateNotice(
      machine({
        pwUpdate: { version: 'v7.143.0', state: 'installing', progress: 42 },
      }),
      english
    )
    expect(installing).toMatchObject({
      key: 'm1:v7.143.0:installing',
      text: 'Installing pw v7.143.0 on lab-workstation',
      progress: 42,
      action: undefined,
    })
    // The daemon's automatic install reports no progress, which is not 0%.
    expect(
      pwUpdateNotice(
        machine({ pwUpdate: { version: 'v7.143.0', state: 'installing' } }),
        english
      )?.progress
    ).toBeUndefined()
    const installed = (os: string) =>
      pwUpdateNotice(
        machine({ os, pwUpdate: { version: 'v7.143.0', state: 'installed' } }),
        english
      )?.text
    expect(installed('darwin')).toBe(
      "pw v7.143.0 is installed on lab-workstation. Its sessions move onto it as each finishes what it's doing."
    )
    expect(installed('windows')).toBe(
      'pw v7.143.0 is installed on lab-workstation. pw code switches to it once no session there is open.'
    )
  })

  it('says only an administrator can install it, with no button', () => {
    const notice = pwUpdateNotice(
      machine({
        pwUpdate: {
          version: 'v7.143.0',
          state: 'needs_admin',
          path: '/usr/local/bin/pw',
        },
      }),
      english
    )
    expect(notice).toMatchObject({
      text: 'pw v7.143.0 is available for lab-workstation, but only an administrator can replace /usr/local/bin/pw there.',
      action: undefined,
    })
  })
})

describe('usePwUpdate', () => {
  function render(
    info: Machine,
    upgrade: Parameters<typeof usePwUpdate>[0]['upgrade'],
    archived = false
  ) {
    const recheck = vi.fn()
    const notify = vi.fn()
    const onError = vi.fn()
    const hook = renderHook(
      () =>
        usePwUpdate({
          upgrade,
          machine: { machine: info, recheck },
          sessionId: 's1',
          archived,
          notify,
          onError,
        }),
      { wrapper: intlWrapper() }
    )
    return { hook, recheck, notify, onError }
  }

  it('runs /upgrade on the session, shows the answer, and reads the machine again', async () => {
    const upgrade = vi.fn(async () => ({ answer: 'Installing pw v7.143.0.' }))
    const { hook, recheck, notify, onError } = render(
      machine({ id: 'm-run' }),
      upgrade
    )

    act(() => hook.result.current.update())
    expect(hook.result.current.starting).toBe(true)
    await waitFor(() => expect(hook.result.current.starting).toBe(false))
    expect(upgrade).toHaveBeenCalledWith('m-run', 's1')
    expect(notify).toHaveBeenCalledWith('Installing pw v7.143.0.')
    expect(onError).not.toHaveBeenCalled()
    expect(recheck).toHaveBeenCalled()
  })

  it('shows why the daemon refused', async () => {
    const refusal = { code: 'owner_mismatch' }
    const upgrade = vi.fn(async () => ({ error: refusal }))
    const { hook, notify, onError } = render(
      machine({ id: 'm-refused' }),
      upgrade
    )

    act(() => hook.result.current.update())
    await waitFor(() => expect(onError).toHaveBeenCalledWith(refusal))
    expect(notify).not.toHaveBeenCalled()
  })

  it('keeps a dismissed notice away until the update changes', () => {
    const upgrade = vi.fn()
    const first = render(machine({ id: 'm-dismissed' }), upgrade)
    expect(first.hook.result.current.notice).not.toBeNull()
    act(() => first.hook.result.current.dismiss())
    expect(first.hook.result.current.notice).toBeNull()

    // Set aside for the page, so another session on the machine doesn't bring it back.
    expect(
      render(machine({ id: 'm-dismissed' }), upgrade).hook.result.current.notice
    ).toBeNull()

    const installing = machine({
      id: 'm-dismissed',
      pwUpdate: { version: 'v7.143.0', state: 'installing', progress: 3 },
    })
    expect(render(installing, upgrade).hook.result.current.notice?.state).toBe(
      'installing'
    )

    const failed = machine({
      id: 'm-dismissed',
      pwUpdate: { version: 'v7.143.0', state: 'available', error: 'boom' },
    })
    expect(render(failed, upgrade).hook.result.current.notice?.tone).toBe(
      'warning'
    )
  })

  it('offers no button on an archived session, which /upgrade would restore', () => {
    const upgrade = vi.fn()
    const { hook } = render(machine({ id: 'm-archived' }), upgrade, true)
    expect(hook.result.current.notice).toMatchObject({
      state: 'available',
      action: undefined,
    })
    act(() => hook.result.current.update())
    expect(upgrade).not.toHaveBeenCalled()
  })
})
