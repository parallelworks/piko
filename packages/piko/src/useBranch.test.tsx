// @vitest-environment jsdom
import { act, waitFor } from '@testing-library/react'
import en from '../locales/en/agents.json'
import { heldAnswers } from '../test/fakeApi'
import {
  detail,
  frames,
  hostApi,
  machine,
  openSession,
  opened,
  session,
} from '../test/sessionHost'
import { HELD_FOR_NEXT_VIEW_MS } from './sessionsApi'
import type { PwCodeHistoryItem } from './types'
import type { OnBranched } from './useBranch'

const branchPath = '/api/code/machines/m1/sessions/s1/branch'
const copy = { machineId: 'm1', id: 's2' }
const asked = { kind: 'user' as const, text: 'Compare these two files' }
const answered = {
  kind: 'assistant' as const,
  text: 'They differ in one line.',
}

function branchable(prompt: PwCodeHistoryItem = asked) {
  const host = hostApi()
  host.state.machine = machine({ branchMessages: true })
  host.state.detail = detail({
    history: [prompt, answered],
    historyRevision: 'r1',
  })
  host.state.routes[`POST ${branchPath}`] = { body: copy }
  return host
}

type Open = ReturnType<typeof openSession>

const view = (open: Open) => open.hook.result.current
const actionFor = (open: Open, id: string | undefined) =>
  view(open).composer.branch?.actionFor(id ?? '')

/** The prompt's and the reply's ids, once each offers a branch. */
async function offered(open: Open) {
  await waitFor(() =>
    expect(
      actionFor(open, view(open).conversation.messages[0]?.id)
    ).toBeDefined()
  )
  const [prompt, reply] = view(open).conversation.messages.map(m => m.id)
  return { prompt, reply }
}

