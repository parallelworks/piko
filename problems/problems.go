// Package problems holds the piko daemon's problem types.
package problems

import (
	"net/http"

	"github.com/parallelworks/foundation/problem"
)

// Registry holds the daemon's problem types. Remote callers key on their
// codes, so never rename one.
var Registry = problem.NewRegistry("pwcode")

func define(code problem.Code, status int, title, doc string, params ...string) *problem.Type {
	return Registry.Define(problem.Type{Code: code, Status: status, Title: title, Doc: doc, Params: params})
}

var (
	ClaudeLoginUnsupported = define("claude_login_unsupported", http.StatusUnprocessableEntity, "Claude Code sign-in terminal unavailable", "This version of pw cannot open a Claude Code sign-in terminal on this computer. Sign in with /claude-code on the computer, or update pw.")
	ClaudeLoginUnavailable = define("claude_login_unavailable", http.StatusNotFound, "Claude Code sign-in unavailable", "This sign-in is no longer available. Start sign-in again from /claude-code.")
	ClaudeLoginLimit       = define("claude_login_limit", http.StatusTooManyRequests, "Too many Claude Code sign-ins", "Finish or cancel an existing Claude Code sign-in before starting another.")
	ClaudeLoginScope       = define("claude_login_scope", http.StatusConflict, "Claude Code sign-in already running", "This account has a sign-in running in another session. Finish or cancel it there first.")
	ClaudeAccountNameTaken = define("claude_account_name_taken", http.StatusConflict, "Claude Code account name already in use", "Choose a different name. Another Claude Code account on this computer already uses this name.")
	ClaudeAccountInUse     = define("claude_account_in_use", http.StatusConflict, "Claude Code account in use", "A session or sign-in on this computer uses this account. Switch the session to another account or close it, or finish the sign-in, then remove the account.")
	ClaudeSignOutFailed    = define("claude_sign_out_failed", http.StatusConflict, "Claude Code sign-out failed", "Claude Code could not sign this account out on the computer, so it was not removed. Try again, or remove it with /claude-code on the computer.")
	ClaudeLoginInvalid     = define("claude_login_invalid", http.StatusUnprocessableEntity, "Invalid Claude Code sign-in request", "Use an account name of 1–64 letters, numbers, dots, @, hyphens or underscores, excluding the names \".\" and \"..\". Terminal input is limited to 4096 bytes and its size to 1–500 columns and 1–200 rows.")
	ClaudeLoginFinished    = define("claude_login_finished", http.StatusConflict, "Claude Code sign-in finished", "This sign-in has finished. Refresh the accounts or start sign-in again.")
	ClaudeSignInRequired   = define("claude_sign_in_required", http.StatusConflict, "Claude Code not signed in", "The Claude Code account is not signed in on this computer. Sign in to it from the Claude Code accounts, or with /claude-code in piko there.")
	ClaudeNotInstalled     = define("claude_not_installed", http.StatusConflict, "Claude Code not installed", "Claude Code is not installed on this computer. Install it with the official installer, or add claude to the PATH piko runs with.")
	ClaudeTimedOut         = define("claude_timed_out", http.StatusGatewayTimeout, "Claude Code did not answer", "Claude Code did not answer in time on this computer. Try again.")
	ClaudeUpdateRequired   = define("claude_update_required", http.StatusConflict, "Claude Code update required", "This Claude Code version cannot report subscription usage. Update Claude Code on this computer.")
	// AntigravityNotInstalled is a session asking for an Antigravity model where its CLI can't be found.
	AntigravityNotInstalled = define("antigravity_not_installed", http.StatusConflict, "Antigravity not installed", "The Antigravity CLI (agy) is not installed on this computer. Install it from https://antigravity.google/download, or add agy to the PATH piko runs with.")
	// AntigravitySignInRequired is the Antigravity CLI refusing to list or run models until its user signs in.
	AntigravitySignInRequired   = define("antigravity_sign_in_required", http.StatusConflict, "Antigravity not signed in", "The Antigravity CLI is not signed in on this computer. Run agy login in a terminal there, then try again.")
	AntigravityAccountNameTaken = define("antigravity_account_name_taken", http.StatusConflict, "Antigravity account name already in use", "Choose a different name. Another Antigravity account on this computer already uses this name.")
	AntigravityAccountInUse     = define("antigravity_account_in_use", http.StatusConflict, "Antigravity account in use", "A session or sign-in on this computer uses this account. Switch the session to another account or close it, or finish the sign-in, then remove the account.")
	AntigravityAccountRemoving  = define("antigravity_account_removing", http.StatusConflict, "Antigravity account being removed", "This Antigravity account is being removed from this computer. Use another account, or add it again once the removal finishes.")
	AntigravityLoginUnsupported = define("antigravity_login_unsupported", http.StatusUnprocessableEntity, "Antigravity sign-in terminal unavailable", "This version of pw cannot open an Antigravity sign-in terminal on this computer. Sign in with agy login there, or update pw.")
	AntigravityLoginUnavailable = define("antigravity_login_unavailable", http.StatusNotFound, "Antigravity sign-in unavailable", "This sign-in is no longer available. Start sign-in again from the accounts.")
	AntigravityLoginLimit       = define("antigravity_login_limit", http.StatusTooManyRequests, "Too many Antigravity sign-ins", "Finish or cancel an existing Antigravity sign-in before starting another.")
	AntigravityLoginScope       = define("antigravity_login_scope", http.StatusConflict, "Antigravity sign-in already running", "This account has a sign-in running in another session. Finish or cancel it there first.")
	AntigravityLoginInvalid     = define("antigravity_login_invalid", http.StatusUnprocessableEntity, "Invalid Antigravity sign-in request", "Use an account name of 1–64 letters, numbers, dots, @, hyphens or underscores, excluding the names \".\" and \"..\". Terminal input is limited to 4096 bytes and its size to 1–500 columns and 1–200 rows.")
	AntigravityLoginFinished    = define("antigravity_login_finished", http.StatusConflict, "Antigravity sign-in finished", "This sign-in has finished. Refresh the accounts or start sign-in again.")
	AntigravitySignOutFailed    = define("antigravity_sign_out_failed", http.StatusConflict, "Antigravity sign-out failed", "The Antigravity CLI could not sign this account out on the computer, so it was not removed. Try again.")
	AntigravityUsageUnavailable = define("antigravity_usage_unavailable", http.StatusBadGateway, "Antigravity usage unavailable", "The Antigravity CLI could not report this account's usage. Try again later, or run agy usage on this computer.")
	ClaudeUsageUnavailable      = define("claude_usage_unavailable", http.StatusBadGateway, "Claude Code usage unavailable", "Claude Code could not report this account's usage. Try again later, or run claude auth status on this computer.")
	ClaudeAccountRemoving       = define("claude_account_removing", http.StatusConflict, "Claude Code account being removed", "This Claude Code account is being removed from this computer. Use another account, or add it again once the removal finishes.")
	ClaudeDisabled              = define("claude_disabled", http.StatusForbidden, "Claude Code disabled", "The organization disabled Claude Code through managed settings. Use an approved platform or inference endpoint model.")
	AntigravityDisabled         = define("antigravity_disabled", http.StatusForbidden, "Antigravity disabled", "The organization or this computer's settings turned off Antigravity. Use an approved platform or inference endpoint model.")
	OrgManaged                  = define("org_managed", http.StatusForbidden, "Set by your organization", "Your organization sets this for its members, so it can't be changed here. An organization admin changes it on the organization's piko page.")
	AboveRemoteCeiling          = define("above_remote_ceiling", http.StatusForbidden, "Above the remote permission ceiling",
		"The session runs, or would run, with permissions above the remote permission ceiling. Continue it on the machine hosting it.")
	RemoteControlOff = define("remote_control_off", http.StatusForbidden, "Remote control off",
		"The session's owner has not turned remote control on for it. Run /rc on the machine hosting it.")
	RemoteStartOff = define("remote_start_off", http.StatusForbidden, "Remote session start off",
		"Starting sessions remotely is off on this machine. Run /rc setup in piko there to turn it on.")
	RemoteShellOff = define("remote_shell_off", http.StatusForbidden, "Remote shell commands off",
		"Running ! commands remotely is off on this machine. Turn on Allow remote shell commands under /settings in piko there.")
	HostOnly = define("host_only", http.StatusForbidden, "Only on the hosting machine",
		"Changing remote control, reauthenticating and stopping the daemon are only available on the machine hosting the session.")
	MachineManaged = define("machine_managed", http.StatusForbidden, "Set by the machine's administrator",
		"The machine's administrator sets remote control for it in /etc/pw/code.json, so it can't be changed in piko.")
	ShellRefused = define("shell_refused", http.StatusForbidden, "Shell command refused",
		"A ! command sent remotely is held to the same limits as a Bash call approved remotely. This one was refused by the session's permission mode, by piko's protection of its own configuration, or by the owner's hooks. Run it on the machine hosting the session.", "reason")
	StandingGrant = define("standing_grant", http.StatusForbidden, "Changes standing permissions",
		"The command changes permissions that outlast the session, which can't be done remotely. Run it on the machine hosting the session.")
	OwnerMismatch = define("owner_mismatch", http.StatusForbidden, "Computer signed in as another user",
		"This computer's pw is not signed in as you. Sign in there as yourself with /auth in piko, then try again, or start a new session.")
	SessionBusy = define("session_busy", http.StatusConflict, "Session mid-turn",
		"The session is running a turn. Retry once it settles, or interrupt it.")
	LiveElsewhere = define("live_elsewhere", http.StatusConflict, "Session live elsewhere",
		"Another process or host is running the session. Use it there, or wait for it to go idle.")
	SessionNotLive = define("session_not_live", http.StatusNotFound, "Session not live",
		"The daemon is not hosting the session right now. Open it again to load it.")
	SessionArchived = define("session_archived", http.StatusConflict, "Session archived",
		"The session is archived. Open it from the resume picker to restore it.")
	RewindReadOnly = define("rewind_read_only", http.StatusForbidden, "File restore refused",
		"This session can't restore those files remotely. Rewind only the conversation, or restore the files on the computer.")
	RewindFilesChanged = define("rewind_files_changed", http.StatusConflict, "Files changed since the preview",
		"The files this rewind would restore changed after they were previewed, so nothing was restored. Preview them again.")
	WorktreeChanged = define("worktree_changed", http.StatusConflict, "Worktree changed",
		"The session is not working in the worktree you asked to remove: it is in a different one, or in none. Nothing was deleted. Check the session's worktree and choose again.")
	WorktreeInUse = define("worktree_in_use", http.StatusConflict, "Worktree in use",
		"Another session on this computer works in the worktree, so nothing was deleted. Close that session first, or delete this one and keep the worktree.")
	WorktreeReadOnly = define("worktree_read_only", http.StatusForbidden, "Worktree removal refused",
		"The session can't change files when driven remotely, so deleting it from here can't remove its worktree. Keep the worktree, or remove it on the computer.")
	WorktreeRemoveFailed = define("worktree_remove_failed", http.StatusConflict, "Worktree not removed",
		"The worktree could not be removed, so the session was kept. Try again, or remove the worktree on the computer.")
	MessageStarted = define("message_started", http.StatusConflict, "Message already started",
		"The queued message can no longer be taken back: its turn has started.")
	ApprovalResolved = define("approval_resolved", http.StatusConflict, "Approval already answered",
		"The approval was answered elsewhere, or its turn ended.")
	ImageTooLarge = define("image_too_large", http.StatusUnprocessableEntity, "Image too large",
		"Attached images are limited to 6 MiB each. Attach a smaller image.")
	TranscriptCorrupt = define("transcript_corrupt", http.StatusUnprocessableEntity, "Transcript corrupt",
		"The session's transcript has no header, so it cannot be loaded. Delete the session to recover.")
	HistoryChanged = define("history_changed", http.StatusConflict, "History changed",
		"The session's history before the part asked about was rewritten since it was read, such as by a rewind. Read the end of the transcript again.")
	SessionNameBlank = define("session_name_blank", http.StatusUnprocessableEntity, "Session name blank",
		"A session name needs at least one character other than whitespace.")
	WorkspaceInvalid = define("workspace_invalid", http.StatusUnprocessableEntity, "Workspace invalid",
		"A session's workspace must be an existing directory, given as an absolute path on the machine.")
	ModelInvalid = define("model_invalid", http.StatusUnprocessableEntity, "Model invalid",
		"A session needs a model written as owner:provider/model-name.")
	AllocationRequired = define("allocation_required", http.StatusUnprocessableEntity, "Allocation required",
		"Models from an organization provider bill to an allocation, so one must be chosen.")
	EffortInvalid = define("effort_invalid", http.StatusUnprocessableEntity, "Effort invalid",
		"Effort is one of default, none, minimal, low, medium, high, xhigh or max.")
	PermissionModeInvalid = define("permission_mode_invalid", http.StatusUnprocessableEntity, "Permission mode invalid",
		"piko has no such permission mode, or this action doesn't accept it.")
	AgentInvalid = define("agent_invalid", http.StatusUnprocessableEntity, "Agent definition invalid",
		"The named agent does not exist in the workspace, or its definition cannot run as a main session. Fix the definition or choose another agent.")
	CommandUnknown = define("command_unknown", http.StatusUnprocessableEntity, "Unknown command",
		"No skill, custom command or MCP prompt by that name exists in the session's workspace.")
	CommandUnavailable = define("command_unavailable", http.StatusUnprocessableEntity, "Command unavailable here",
		"The command exists but cannot run this way: it is interactive, has its own route, is unavailable on a subagent, or was stacked inside another command.")
	SkillUnavailable = define("skill_unavailable", http.StatusUnprocessableEntity, "Skill unavailable",
		"The skill is disabled, model-only, has a broken definition, or the session has reached its active skill limit.")
	ArgumentsInvalid = define("arguments_invalid", http.StatusUnprocessableEntity, "Command arguments invalid",
		"The command's arguments do not match what it declares.")
	MCPPromptFailed = define("mcp_prompt_failed", http.StatusBadGateway, "MCP prompt failed",
		"The MCP server failed to produce the prompt, or produced an empty one. Check the server with /mcp.")
	RuleInvalid = define("rule_invalid", http.StatusUnprocessableEntity, "Permission rule invalid",
		"A permission rule is a tool name, optionally followed by a pattern in parentheses, such as Bash(git status).")
	ImageInvalid = define("image_invalid", http.StatusUnprocessableEntity, "Image invalid",
		"The image is empty, is not one of the session's attachments, or could not be read.")
	GoalTooLong = define("goal_too_long", http.StatusUnprocessableEntity, "Goal too long",
		"A goal condition is limited in length. Shorten it and set it again.")
	QueueFull = define("queue_full", http.StatusTooManyRequests, "Message queue full",
		"Too many messages are queued on the session. Wait for its turns to finish.")
)
