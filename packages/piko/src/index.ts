// @parallelworks/ui/ai's agent rendering (agent/toolfmt, diff, transcript,
// classifier and ActivityLine) reproduces pw code's TUI: cmd/cli/cmd/code/tui
// toolfmt.go, diff.go, fs_app.go and shared.go, and cmd/cli/cmd/code/compact.go
// are the spec, so change them together.
export type {
  PwCodeAddedDirectory,
  PwCodeAllowedDirectory,
  PwCodeApprovalAnswer,
  PwCodeApprovalRequest,
  PwCodeAskOption,
  PwCodeGoalStatus,
  PwCodeHistoryItem,
  PwCodeHistoryKind,
  PwCodeImage,
  PwCodeImageRef,
  PwCodePasteView,
  PwCodeSessionDetail,
  PwCodeSessionState,
  PwCodeSessionStatus,
  PwCodeStreamEvent,
} from './types'
export {
  githubAttachmentAsset,
  isSessionImageUrl,
  sessionGitHubImageUrl,
  sessionImageUrl,
} from './images'
export { sessionStatusVariant } from './session'
export {
  appendOwnMessage,
  appendSteeredMessage,
  applyStreamEvent,
  approvalAnswerBody,
  approvalToPart,
  bashRunning,
  type CompactionNotice,
  dropMessage,
  type GoalNotice,
  historyToMessages,
  type ImageUrl,
  initialTranscript,
  liveSessionStatus,
  pendingApprovals,
  pendingMessages,
  type RecapNotice,
  resolveApprovalEverywhere,
  reviewingCount,
  resumeCursor,
  type StreamEffect,
  type TranscriptState,
  type TranscriptWords,
  turnRunning,
  type TurnVerb,
} from './transcript'
export {
  type PwCodeSendResult,
  type PwCodeSteerResult,
  type PwCodeWithdrawResult,
  usePwCodeTranscript,
} from './useTranscript'