describe('branching from a message', () => {
  it('offers a branch on each prompt and reply, worded for each', async () => {
    const open = await opened(
      openSession(branchable(), { onBranched: vi.fn() })
    )
    const { prompt, reply } = await offered(open)

    expect(actionFor(open, prompt)).toMatchObject({
      label: en.detail.branchUser,
      disabled: false,
    })
    expect(actionFor(open, reply)).toMatchObject({
      label: en.detail.branchAssistant,
      disabled: false,
    })
    expect(actionFor(open, 'elsewhere')).toBeUndefined()
  })

  // The view draws every message again for each new actionFor it is handed.
  it('offers the same branches while the listing changes around them', async () => {
    const open = await opened(
      openSession(branchable(), { onBranched: vi.fn() })
    )
    await offered(open)
    const before = view(open).composer.branch?.actionFor

    frames({
      seq: 1,
      type: 'state',
      state: { model: 'sonnet', name: 'Renamed', autoName: '' },
    })

    expect(view(open).conversation.session?.name).toBe('Renamed')
    expect(view(open).composer.branch?.actionFor).toBe(before)
  })

  it('holds every branch while one is made', async () => {
    const host = branchable()
    const held = heldAnswers()
    host.state.routes[`POST ${branchPath}`] = held.answer
    const onBranched = vi.fn<OnBranched>()
    const open = await opened(openSession(host, { onBranched }))
    const { prompt, reply } = await offered(open)

    act(() => actionFor(open, reply)?.onClick())
    await waitFor(() => expect(actionFor(open, prompt)?.disabled).toBe(true))

    await act(async () => held.release({ body: copy }))
    await waitFor(() => expect(onBranched).toHaveBeenCalledWith(copy))
    expect(actionFor(open, prompt)?.disabled).toBe(false)
  })

  it("leaves a prompt it branches from for the copy's composer, not its own", async () => {
    const host = branchable()
    const onBranched = vi.fn<OnBranched>()
    const open = await opened(openSession(host, { onBranched }))
    const { prompt } = await offered(open)

    act(() => actionFor(open, prompt)?.onClick())

    await waitFor(() => expect(onBranched).toHaveBeenCalledWith(copy))
    expect(host.posts(branchPath).map(call => call.body)).toEqual([
      {
        kind: 'user',
        historyIndex: 0,
        historyRevision: 'r1',
        expectedTotal: 2,
      },
    ])
    expect(view(open).conversation.handedBack).toBe(0)
    expect(host.api.takeBranchDraft('s2')).toEqual({ text: asked.text })
  })

  it('leaves the images the prompt sent with it', async () => {
    const host = branchable()
    const image = {
      placeholder: '[Image #1]',
      path: '/home/carol/.piko/images/1.png',
      mime: 'image/png' as const,
      previewMime: 'image/jpeg',
      preview: 'cHJldmlldw==',
    }
    host.state.routes[`POST ${branchPath}`] = {
      body: { ...copy, draftImages: [image] },
    }
    const onBranched = vi.fn<OnBranched>()
    const open = await opened(openSession(host, { onBranched }))
    const { prompt } = await offered(open)

    act(() => actionFor(open, prompt)?.onClick())

    await waitFor(() => expect(onBranched).toHaveBeenCalledWith(copy))
    expect(host.api.takeBranchDraft('s2')).toEqual({
      text: asked.text,
      images: [
        { placeholder: image.placeholder, path: image.path, mime: image.mime },
      ],
      previews: [{ mime: image.previewMime, data: image.preview }],
    })
  })

  it('leaves a paste the prompt names with it, though the prompt holds none of its text', async () => {
    const paste = {
      placeholder: '[Pasted text #1 +3 lines]',
      id: 1,
      lines: 3,
      bytes: 31,
    }
    const prompt = {
      kind: 'user' as const,
      text: `/review ${paste.placeholder}`,
      pastes: [paste],
    }
    const host = branchable(prompt)
    const onBranched = vi.fn<OnBranched>()
    const open = await opened(openSession(host, { onBranched }))
    const { prompt: id } = await offered(open)

    act(() => actionFor(open, id)?.onClick())

    await waitFor(() => expect(onBranched).toHaveBeenCalledWith(copy))
    expect(host.api.takeBranchDraft('s2')).toEqual({
      text: prompt.text,
      pastes: [paste],
    })
  })

  it.each([
    { text: '!touch ran', left: 'Message: !touch ran' },
    { text: '/clear', left: 'Message: /clear' },
    { text: '/review it', untyped: true, left: 'Message: /review it' },
    { text: '/review it', left: '/review it' },
    { text: '/fix.all it', untyped: true, left: 'Message: /fix.all it' },
    { text: '/déploie it', untyped: true, left: 'Message: /déploie it' },
    {
      text: '/mcp__gh__a/b x',
      untyped: true,
      left: 'Message: /mcp__gh__a/b x',
    },
    {
      text: '/notes.txt is odd',
      untyped: true,
      left: 'Message: /notes.txt is odd',
    },
    { text: '/notes.txt is odd', left: '/notes.txt is odd' },
    {
      kind: 'goal_view' as const,
      toolName: '/goal fix the tests',
      text: 'Goal set',
      left: '/goal fix the tests',
    },
  ])(
    'leaves $left for a prompt that reads $text',
    async ({ left, ...prompt }) => {
      const host = branchable({ kind: 'user', ...prompt })
      const onBranched = vi.fn<OnBranched>()
      const open = await opened(openSession(host, { onBranched }))
      const { prompt: id } = await offered(open)

      act(() => actionFor(open, id)?.onClick())

      await waitFor(() => expect(onBranched).toHaveBeenCalledWith(copy))
      expect(host.api.takeBranchDraft('s2')?.text).toBe(left)
    }
  )

  it("points the files the prompt attached at the copy's own", async () => {
    const attached = (session: string) => [
      `<video name="clip.mov" path="/home/carol/.cache/pw/code-files/${session}/file-1-clip.mov">`,
      `C:\\Users\\carol\\AppData\\Local\\pw\\code-files\\${session}\\file-2-notes.pdf`,
    ]
    const elsewhere = [
      '/home/carol/.cache/pw/code-files/s0/file-3-older.mov',
      '/home/carol/.cache/pw/code-images/s1/image-1.png',
    ]
    const host = branchable({
      kind: 'user',
      text: [...attached('s1'), ...elsewhere].join('\n'),
    })
    const onBranched = vi.fn<OnBranched>()
    const open = await opened(openSession(host, { onBranched }))
    const { prompt } = await offered(open)

    act(() => actionFor(open, prompt)?.onClick())

    await waitFor(() => expect(onBranched).toHaveBeenCalledWith(copy))
    expect(host.api.takeBranchDraft('s2')?.text).toBe(
      [...attached('s2'), ...elsewhere].join('\n')
    )
  })

  it('leaves nothing for the copy of a reply', async () => {
    const host = branchable()
    const onBranched = vi.fn<OnBranched>()
    const open = await opened(openSession(host, { onBranched }))
    const { reply } = await offered(open)

    act(() => actionFor(open, reply)?.onClick())

    await waitFor(() => expect(onBranched).toHaveBeenCalledWith(copy))
    expect(host.api.takeBranchDraft('s2')).toBeUndefined()
  })
})

