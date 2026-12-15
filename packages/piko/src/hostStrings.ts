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
    sentMessage: {
      /** Heads what a long press on a sent message offers. */
      actionsTitle: t('messageActions.title'),
      copy: t('ui.copy'),
      selectText: t('replyActions.selectText'),
      cancel: t('ui.cancel'),
      copied: t('ui.copied'),
    },
    markdown: {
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
      /** Offers the prompts sent before, to send again, as the web's ↑ does. */
      earlierPrompts: tAgents('detail.earlierPrompts'),
      attachImage: tAgents('detail.attachImage'),
      /** Moves the running commands to the background, as the terminal's key does. */
      runInBackground: tAgents('detail.runInBackground'),
      /** Under a composer whose send waits on the conversation to load. */
      sendWaitsOnLoad: tAgents('detail.sendWaitsOnLoad'),
      /** In its place once the conversation's read has failed. */
      sendLoadFailed: tAgents('detail.sendLoadFailed'),
    },
    agentComposer: {
      /** A subagent waiting on the reader when the session's requests don't say on what. */
      awaiting: {
        placeholder: tAgents('switcher.composerAwaiting'),
        hint: tAgents('switcher.footerAwaiting'),
      },
      /** A subagent whose session its machine no longer has loaded. */
      notLoaded: {
        placeholder: tAgents('switcher.composerNotLoaded'),
        hint: tAgents('switcher.footerNotLoaded'),
      },
    },
    /** Over a session drawn as the reader last left it while it's read again. */
    lastLeft: {
      loading: tAgents('detail.lastLeftLoading'),
      failed: tAgents('detail.lastLeftFailed'),
      /** On a request in it, which can be answered once the read has arrived. */
      answerLater: tAgents('detail.lastLeftAnswerLater'),
    },
    /** Why a new sandbox's session would refuse its first prompt. */
    sandboxStart: {
      /** A command other than /loop and piko's skills. */
      unsupportedCommand: (command: string) =>
        tAgents('start.sandboxUnsupportedCommand', { command }),
      /** One of those commands following another, as `/loop /code-review`. */
      secondCommand: (command: string, next: string) =>
        tAgents('start.sandboxSecondCommand', { command, next }),
      /** Shell given to the command, which a session started remotely doesn't run. */
      noShell: (command: string) =>
        tAgents('start.sandboxNoShell', { command }),
    },
    sandboxSources: {
      adding: (folder: string) => tAgents('sources.adding', { folder }),
      addFailed: (folder: string) => tAgents('sources.addFailed', { folder }),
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
 *  reply's Select text and markdown's "Image not available", in the reader's
 *  language. */
export function usePwCodeHostStrings(): PwCodeHostStrings {
  const t = usePwCodeTranslations('agentTranscript')
  const tAgents = usePwCodeTranslations('agents')
  return useMemo(() => hostStrings(t, tAgents), [t, tAgents])
}
