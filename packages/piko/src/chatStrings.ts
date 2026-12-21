import type { ToolStrings } from '@parallelworks/ui/ai/headless'
import { useMemo } from 'react'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { useToolStrings } from './toolStrings'

function chatStrings(
  t: PwCodeTranslator<'agentTranscript'>,
  tAgents: PwCodeTranslator<'agents'>,
  tools: ToolStrings
) {
  return {
    agentTranscript: {
      running: t('transcript.running'),
      done: t('transcript.done'),
      failed: t('transcript.failed'),
      failedWith: (reason: string) => t('transcript.failedWith', { reason }),
      callGroup: (tool: string, count: number) =>
        t('transcript.callGroup', { tool, count }),
      editGroup: (count: number) => t('transcript.editGroup', { count }),
      writeGroup: (files: number) =>
        t('transcript.writeGroup', { count: files }),
      failedGroup: (tool: string, count: number) =>
        t('transcript.failedGroup', { tool, count }),
      failedCount: (count: number) => t('transcript.failedCount', { count }),
      interrupted: t('transcript.interrupted'),
      interruptedReason: t('transcript.interruptedReason'),
      reviewing: (count: number) => t('transcript.reviewing', { count }),
      backgroundLaunched: (count: number) =>
        t('transcript.backgroundLaunched', { count }),
      argsRewritten: t('transcript.argsRewritten'),
      noOutput: t('transcript.noOutput'),
      outputViewerFailed: t('transcript.outputViewerFailed'),
      diffTruncated: t('transcript.diffTruncated'),
      moreLines: (count: number) => t('transcript.moreLines', { count }),
      allowOnce: t('transcript.allowOnce'),
      allowDirectory: t('transcript.allowDirectory'),
      deny: t('transcript.deny'),
      allowCode: t('transcript.allowCode'),
      denyCode: t('transcript.denyCode'),
      allowPath: t('transcript.allowPath'),
      denyPath: t('transcript.denyPath'),
      allowCall: t('transcript.allowCall'),
      denyCall: t('transcript.denyCall'),
      denyWithFeedback: t('transcript.denyWithFeedback'),
      feedbackPlaceholder: t('transcript.feedbackPlaceholder'),
      answered: t('transcript.answered'),
      allowedBy: (name: string) => t('transcript.allowedBy', { name }),
      allowedWithChangesBy: (name: string) =>
        t('transcript.allowedWithChangesBy', { name }),
      deniedBy: (name: string) => t('transcript.deniedBy', { name }),
      allowed: t('transcript.allowed'),
      allowedWithChanges: t('transcript.allowedWithChanges'),
      denied: t('transcript.denied'),
      allowedByReviewer: t('transcript.allowedByReviewer'),
      deniedByReviewer: t('transcript.deniedByReviewer'),
      approvalExpired: t('transcript.approvalExpired'),
      approvalTimedOut: t('transcript.approvalTimedOut'),
      reviewTimedOut: t('transcript.reviewTimedOut'),
      reviewFailed: t('transcript.reviewFailed'),
      writeOwnAnswer: t('transcript.writeOwnAnswer'),
      subagent: t('transcript.subagent'),
      tasks: t('transcript.tasks'),
      planPending: t('transcript.planPending'),
      approvalPending: t('transcript.approvalPending'),
      approvalOptions: t('transcript.approvalOptions'),
      approvalLabel: t('transcript.approvalLabel'),
      approvalAllowed: t('transcript.approvalAllowed'),
      approvalDenied: t('transcript.approvalDenied'),
      approvalRequestExpired: t('transcript.approvalRequestExpired'),
      approvalWaitingOn: (name: string) =>
        t('transcript.approvalWaitingOn', { name }),
      feedbackLabel: t('transcript.feedbackLabel'),
      ownAnswerLabel: t('transcript.ownAnswerLabel'),
      typeYourAnswer: t('transcript.typeYourAnswer'),
      questionsLabel: t('transcript.questionsLabel'),
      questionTab: (n: number) => t('transcript.questionTab', { n }),
      answeredCount: (answered: number, total: number) =>
        t('transcript.answeredCount', { answered, total }),
      submitAnswers: t('transcript.submitAnswers'),
      chatAboutThis: t('transcript.chatAboutThis'),
      noAnswer: t('transcript.noAnswer'),
      noPreview: t('transcript.noPreview'),
      previewOf: (label: string) => t('transcript.previewOf', { label }),
      notesLabel: t('transcript.notesLabel'),
      notesPlaceholder: t('transcript.notesPlaceholder'),
      addNotes: t('transcript.addNotes'),
      notesOnly: t('transcript.notesOnly'),
      todoPending: t('transcript.todoPending'),
      todoInProgress: t('transcript.todoInProgress'),
      todoCompleted: t('transcript.todoCompleted'),
    },
    tools,
    queue: {
      remove: t('queue.remove'),
      waiting: t('queue.waiting'),
      waitingNextStep: t('queue.waitingNextStep'),
      handedOver: t('queue.handedOver'),
      edit: t('queue.edit'),
      editLabel: t('queue.editLabel'),
      editHint: t('queue.editHint'),
      sendNow: t('queue.sendNow'),
      sendingNow: t('queue.sendingNow'),
      sendNowLabel: t('queue.sendNowLabel'),
      sendNowHint: t('queue.sendNowHint'),
    },
    paste: {
      title: t('paste.title'),
      lines: (count: number) => t('paste.lines', { count }),
      saving: t('paste.saving'),
      remove: t('paste.remove'),
    },
    thinking: {
      label: t('thinking.label'),
      ellipsis: t('thinking.ellipsis'),
      thoughtFor: (duration: string) => t('thinking.thoughtFor', { duration }),
      thoughtProcess: t('thinking.thoughtProcess'),
      activity: t('thinking.activity'),
      ranToolCalls: (count: number) => t('thinking.ranToolCalls', { count }),
      ranToolCallsAs: (count: number, name: string) =>
        t('thinking.ranToolCallsAs', { count, name }),
    },
    activity: {
      tokens: (input: string, output: string) =>
        t('activity.tokens', { input, output }),
      stop: t('activity.stop'),
    },
    input: {
      stopGenerating: t('input.stopGenerating'),
      loadingCommands: t('input.loadingCommands'),
      emoji: t('input.emoji'),
      shellMode: t('input.shellMode'),
      shellHint: t('input.shellHint'),
    },
    thread: {
      jumpToPrompt: (text: string) => t('thread.jumpToPrompt', { text }),
      loadingEarlier: t('thread.loadingEarlier'),
    },
    find: {
      label: t('find.label'),
      count: (current: number, total: number) =>
        t('find.count', { current, total }),
      countCapped: (current: number, total: number) =>
        t('find.countCapped', { current, total }),
      none: t('find.none'),
      previous: t('find.previous'),
      next: t('find.next'),
      close: t('find.close'),
    },
    chrome: {
      jumpToLatest: t('chrome.jumpToLatest'),
    },
    messageMeta: {
      copyLabel: t('messageMeta.copyLabel'),
    },
    attachmentManager: {
      unnamedImage: t('attachmentManager.unnamedImage'),
      unnamedFile: t('attachmentManager.unnamedFile'),
      open: (name: string) => t('attachmentManager.open', { name }),
      download: (name: string) => t('attachmentManager.download', { name }),
      previousImage: t('attachmentManager.previousImage'),
      nextImage: t('attachmentManager.nextImage'),
      imagePosition: (position: number, total: number) =>
        t('attachmentManager.imagePosition', { position, total }),
      fullImageFailed: t('attachmentManager.fullImageFailed'),
    },
    sidebar: {
      openSidebar: t('sidebar.openSidebar'),
      closeSidebar: t('sidebar.closeSidebar'),
      manageProviders: t('sidebar.manageProviders'),
    },
    modelPicker: {
      choose: t('modelPicker.choose'),
      select: t('modelPicker.select'),
      search: t('modelPicker.search'),
      loading: t('modelPicker.loading'),
      failed: t('modelPicker.failed'),
      none: t('modelPicker.none'),
      sharedBy: (owner: string) => t('modelPicker.sharedBy', { owner }),
    },
    allocationPicker: {
      choose: t('allocationPicker.choose'),
      placeholder: t('allocationPicker.placeholder'),
      search: t('allocationPicker.search'),
    },
    providerIssue: {
      keyRejected: t('providerIssue.keyRejected'),
      unreachable: t('providerIssue.unreachable'),
    },
    permissions: {
      choose: tAgents('start.choosePermission'),
      readOnly: tAgents('permission.read-only'),
      acceptEdits: tAgents('permission.accept-edits'),
      auto: tAgents('permission.auto'),
      bypassPermissions: tAgents('permission.bypass-permissions'),
      plan: tAgents('permission.plan'),
      readOnlyHint: tAgents('permission.hint.read-only'),
      acceptEditsHint: tAgents('permission.hint.accept-edits'),
      autoHint: tAgents('permission.hint.auto'),
      bypassPermissionsHint: tAgents('permission.hint.bypass-permissions'),
      planHint: tAgents('permission.hint.plan'),
      planAboveCeiling: (ceiling: string) =>
        tAgents('permission.planAboveCeiling', { ceiling }),
      planUnsupported: tAgents('permission.planUnsupported'),
    },
    effort: {
      choose: tAgents('effort.label'),
      named: (level: string) => tAgents('effort.named', { level }),
      low: tAgents('effort.low'),
      medium: tAgents('effort.medium'),
      high: tAgents('effort.high'),
      xhigh: tAgents('effort.xhigh'),
      max: tAgents('effort.max'),
      faster: tAgents('effort.faster'),
      smarter: tAgents('effort.smarter'),
      sliderFailed: tAgents('effort.sliderFailed'),
    },
  }
}

/** pw code's words for `@parallelworks/ui`'s chat, by its `ChatStrings` sections. */
export type PwCodeChatStrings = ReturnType<typeof chatStrings>

/** Every word of `@parallelworks/ui`'s chat a pw code page shows, in the reader's language. */
export function usePwCodeChatStrings(): PwCodeChatStrings {
  const t = usePwCodeTranslations('agentTranscript')
  const tAgents = usePwCodeTranslations('agents')
  const tools = useToolStrings()
  return useMemo(() => chatStrings(t, tAgents, tools), [t, tAgents, tools])
}
