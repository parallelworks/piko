package approval

import (
	"context"
	"encoding/json"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
)

type toolCallKey struct{}

// MaxActionRunes caps how much of a call's action a decision, or a refusal, repeats.
const MaxActionRunes = 1000

// WithToolCall marks ctx as running one tool call, so whoever approves it is recorded against that call.
func WithToolCall(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, toolCallKey{}, id)
}

// ToolCallID is the call ctx runs, or "" outside one.
func ToolCallID(ctx context.Context) string {
	id, _ := ctx.Value(toolCallKey{}).(string)
	return id
}

// PersonDecision is a person's answer to a confirmation prompt; rulesSaved is whether the rules it carried were.
func PersonDecision(command string, r Answer, rulesSaved bool) serverapi.ToolDecision {
	dec := serverapi.ToolDecision{By: serverapi.DecisionByUser, Username: r.AnsweredBy, Status: serverapi.DecisionDenied, Action: command}
	if r.Allowed {
		dec.Status = serverapi.DecisionApproved
		switch {
		case r.AllowDir:
			dec.Note = "directory whitelisted for session"
		case rulesSaved:
			dec.Note = "rules saved for this repository"
		}
	}
	return dec
}

// StoppedDecision is a person's prompt a stop took down before anyone answered it, which settled nothing.
func StoppedDecision(command string) serverapi.ToolDecision {
	return serverapi.ToolDecision{By: serverapi.DecisionByUser, Status: serverapi.DecisionAborted, Action: command}
}

// ReviewAction is what the reviewer judged, as a person's prompt would name it.
func ReviewAction(tool string, args json.RawMessage) string {
	var target struct {
		Command      string `json:"command"`
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		NotebookPath string `json:"notebook_path"`
	}
	_ = json.Unmarshal(args, &target)
	if permissions.CapabilityFor(tool) == permissions.CapBash || tool == "Monitor" {
		return target.Command
	}
	if tool == "NotebookEdit" {
		if target.NotebookPath == "" {
			return tool
		}
		return tool + " " + target.NotebookPath
	}
	for _, path := range []string{target.FilePath, target.NotebookPath, target.Path} {
		if path != "" {
			return tool + " " + path
		}
	}
	return tool
}
