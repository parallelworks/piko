package chrome

import (
	"bytes"
	"encoding/json"
)

// ProtocolVersion is the version of the messages that piko and the extension exchange, which the extension's hello
// names.
const ProtocolVersion = 1

// SessionState is what the extension shows for a session, in its tab group's title and on its pages.
type SessionState string

const (
	StateWorking    SessionState = "working"
	StateNeedsInput SessionState = "needs_input"
	StateDone       SessionState = "done"
	StateStopped    SessionState = "stopped"
)

// Session describes a session to the extension. Each description replaces the one before.
type Session struct {
	ID    string       `json:"session"`
	Name  string       `json:"name"`
	State SessionState `json:"state"`
	// ChatURL opens the session in the web app, when remote control is on.
	ChatURL string `json:"chatUrl,omitempty"`
	// BlockedSites are plain hosts. The extension blocks each one and its subdomains in the session's tabs.
	BlockedSites []string `json:"blockedSites,omitempty"`
}

// EndReason says what the extension does with the tabs of a session that ended.
type EndReason string

const (
	// EndClear closes the session's tabs.
	EndClear EndReason = "clear"
	// EndLeave leaves them open, out of the session's group.
	EndLeave EndReason = "leave"
)

// ToolCall is one call for the extension to run in a session's tab group.
type ToolCall struct {
	Tool  string
	Input json.RawMessage
	// TabID is the tab the call acts on, or 0.
	TabID int
	// Site is the host that piko checked the call against: the page's for a call that acts on it, the destination's
	// for one that loads a page. The extension refuses the call when the site is another.
	Site string
	// Files are the contents of the files that the call puts into a page, in the order that its input lists them.
	Files [][]byte
	// Frames lets a recording keep frames of the call's tab, which piko allows when it may take a screenshot of Site.
	Frames bool
}

// Tab is a tab that a call acted on, as the call left it.
type Tab struct {
	ID    int    `json:"tabId"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

// Result is the extension's answer to a call.
type Result struct {
	Value json.RawMessage
	// Tab is set when the call acted on one tab, and the tab is on the site that piko checked.
	Tab *Tab
	// Moved is set in place of Tab when the tab left that site during the call.
	Moved *MovedTab
}

// MovedTab is a tab that went to another site than piko checked: only that site's host, which is empty for a page
// that isn't on the web.
type MovedTab struct {
	TabID int    `json:"tabId"`
	Host  string `json:"host"`
}

// CodeSiteChanged is the error code of a call whose tab was on, or went to, another site than the one piko checked.
const CodeSiteChanged = "site_changed"

// ToolError is a call that the extension refused, or that failed in the browser.
type ToolError struct {
	Message string
	Code    string
	// TabID and Host are the tab and the site it is on, or would go to, for CodeSiteChanged. Nothing else of that site
	// comes back until piko allows it.
	TabID int
	Host  string
}

func (e *ToolError) Error() string { return e.Message }

// Hello describes the browser that the extension runs in.
type Hello struct {
	Protocol  int    `json:"protocol"`
	Extension string `json:"extension"`
	Browser   string `json:"browser"`
	OS        string `json:"os"`
}

type sessionMessage struct {
	Type string `json:"type"`
	Session
}

type sessionEndMessage struct {
	Type    string    `json:"type"`
	Session string    `json:"session"`
	Reason  EndReason `json:"reason"`
}

type toolUseMessage struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Session string          `json:"session"`
	Tool    string          `json:"tool"`
	Input   json.RawMessage `json:"input"`
	TabID   int             `json:"tabId,omitempty"`
	Site    string          `json:"site,omitempty"`
	Frames  bool            `json:"frames,omitempty"`
}

// blobMessage is one part of a file that a call puts into a page. The parts reach the extension before the call, in
// order, and every file has at least one.
type blobMessage struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	File int    `json:"file"`
	Data []byte `json:"data"`
}

type cancelMessage struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// incoming holds the fields of every message that piko reads from the extension.
type incoming struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Session string          `json:"session"`
	Result  json.RawMessage `json:"result"`
	Tab     *Tab            `json:"tab"`
	Moved   *MovedTab       `json:"moved"`
	Error   *string         `json:"error"`
	Code    string          `json:"code"`
	TabID   int             `json:"tabId"`
	Host    string          `json:"host"`
	Hello
}

func (m incoming) answer() (Result, error) {
	if m.Error != nil {
		return Result{}, &ToolError{Message: *m.Error, Code: m.Code, TabID: m.TabID, Host: m.Host}
	}
	return Result{Value: m.Result, Tab: m.Tab, Moved: m.Moved}, nil
}

// marshal leaves <, > and & as they are, as the helper does when it adds "client", so the size piko checks is the
// size the browser gets, less that field.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
