// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import { type PwCodePanel, usePanelHost } from './panels'

const session: readonly PwCodePanel[] = [
  'models',
  'claude',
  'changes',
  'rewind',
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
    ['/claude-code', 'claude'],
    ['/claude-code use', 'claude'],
    ['/diff', 'changes'],
    ['/rewind', 'rewind'],
    ['/rewind 1', null],
    ['/claude-code login', null],
    ['/diff --stat', null],
    ['/model sonnet', null],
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
