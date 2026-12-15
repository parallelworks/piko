// @vitest-environment jsdom
import { UIStringsProvider, useStrings } from '@parallelworks/ui/headless'
import { renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import { usePwCodeHostStrings, usePwCodeUIStrings } from './hostStrings'
import en from './locales/en'
import ja from './locales/ja'

function inLocale<T>(locale: 'en' | 'ja', hook: () => T): T {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <IntlProvider locale={locale} messages={locale === 'en' ? en : ja}>
      {children}
    </IntlProvider>
  )
  return renderHook(hook, { wrapper }).result.current
}

describe('usePwCodeUIStrings', () => {
  it("gives ui's controls the reader's words, through UIStringsProvider", () => {
    const strings = inLocale('ja', usePwCodeUIStrings)
    const wrapper = ({ children }: { children: ReactNode }) => (
      <UIStringsProvider strings={strings}>{children}</UIStringsProvider>
    )
    const { common, logviewer, dropdown } = renderHook(useStrings, {
      wrapper,
    }).result.current
    expect(common.copy).toBe('コピー')
    expect(common.copied).toBe('コピーしました')
    expect(common.copyThing('メッセージ')).toBe('メッセージ をコピー')
    expect(common.close).toBe('閉じる')
    expect(common.back).toBe('戻る')
    expect(common.cancel).toBe('キャンセル')
    expect(common.showLess).toBe('折りたたむ')
    expect(logviewer.copyAll).toBe('すべてコピー')
    expect(dropdown.noOptionsFound).toBe('オプションが見つかりません')
  })

  it('words them as the web does in English', () => {
    const { common } = inLocale('en', usePwCodeUIStrings)
    expect(common?.copyThing?.('message')).toBe('Copy message')
    expect(common?.showLess).toBe('Show less')
  })
})

describe('usePwCodeHostStrings', () => {
  it('words what the web draws with its own components', () => {
    const s = inLocale('en', usePwCodeHostStrings)
    expect(s.reply.selectText).toBe('Select text')
    expect(s.markdown.copyCode).toBe('Copy code')
    expect(s.markdown.imageUnavailable).toBe('Image not available')
    expect(s.imageViewer.saveFailed).toBe("Couldn't save the image")
    expect(s.sessionList.noMatches).toBe('No sessions match')
    expect(s.composer.earlierMessages).toBe('Earlier messages')
    expect(s.claudeSignIn.codePlaceholder).toBe('Paste the code here')
    expect(s.claudeSignIn.keys.enter).toBe('Return')
    expect(s.sentMessage.actionsTitle).toBe('Message')
    expect(s.agentComposer.notLoaded.placeholder).toBe(
      "This agent can't take messages now"
    )
    expect(s.lastLeft.loading).toBe('As you left it. Loading the latest…')
    expect(s.lastLeft.answerLater).toBe(
      'You can answer once the latest has loaded.'
    )
    expect(s.sandboxStart.secondCommand('/loop', '/code-review')).toBe(
      "/code-review can't follow /loop to start a sandbox. Start it with one, then run the other in its session."
    )
    expect(s.sandboxSources.addFailed('docs')).toBe("Couldn't add docs.")
  })

  it('keeps the shell markers a sandbox refuses as they are typed', () => {
    expect(
      inLocale('en', usePwCodeHostStrings).sandboxStart.noShell('/loop')
    ).toBe(
      "A new sandbox's session won't run shell (!` or ```!) given to /loop. Remove it to start the sandbox."
    )
    expect(
      inLocale('ja', usePwCodeHostStrings).sandboxStart.noShell('/loop')
    ).toBe(
      '新しいサンドボックスのセッションは、/loop に渡されたシェル（!` または ```!）を実行しません。削除してからサンドボックスを起動してください。'
    )
  })

  it("says it in the reader's language", () => {
    const s = inLocale('ja', usePwCodeHostStrings)
    expect(s.reply.selectText).toBe('テキストを選択')
    expect(s.composer.runInBackground).toBe('バックグラウンドで実行')
    expect(s.claudeSignIn.keys.up).toBe('上矢印')
  })
})