describe('the copy a branch opened', () => {
  const left = { text: asked.text }

  it('takes what the branch left into its composer once it shows, and only once', async () => {
    const host = hostApi()
    const read = heldAnswers()
    host.state.routes['GET /api/code/machines/m1/sessions/s1'] = read.answer
    host.api.holdBranchDraft('s1', left)
    const first = openSession(host)
    await waitFor(() => expect(view(first).conversation.session).toBeDefined())
    expect(view(first).conversation.handedBack).toBe(0)

    await act(async () => read.release({ body: host.state.detail }))
    await waitFor(() => expect(view(first).conversation.handedBack).toBe(1))
    let taken: unknown
    await act(async () => {
      taken = (await view(first).conversation.takeBackPending()).taken
    })
    expect(taken).toEqual([left])

    first.leave()
    delete host.state.routes['GET /api/code/machines/m1/sessions/s1']
    const again = openSession(host)
    await waitFor(() => expect(view(again).conversation.detail).toBeDefined())
    expect(view(again).conversation.handedBack).toBe(0)
  })

  it('leaves it to the copy a shared store shows in its place', async () => {
    const host = hostApi()
    const listing = heldAnswers()
    host.state.routes['GET /api/code/sessions'] = listing.answer
    host.api.holdBranchDraft('s1', left)
    const open = openSession(host)
    await waitFor(() => expect(view(open).conversation.detail).toBeDefined())
    expect(view(open).conversation.handedBack).toBe(0)

    await act(async () =>
      listing.release({
        body: {
          machines: [
            machine({ storeId: 'store' }),
            machine({ id: 'm2', storeId: 'store' }),
          ],
          sessions: [session({ machineId: 'm2' })],
        },
      })
    )

    await waitFor(() =>
      expect(open.onMoved).toHaveBeenCalledWith(
        expect.objectContaining({ machineId: 'm2', id: 's1' })
      )
    )
    expect(view(open).conversation.handedBack).toBe(0)
    expect(host.api.takeBranchDraft('s1')).toEqual(left)
  })

  it('takes it once it shows even when the listing fails', async () => {
    const host = hostApi()
    host.state.routes['GET /api/code/sessions'] = {
      status: 503,
      body: { code: 'unavailable' },
    }
    host.api.holdBranchDraft('s1', left)
    const open = openSession(host)

    await waitFor(() => expect(view(open).conversation.handedBack).toBe(1))
  })

  it('lets go of what no copy took', () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    try {
      const host = hostApi()
      host.api.holdBranchDraft('s2', left)
      vi.advanceTimersByTime(HELD_FOR_NEXT_VIEW_MS - 1)
      host.api.holdBranchDraft('s3', left)
      vi.advanceTimersByTime(1)

      expect(host.api.takeBranchDraft('s2')).toBeUndefined()
      expect(host.api.takeBranchDraft('s3')).toEqual(left)
    } finally {
      vi.useRealTimers()
    }
  })
})
