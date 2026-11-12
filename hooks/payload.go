package hooks

import (
	"encoding/json"
	"maps"
)

// Typed Input constructors so wiring sites can't misspell payload keys.

// withToolUseID adds the tool-call correlation id. Omitted rather than sent
// empty, since a blank id reads as a real value to a correlating hook.
func withToolUseID(fields map[string]any, toolUseID string) map[string]any {
	if toolUseID != "" {
		fields["tool_use_id"] = toolUseID
	}
	return fields
}

func PreToolUseInput(tool, toolUseID string, toolInput json.RawMessage) Input {
	return Input{MatchValue: tool, Fields: withToolUseID(map[string]any{
		"tool_name":  tool,
		"tool_input": toolInput,
	}, toolUseID)}
}

func PostToolUseInput(tool, toolUseID string, toolInput json.RawMessage, toolResponse string) Input {
	return Input{MatchValue: tool, Fields: withToolUseID(map[string]any{
		"tool_name":     tool,
		"tool_input":    toolInput,
		"tool_response": toolResponse,
	}, toolUseID)}
}

func PostToolUseFailureInput(tool, toolUseID string, toolInput json.RawMessage, errText string) Input {
	return Input{MatchValue: tool, Fields: withToolUseID(map[string]any{
		"tool_name":  tool,
		"tool_input": toolInput,
		"error":      errText,
	}, toolUseID)}
}

type BatchToolCall struct {
	ToolName  string `json:"tool_name"`
	ToolUseID string `json:"tool_use_id,omitempty"`
	IsError   bool   `json:"is_error"`
}

func PostToolBatchInput(calls []BatchToolCall) Input {
	return Input{Fields: map[string]any{"tool_calls": calls}}
}

func UserPromptSubmitInput(prompt string) Input {
	return Input{Fields: map[string]any{"prompt": prompt}}
}

func UserPromptExpansionInput(command, args, prompt string) Input {
	return Input{MatchValue: command, Fields: map[string]any{
		"expansion_type": "slash_command",
		"command_name":   command,
		"command_args":   args,
		"command_source": "custom",
		"prompt":         prompt,
	}}
}

func StopInput(stopHookActive bool, lastAssistantMessage string) Input {
	return Input{Fields: map[string]any{
		"stop_hook_active":       stopHookActive,
		"last_assistant_message": lastAssistantMessage,
	}}
}

func SubagentStartInput(agentID, agentType, description string) Input {
	return Input{MatchValue: agentType, Fields: map[string]any{
		"agent_id":    agentID,
		"agent_type":  agentType,
		"description": description,
	}}
}

func SubagentStopInput(agentID, agentType, agentTranscriptPath, lastAssistantMessage string, stopHookActive bool) Input {
	fields := map[string]any{
		"agent_id":               agentID,
		"agent_type":             agentType,
		"last_assistant_message": lastAssistantMessage,
		"stop_hook_active":       stopHookActive,
	}
	if agentTranscriptPath != "" {
		fields["agent_transcript_path"] = agentTranscriptPath
	}
	return Input{MatchValue: agentType, Fields: fields}
}

// StopFailureInput puts the error type in "error" (the field matchers test) and
// the message in "error_details"; last_assistant_message is the rendered error.
func StopFailureInput(errorType, errText string) Input {
	return Input{MatchValue: errorType, Fields: map[string]any{
		"error":                  errorType,
		"error_details":          errText,
		"last_assistant_message": errText,
	}}
}

func SessionStartInput(source, model string) Input {
	return Input{MatchValue: source, Fields: map[string]any{
		"source": source,
		"model":  model,
	}}
}

func SessionEndInput(reason string) Input {
	return Input{MatchValue: reason, Fields: map[string]any{"reason": reason}}
}

func NotificationInput(notificationType, message string) Input {
	return Input{MatchValue: notificationType, Fields: map[string]any{
		"notification_type": notificationType,
		"message":           message,
	}}
}

// Fires once per completed message, never per streamed batch, so it is always
// the single final batch. "delta" is the portable name, "message" the alias.
func MessageDisplayInput(message string) Input {
	return Input{Fields: map[string]any{
		"message": message,
		"delta":   message,
		"index":   0,
		"final":   true,
	}}
}

func PermissionRequestInput(tool string, toolInput json.RawMessage, reason string) Input {
	return Input{MatchValue: tool, Fields: map[string]any{
		"tool_name":  tool,
		"tool_input": toolInput,
		"reason":     reason,
	}}
}

func PermissionDeniedInput(tool, toolUseID string, toolInput json.RawMessage, reason, denialSource string) Input {
	return Input{MatchValue: tool, Fields: withToolUseID(map[string]any{
		"tool_name":     tool,
		"tool_input":    toolInput,
		"reason":        reason,
		"denial_source": denialSource,
	}, toolUseID)}
}

func PreCompactInput(trigger, customInstructions string) Input {
	return Input{MatchValue: trigger, Fields: map[string]any{
		"trigger":             trigger,
		"custom_instructions": customInstructions,
	}}
}

func PostCompactInput(trigger, compactSummary string, originalCount, compactedCount int) Input {
	return Input{MatchValue: trigger, Fields: map[string]any{
		"trigger":                 trigger,
		"compact_summary":         compactSummary,
		"original_message_count":  originalCount,
		"compacted_message_count": compactedCount,
	}}
}

func ConfigChangeInput(source, key, oldValue, newValue string) Input {
	return Input{MatchValue: source, Fields: map[string]any{
		"source":    source,
		"key":       key,
		"old_value": oldValue,
		"new_value": newValue,
	}}
}

func FileChangedInput(filePath, changeType, toolName string) Input {
	return Input{MatchValue: filePath, Fields: map[string]any{
		"file_path": filePath,
		// "event" is the portable name, "change_type" the pw-native alias.
		"event":       changeType,
		"change_type": changeType,
		"tool_name":   toolName,
	}}
}

func DirectoryAddedInput(directory, source string) Input {
	return Input{MatchValue: source, Fields: map[string]any{"directory": directory, "source": source}}
}

func WorktreeCreateInput(name string) Input {
	return Input{Fields: map[string]any{"name": name}}
}

func WorktreeRemoveInput(worktreePath string) Input {
	return Input{Fields: map[string]any{"worktree_path": worktreePath}}
}

func InstructionsLoadedInput(filePath, loadReason string) Input {
	return Input{MatchValue: filePath, Fields: map[string]any{
		"file_path":   filePath,
		"load_reason": loadReason,
	}}
}

// envelope wraps event fields with the common payload keys every hook receives.
func (d Deps) envelope(ev Event, in Input) ([]byte, error) {
	fields := map[string]any{
		"session_id":      d.SessionID,
		"transcript_path": d.TranscriptPath,
		"cwd":             d.cwd(),
		"hook_event_name": string(ev),
	}
	if d.PermissionMode != nil {
		fields["permission_mode"] = d.PermissionMode()
	}
	maps.Copy(fields, in.Fields)
	return json.Marshal(fields)
}
