import type { UIStringOverrides } from '@parallelworks/ui/headless'
import { useMemo } from 'react'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'

function uiStrings(t: PwCodeTranslator<'agentTranscript'>) {
  return {
    common: {
      copy: t('ui.copy'),
      copied: t('ui.copied'),
      copyThing: (label: string) => t('ui.copyThing', { label }),
      codeOf: (language: string) =>
        language ? t('ui.codeOf', { language }) : t('ui.code'),
      close: t('ui.close'),
      back: t('ui.back'),
      cancel: t('ui.cancel'),
      create: t('ui.create'),
      loading: t('ui.loading'),
      search: t('ui.search'),
      clearSearch: t('ui.clearSearch'),
      showLess: t('ui.showLess'),
    },
    logviewer: { copyAll: t('ui.copyAll') },
    dropdown: { noOptionsFound: t('ui.noOptionsFound') },
    list: { moreActions: t('ui.moreActions') },
  } satisfies UIStringOverrides
}

/** `@parallelworks/ui`'s own words a session's screens show, in the reader's
 *  language, for a host with no catalog of its own to give `UIStringsProvider`;
 *  the web gives its own. */
export function usePwCodeUIStrings(): UIStringOverrides {
  const t = usePwCodeTranslations('agentTranscript')
  return useMemo(() => uiStrings(t), [t])
}

function hostStrings(
  t: PwCodeTranslator<'agentTranscript'>,
  tAgents: PwCodeTranslator<'agents'>
) {
  return {
    reply: {
      /** Opens a reply's text to select part of it. */
      selectText: t('replyActions.selectText'),
      /** Names the field that holds a reply's text to select. */
      text: t('replyActions.text'),
    },
    markdown: {
      copyCode: t('markdown.copyCode'),
      /** In place of a picture in a reply that loads from nowhere. */
      imageUnavailable: t('markdownImage.unavailable'),
    },
    imageViewer: {
      saveFailed: t('attachmentManager.saveFailed'),
    },
    sessionList: {
      /** When a search of the sessions finds none. */
      noMatches: tAgents('sidebar.noMatches'),
    },
    composer: {
      /** Offers the messages sent before, to send again, as the web's ↑ does. */
      earlierMessages: tAgents('detail.earlierMessages'),
      attachImage: tAgents('detail.attachImage'),
      /** Moves the running commands to the background, as the terminal's key does. */
      runInBackground: tAgents('detail.runInBackground'),
    },
    claudeSignIn: {
      /** Names the field for the code Claude's sign-in page gives. */
      code: tAgents('claude.signInCode'),
      codePlaceholder: tAgents('claude.signInCodePlaceholder'),
      /** Names the buttons that send Claude's prompts the keys they move and choose with. */
      keys: {
        up: tAgents('claude.keyUp'),
        down: tAgents('claude.keyDown'),
        enter: tAgents('claude.keyEnter'),
      },
    },
  }
}

/** The words of a session's screens that a host draws with its own
 *  components, by where they show. */
export type PwCodeHostStrings = ReturnType<typeof hostStrings>

/** The words a host that draws a session's screens itself needs, such as a
 *  reply's Select text and markdown's Copy code, in the reader's language. */
export function usePwCodeHostStrings(): PwCodeHostStrings {
  const t = usePwCodeTranslations('agentTranscript')
  const tAgents = usePwCodeTranslations('agents')
  return useMemo(() => hostStrings(t, tAgents), [t, tAgents])
}
