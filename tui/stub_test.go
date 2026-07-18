package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// stubAgent is a no-op AgentRunner for exercising the TUI's view/update layer.
type stubAgent struct {
	mode             string
	sessions         []SessionInfo
	convHistory      []HistoryItem            // returned by ConversationHistory when set
	resumedSession   string                   // captures the last ResumeSession call
	previewedSession string                   // captures SessionHistory calls
	sessionHistories map[string][]HistoryItem // per-id history for SessionHistory
	sessionErr       error                    // returned by SessionHistory when set
	files            []string
	history          []string          // returned by LoadInputHistory
	appended         []string          // captures AppendInputHistory calls
	savedImages      []ImageAttachment // captures SaveImageAttachment calls
	shellRan         []string          // captures RunShellCommand calls
	shellOutput      string            // returned by RunShellCommand (default "stub-output")
	recordedCommands []string          // captures RecordCommandOutput calls
	inTok            int64
	outTok           int64
	emptyModel       bool   // Model() returns "" (unselected)
	setModel         string // captures the last SetModel call
	setAllocation    string // captures the last SetAllocation call
	providerUsage    bool
	reauthCount      int                   // captures Reauthenticate calls
	reauthCred       string                // captures ReauthenticateWithCredential input
	client           *parallelworks.Client // returned by CurrentClient

	attribution        bool
	autoScrollDisabled bool // AutoScrollEnabled defaults on, so track the off state
	reduceMotion       bool

	mcpServers     []MCPServerInfo
	reconnected    []string        // captures ReconnectMCPServer calls
	enabled        map[string]bool // captures SetMCPServerEnabled calls
	mcpPromptCmds  []SlashCommandInfo
	promptText     string   // returned by ResolveMCPPrompt
	promptErr      error    // returned by ResolveMCPPrompt
	promptResolved []string // captures ResolveMCPPrompt invocations as "name|args"
}

func (s *stubAgent) RunShellCommand(_ context.Context, command string) (string, error) {
	s.shellRan = append(s.shellRan, command)
	if s.shellOutput != "" {
		return s.shellOutput, nil
	}
	return "stub-output", nil
}

func (s *stubAgent) RunTurnStreaming(context.Context, string, ...ImageAttachment) <-chan any {
	ch := make(chan any)
	close(ch)
	return ch
}

func (s *stubAgent) SaveImageAttachment(seq int, data []byte, mime string) (string, error) {
	path := fmt.Sprintf("/tmp/stub/image-%d.png", seq)
	s.savedImages = append(s.savedImages, ImageAttachment{Path: path, Mime: mime, Data: data})
	return path, nil
}
func (s *stubAgent) Model() string {
	if s.emptyModel {
		return ""
	}
	return "me:test/model"
}
func (s *stubAgent) SetModel(m string) { s.setModel = m }
func (s *stubAgent) SetModelCatalog(models []parallelworks.ModelEntry) {
	for _, model := range models {
		if model.ID == s.Model() && model.SupportsUsage != nil && *model.SupportsUsage {
			s.providerUsage = true
		}
	}
}
func (s *stubAgent) ProviderUsageAvailable() bool    { return s.providerUsage }
func (s *stubAgent) Allocation() string              { return "" }
func (s *stubAgent) SetAllocation(a string)          { s.setAllocation = a }
func (s *stubAgent) UsageStatusLine() string         { return "0 tokens" }
func (s *stubAgent) UsageTokens() (int64, int64)     { return s.inTok, s.outTok }
func (s *stubAgent) SaveModelPreference(string)      {}
func (s *stubAgent) SaveAllocationPreference(string) {}
func (s *stubAgent) PermissionModeString() string    { return s.mode }
func (s *stubAgent) CyclePermissionMode() string {
	m, _ := permissions.ParseMode(s.mode)
	s.mode = m.Cycle().String()
	return s.mode
}
func (s *stubAgent) AttributionEnabled() bool  { return s.attribution }
func (s *stubAgent) SetAttribution(v bool)     { s.attribution = v }
func (s *stubAgent) AutoScrollEnabled() bool   { return !s.autoScrollDisabled }
func (s *stubAgent) SetAutoScroll(v bool)      { s.autoScrollDisabled = !v }
func (s *stubAgent) ReduceMotionEnabled() bool { return s.reduceMotion }
func (s *stubAgent) SetReduceMotion(v bool)    { s.reduceMotion = v }
func (s *stubAgent) HandleSlashCommand(context.Context, string, string) (string, error) {
	return "ok", nil
}
func (s *stubAgent) RecordCommandOutput(name, args, output string) {
	s.recordedCommands = append(s.recordedCommands, name+" "+args+" => "+output)
}
func (s *stubAgent) ResolveCustomCommand(string, string) (string, bool) { return "", false }
func (s *stubAgent) Reauthenticate() (string, error) {
	s.reauthCount++
	return "stub reauth", nil
}
func (s *stubAgent) ReauthenticateWithCredential(credential string) (string, error) {
	s.reauthCount++
	s.reauthCred = credential
	return "stub reauth", nil
}
func (s *stubAgent) CurrentClient() *parallelworks.Client { return s.client }
func (s *stubAgent) ResumableSessions() []SessionInfo     { return s.sessions }
func (s *stubAgent) ResumeSession(id string) error        { s.resumedSession = id; return nil }
func (s *stubAgent) SessionHistory(id string) ([]HistoryItem, error) {
	s.previewedSession = id
	if s.sessionErr != nil {
		return nil, s.sessionErr
	}
	if items, ok := s.sessionHistories[id]; ok {
		return items, nil
	}
	return s.convHistory, nil
}
func (s *stubAgent) ConversationHistory() []HistoryItem {
	if s.convHistory != nil {
		return s.convHistory
	}
	return []HistoryItem{{Kind: "user", Text: "prior question"}}
}
func (s *stubAgent) LoadInputHistory() []string  { return s.history }
func (s *stubAgent) AppendInputHistory(t string) { s.appended = append(s.appended, t) }
func (s *stubAgent) SearchFiles(query string) []string {
	var out []string
	for _, f := range s.files {
		if query == "" || strings.Contains(f, query) {
			out = append(out, f)
		}
	}
	return out
}

func (s *stubAgent) MCPServers() []MCPServerInfo { return s.mcpServers }
func (s *stubAgent) ReconnectMCPServer(name string) {
	s.reconnected = append(s.reconnected, name)
}
func (s *stubAgent) SetMCPServerEnabled(name string, enabled bool) {
	if s.enabled == nil {
		s.enabled = map[string]bool{}
	}
	s.enabled[name] = enabled
}
func (s *stubAgent) MCPPromptCommands() []SlashCommandInfo { return s.mcpPromptCmds }
func (s *stubAgent) ResolveMCPPrompt(_ context.Context, name, args string) (string, error) {
	s.promptResolved = append(s.promptResolved, name+"|"+args)
	return s.promptText, s.promptErr
}
