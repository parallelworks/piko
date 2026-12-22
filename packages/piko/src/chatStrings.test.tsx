// @vitest-environment jsdom
// biome-ignore lint/style/noRestrictedImports: proves the words fit the chat config of ui's DOM entry
import { defaultChatStrings, resolveChatConfig } from '@parallelworks/ui/ai'
import { renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import { usePwCodeChatStrings } from './chatStrings'
import en from './locales/en'
import es from './locales/es'

function stringsIn(locale: 'en' | 'es') {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <IntlProvider locale={locale} messages={locale === 'en' ? en : es}>
      {children}
    </IntlProvider>
  )
  return renderHook(() => usePwCodeChatStrings(), { wrapper }).result.current
}

describe('usePwCodeChatStrings', () => {
  it('asks for approval in the words the assistant uses', () => {
    const { agentTranscript: t } = stringsIn('en')
    expect(t.allowCall).toBe('Yes, allow this call')
    expect(t.denyWithFeedback).toBe('No, and tell the assistant why')
    expect(t.feedbackPlaceholder).toBe('Tell the assistant what to do instead…')
    expect(t.allowedBy('ana')).toBe('ana approved')
    expect(t.allowedWithChangesBy('ana')).toBe('ana approved with changes')
    expect(t.denied).toBe('Denied')
    expect(t.approvalDenied).toBe('Declined')
    expect(t.reviewTimedOut).toBe('Auto-review timed out')
  })

  it('summarizes tool calls and folded rows', () => {
    const { tools, agentTranscript: t } = stringsIn('en')
    expect(tools.exitCode(1, 3)).toBe('Exit 1 · 3 lines')
    expect(t.moreLines(1)).toBe('+1 more line')
    expect(t.editGroup(7)).toBe('Made 7 edits')
    expect(t.writeGroup(3)).toBe('Wrote 3 files')
    expect(t.failedGroup('Update', 2)).toBe('Update failed 2 times')
    expect(t.reviewing(3)).toBe('Auto-reviewing 3 actions')
    expect(t.backgroundLaunched(2)).toBe('2 background agents launched')
  })

  it('words the thread around the transcript', () => {
    const s = stringsIn('en')
    expect(s.thinking.thoughtFor('4s')).toBe('Thought for 4s')
    expect(s.thinking.ranToolCalls(1)).toBe('Ran 1 tool call')
    expect(s.activity.tokens('1.2k', '300')).toBe('↑1.2k ↓300 tokens')
    expect(s.find.count(2, 1200)).toBe('2 of 1,200')
    expect(s.thread.jumpToPrompt('fix it')).toBe('Go to message: fix it')
    expect(s.thread.loadingEarlier).toBe('Loading earlier messages')
    expect(s.find.countCapped(3, 40)).toBe('3 of 40+')
    expect(s.messageMeta.copyLabel).toBe('message')
    expect(s.attachmentManager.imagePosition(2, 3)).toBe('2 of 3')
    expect(s.permissions.readOnly).toBe('Read only')
    expect(s.effort.named('high')).toBe('Effort: high')
  })

  it("says it in the reader's language", () => {
    const s = stringsIn('es')
    expect(s.agentTranscript.denyWithFeedback).toBe(
      'No, y decirle al asistente por qué'
    )
    expect(s.agentTranscript.addNotes).toBe('Añadir notas')
    expect(s.thinking.ellipsis).toBe('Pensando...')
    expect(s.find.label).toBe('Buscar en la conversación')
    expect(s.find.count(2, 1200)).toBe('2 de 1200')
    expect(s.input.stopGenerating).toBe('Detener generación (Escape)')
    expect(s.sidebar.manageProviders).toBe('Gestionar proveedores')
    expect(s.queue.sendNow).toBe('Enviar ahora')
    expect(s.queue.sendingNow).toBe('Enviando…')
  })

  it("fills the chat config's sections, leaving the rest to its defaults", () => {
    const strings = stringsIn('es')
    const resolved = resolveChatConfig({ strings }).strings
    expect(resolved.find.close).toBe('Cerrar búsqueda')
    expect(resolved.agentTranscript.allowCall).toBe('Sí, permitir esta llamada')
    expect(resolved.chrome.jumpToLatest).toBe('Ir a lo más reciente')
    expect(resolved.chrome.noResponseToCopy).toBe(
      defaultChatStrings.chrome.noResponseToCopy
    )
  })

  // The words are the package's own type, so a key ui renamed still compiles.
  it('words only what the chat config reads', () => {
    const defaults = new Map(Object.entries(defaultChatStrings))
    for (const [section, words] of Object.entries(stringsIn('en'))) {
      expect(Object.keys(defaults.get(section) ?? {}), section).toEqual(
        expect.arrayContaining(Object.keys(words))
      )
    }
  })
})
