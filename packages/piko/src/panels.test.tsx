// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import { type PwCodePanel, usePanelHost } from './panels'

const session: readonly PwCodePanel[] = [
  'models',
  'claude',
  'status',
  'changes',
  'rewind',
  'rename',
  'permissions',
  'skills',
  'hooks',
  'mcp',
  'addDirectory',
]
const start: readonly PwCodePanel[] = ['models', 'claude']

describe('usePanelHost', () => {
  it.each([
    ['/model', 'models'],
    ['  /model  ', 'models'],
    ['/accounts', 'claude'],
    ['/claude-code', 'claude'],
    ['/claude-code use', 'claude'],
    ['/plan', null],
    ['/diff', 'changes'],
    ['/rewind', 'rewind'],
    ['/rewind 1', null],
    ['/rename', 'rename'],
    ['/rename ', 'rename'],
    ['/rename Cookie fix', null],
    ['/claude-code login', null],
    ['/diff --stat', null],
    ['/model sonnet', null],
    ['/status', 'status'],
    ['/usage', 'status'],
    ['/cost', 'status'],
    ['/usage refresh', null],
    ['/skills', 'skills'],
    ['/skills reload', null],
    ['/hooks', 'hooks'],
    ['/hooks trust', null],
    ['/mcp', 'mcp'],
    [' /add-dir ', 'addDirectory'],
    ['/add-dir ../docs', null],
    ['/permissions', 'permissions'],
    ['/approve', 'permissions'],
    ['/permissions add Bash(ls *)', null],
    ['/permissions remove deny 1', null],
  ])('%s opens %s', (typed, panel) => {
    const { result } = renderHook(() => usePanelHost(session))
    act(() => {
      result.current.handleLocally(typed)
    })
    expect(result.current.current).toBe(panel)
  })

  it.each([
    '/accounts',
    '/claude-code',
    '/claude-code use',
    ' /usage ',
    '/status',
    '/cost',
  ])('opens AI accounts locally on the start page for %s', typed => {
    const { result } = renderHook(() => usePanelHost(start, { starting: true }))
    act(() => {
      expect(result.current.handleLocally(typed)).toBe(true)
    })
    expect(result.current.current).toBe('claude')
    expect(result.current.addsToTranscript(typed)).toBe(false)
  })

  it.each(['/status', '/usage', '/cost'])(
    'sends %s from a session whose page has no status panel',
    typed => {
      const { result } = renderHook(() => usePanelHost(['models', 'claude']))
      act(() => {
        expect(result.current.handleLocally(typed)).toBe(false)
      })
      expect(result.current.current).toBeNull()
      expect(result.current.addsToTranscript(typed)).toBe(true)
    }
  )

  it.each(['/usage', '/cost', '\u0085/usage\u0085'])(
    '%s switches to Usage and /status returns to the first tab',
    typed => {
      const { result } = renderHook(() => usePanelHost(session))
      act(() => {
        result.current.handleLocally('/status')
      })
      act(() => {
        result.current.handleLocally(typed)
      })
      expect(result.current.tab).toBe('usage')
      act(() => {
        result.current.handleLocally('/status')
      })
      expect(result.current.current).toBe('status')
      expect(result.current.tab).toBeUndefined()

      act(() => result.current.open('status', 'usage'))
      expect(result.current.tab).toBe('usage')
      act(() => result.current.open('skills'))
      expect(result.current.tab).toBeUndefined()
    }
  )

  it("takes a panel's command out of the transcript, and sends anything else", () => {
    const { result } = renderHook(() => usePanelHost(session))
    let taken = false
    act(() => {
      taken = result.current.handleLocally('/model')
    })
    expect(taken).toBe(true)
    expect(result.current.addsToTranscript('/model')).toBe(false)

    act(() => {
      taken = result.current.handleLocally('run the tests')
    })
    expect(taken).toBe(false)
    expect(result.current.current).toBe('models')
    expect(result.current.addsToTranscript('run the tests')).toBe(true)
  })

  it('sends a command for a panel the page does not offer', () => {
    const { result } = renderHook(() => usePanelHost(start))
    let taken = true
    act(() => {
      taken = result.current.handleLocally('/diff')
    })
    expect(taken).toBe(false)
    expect(result.current.current).toBeNull()
    expect(result.current.addsToTranscript('/diff')).toBe(true)
  })

  it('shows one panel at a time', () => {
    const { result } = renderHook(() => usePanelHost(session))
    act(() => result.current.open('claude'))
    act(() => {
      result.current.handleLocally('/diff')
    })
    expect(result.current.current).toBe('changes')
  })

  it('closes a panel only while it is the one open', () => {
    const { result } = renderHook(() => usePanelHost(session))
    act(() => result.current.open('claude'))
    act(() => result.current.close('models'))
    expect(result.current.current).toBe('claude')
    act(() => result.current.close('claude'))
    expect(result.current.current).toBeNull()
  })
})
