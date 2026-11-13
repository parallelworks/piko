// @vitest-environment jsdom
import { renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import en from '../locales/en/agentTranscript.json'
import ja from '../locales/ja/agentTranscript.json'
import { useToolStrings } from './toolStrings'

function stringsIn(locale: 'en' | 'ja') {
  const messages = { agentTranscript: locale === 'en' ? en : ja }
  const wrapper = ({ children }: { children: ReactNode }) => (
    <IntlProvider locale={locale} messages={messages}>
      {children}
    </IntlProvider>
  )
  return renderHook(() => useToolStrings(), { wrapper }).result.current
}

describe('useToolStrings', () => {
  it('summarizes tool calls the way the defaults do', () => {
    const tools = stringsIn('en')
    expect(tools.exitCode(0, 0)).toBe('Exit 0')
    expect(tools.exitCode(1, 3)).toBe('Exit 1 · 3 lines')
    expect(tools.edited(2, 1)).toBe('Added 2 lines, removed 1 line')
    expect(tools.edited(0, 4)).toBe('Removed 4 lines')
    expect(tools.edited(0, 0)).toBe('')
    expect(tools.firstLine('ok', 0)).toBe('ok')
    expect(tools.firstLine('ok', 1)).toBe('ok  (+1 line)')
    expect(tools.readLines(1200, 30)).toBe('Read 1,200 lines (30 more)')
    expect(tools.wrote(5, '')).toBe('Wrote 5 lines')
    const { rollup } = tools
    expect(rollup.sentence([rollup.read(2), rollup.ranCommands(1)])).toBe(
      'Read 2 files, ran 1 shell command'
    )
  })

  it('words calls that did not run as the terminal does', () => {
    const tools = stringsIn('en')
    expect(tools.rejected('')).toBe('Tool use rejected')
    expect(tools.rejectedUpdate('a.go', 'keep it')).toBe(
      'User rejected update to a.go: keep it'
    )
    expect(tools.unattended).toBe(
      'Denied: this session cannot ask for approval'
    )
    expect(tools.userInterrupted('Bash')).toBe(
      'The user interrupted Bash before it finished.'
    )
  })

  it('words a run still working and a tool server by name', () => {
    const { rollupActive, rollupServer } = stringsIn('en')
    expect(rollupActive.searching(2)).toBe('searching for 2 patterns')
    expect(rollupActive.runningCommands(1)).toBe('running 1 shell command')
    expect(rollupServer.called('github', 2)).toBe('called github 2 times')
    expect(rollupServer.calling('github', 1)).toBe('calling github 1 time')
    expect(stringsIn('ja').rollupServer.called('github', 2)).toBe(
      'github を2 回呼び出し'
    )
  })

  it("joins a rollup with the language's own separator", () => {
    const { rollup } = stringsIn('ja')
    expect(rollup.sentence([rollup.read(2), rollup.ranCommands(1)])).toBe(
      '2 ファイルを読み込み、1 個のシェルコマンドを実行'
    )
  })
})
