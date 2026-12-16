package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/hooks"
	"github.com/parallelworks/piko/internal/chrome"
	"github.com/parallelworks/piko/permissions"
	"github.com/parallelworks/piko/serverapi"
)

// browserCallTimeout bounds the wait for the extension, which already gives up on a page that doesn't load in 30
// seconds.
const browserCallTimeout = 90 * time.Second

var errBrowserTimeout = errors.New("the browser didn't answer within 90 seconds; call BrowserTabs to see the tab before you try again")

// browserHost is the session that the browser tools act for: the root's, which its subagents share.
type browserHost interface {
	browserUse() *browserSession
	browserDescription(state chrome.SessionState) (chrome.Session, error)
}

func (a *Agent) browserUse() *browserSession { return a.browser }

// browserTools is nil without the browser tools.
func (a *Agent) browserTools() browserHost {
	if a.browser == nil {
		return nil
	}
	return a
}

// browserToolSpec is what one browser tool is: the extension runs every one the same way.
type browserToolSpec struct {
	name        string
	description string
	properties  map[string]any
	required    []string
	access      permissions.SiteAccess
	// arg is the input field that the transcript's header shows.
	arg string
	// action is what the approval prompt shows.
	action func(browserInput) string
}

// browserInput holds the fields of a call that piko reads itself; the extension reads the rest.
type browserInput struct {
	TabID int    `json:"tabId"`
	URL   string `json:"url"`
}

// decodeBrowserInput reads in from raw, and returns the input to forward with one key for each name. Go matches a
// field's name in any case but the extension reads only the exact name, so another spelling of a field that piko reads
// is refused: the extension would act on a value that piko never checked.
func decodeBrowserInput(raw json.RawMessage) (browserInput, json.RawMessage, error) {
	var in browserInput
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return in, nil, err
	}
	for name := range fields {
		for _, read := range []string{"tabId", "url"} {
			if name != read && strings.EqualFold(name, read) {
				return in, nil, fmt.Errorf("write %s as %s", name, read)
			}
		}
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, nil, err
	}
	forwarded, err := json.Marshal(fields)
	return in, forwarded, err
}

// history reports a move back or forward, whose destination the extension names, since piko can't know it.
func (in browserInput) history() bool { return in.URL == "back" || in.URL == "forward" }

var tabIDProperty = map[string]any{"type": "integer", "description": "The tab's ID, from BrowserTabs or an earlier call"}

var browserToolSpecs = []browserToolSpec{
	{
		name:        "BrowserTabs",
		description: "List the tabs in this session's tab group of the user's Chrome, with their IDs. Call it before you act on a tab, and again when an ID may be stale. A tab on a site that you may not read yet shows only its site.",
		properties:  map[string]any{},
		access:      permissions.SiteNone,
		action:      func(browserInput) string { return "list the session's tabs" },
	},
	{
		name:        "BrowserOpen",
		description: "Open a page in a new tab of this session's tab group, in the user's own Chrome, signed in to their accounts. The first call opens the group in a new window.",
		properties:  map[string]any{"url": map[string]any{"type": "string", "description": "The http or https URL to open"}},
		required:    []string{"url"},
		access:      permissions.SiteOpen,
		arg:         "url",
		action:      func(in browserInput) string { return "open " + in.URL },
	},
	{
		name:        "BrowserNavigate",
		description: "Load a page in a tab of this session's tab group, or move back or forward in the tab's history.",
		properties: map[string]any{
			"tabId": tabIDProperty,
			"url":   map[string]any{"type": "string", "description": `The http or https URL to load, or "back" or "forward"`},
		},
		required: []string{"tabId", "url"},
		access:   permissions.SiteOpen,
		arg:      "url",
		action: func(in browserInput) string {
			if in.history() {
				return fmt.Sprintf("go %s in tab %d", in.URL, in.TabID)
			}
			return fmt.Sprintf("load %s in tab %d", in.URL, in.TabID)
		},
	},
	{
		name:        "BrowserClose",
		description: "Close a tab of this session's tab group.",
		properties:  map[string]any{"tabId": tabIDProperty},
		required:    []string{"tabId"},
		access:      permissions.SiteNone,
		arg:         "tabId",
		action:      func(in browserInput) string { return fmt.Sprintf("close tab %d", in.TabID) },
	},
}

func isBrowserTool(name string) bool {
	return slices.ContainsFunc(browserToolSpecs, func(s browserToolSpec) bool { return s.name == name })
}

// fencePage marks the words of a page, such as its title, as data for the model.
func fencePage(shown string) string { return fenceUntrusted(`source="browser"`, shown) }

// browserTool decides each call by the site it acts on, asking inside Execute as Bash does: the site of a tab is in
// no argument, so the registry can't decide it.
type browserTool struct {
	browserToolSpec
	host         browserHost
	engine       *permissions.Engine
	review       *autoReviewer
	confirm      ConfirmFunc
	hooks        *hooks.Engine
	queueNotices func(notices ...string)
}

func (t *browserTool) Name() string        { return t.name }
func (t *browserTool) Description() string { return t.description }

func (t *browserTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: t.name, Arg: t.arg}
}

func (t *browserTool) Parameters() map[string]any {
	params := map[string]any{"type": "object", "properties": t.properties}
	if len(t.required) > 0 {
		params["required"] = t.required
	}
	return params
}

func (t *browserTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	in, raw, err := decodeBrowserInput(raw)
	if err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	b := t.host.browserUse()
	if err := b.service.register(); err != nil {
		return "", fmt.Errorf("piko couldn't register its browser helper: %w", err)
	}
	session, err := t.host.browserDescription(chrome.StateWorking)
	if err != nil {
		return "", err
	}
	site, err := t.site(b, session.ID, in)
	if err != nil {
		return "", err
	}
	for asked := false; ; asked = true {
		if denial, err := t.permit(ctx, b, session.ID, raw, in, site); denial != "" || err != nil {
			return denial, err
		}
		res, err := t.call(ctx, b, session, raw, in, site)
		var moved *chrome.ToolError
		if errors.As(err, &moved) && moved.Code == chrome.CodeSiteChanged {
			b.setTabSite(session.ID, moved.TabID, moved.Host)
			// Back and forward don't name where they go: the extension names it before it moves, and piko asks for it.
			if in.history() && !asked && moved.Host != "" && moved.Host != site {
				site = moved.Host
				continue
			}
		}
		if err != nil {
			return "", err
		}
		return t.result(b, session.ID, site, in, res)
	}
}

// site is the host that the call acts on: none for a tool that stays in the session's own group, the destination for
// one that loads a URL, and the tab's for the rest. A tab's comes from what earlier calls saw, never from the input.
func (t *browserTool) site(b *browserSession, session string, in browserInput) (string, error) {
	switch {
	case t.access == permissions.SiteNone:
		return "", nil
	case in.URL != "" && !in.history():
		site := permissions.URLSite(in.URL)
		if site == "" {
			return "", fmt.Errorf("%s takes an http or https URL", t.name)
		}
		return site, nil
	}
	site, ok := b.tabSite(session, in.TabID)
	if !ok {
		return "", fmt.Errorf("piko doesn't know tab %d in this session: call BrowserTabs, then use an ID that it lists", in.TabID)
	}
	return site, nil
}

// permit decides the call and asks when the decision says to. A denial is what the model reads; an error is a
// refusal from the person or the reviewer, which the registry words.
func (t *browserTool) permit(ctx context.Context, b *browserSession, session string, raw json.RawMessage, in browserInput, site string) (denial string, err error) {
	d := t.engine.DecideSite(t.name, t.access, site, b.grant(session, site))
	if !d.Allow {
		t.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(t.name, "", raw, d.Reason, "mode"))
		return "Error: " + d.Reason, nil
	}
	if !d.NeedsConfirm || hookSettled(ctx, d.AskRule) {
		return "", nil
	}
	// The reviewer's approval is a plain yes, so it grants only reading: each later open or act is reviewed again.
	if t.review.applies() && !d.AskRule {
		if err := t.review.settle(ctx, t.name, raw, d.Reason); err != nil {
			return "", err
		}
		b.raiseGrant(session, site, permissions.GrantRead)
		return "", nil
	}
	allowed, feedback, resolved, notices := resolvePermissionRequest(ctx, t.hooks, t.name, raw, d.Reason)
	if t.queueNotices != nil && len(notices) > 0 {
		t.queueNotices(notices...)
	}
	if resolved {
		if !allowed {
			return "Error: PermissionRequest hook denied " + t.name + ": " + feedback, nil
		}
		return "", nil
	}
	if t.confirm == nil {
		return fmt.Sprintf("Error: %s requires confirmation but cannot prompt in this mode — %s.", t.name, d.Reason), nil
	}
	command := t.action(in)
	notifyPermissionPrompt(t.hooks, t.name, d.Reason)
	answer := t.confirm(ctx, t.name, command, d.Reason)
	if rej := refusal(answer, command, d.Reason); rej != nil {
		return "", rej
	}
	level := permissions.GrantRead
	// Checked against the reason, not taken from the answer alone: only a prompt that offered it can give "all".
	if answer.AllowSite && permissions.ConfirmSite(d.Reason) == site {
		level = permissions.GrantAll
	}
	b.raiseGrant(session, site, level)
	return "", nil
}

func (t *browserTool) call(ctx context.Context, b *browserSession, session chrome.Session, raw json.RawMessage, in browserInput, site string) (chrome.Result, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, browserCallTimeout, errBrowserTimeout)
	defer cancel()
	return b.service.client.Call(ctx, session, chrome.ToolCall{Tool: t.name, Input: raw, TabID: in.TabID, Site: site})
}

// result is what the model reads. It shows a tab's address and title only on the site that piko checked, or one the
// session may read, since a page's title is the page's own words.
func (t *browserTool) result(b *browserSession, session, site string, in browserInput, res chrome.Result) (string, error) {
	if t.name == "BrowserTabs" {
		return t.tabList(b, session, res)
	}
	var lines []string
	var text string
	if json.Unmarshal(res.Value, &text) == nil && text != "" {
		lines = append(lines, text)
	}
	if tab := res.Tab; tab != nil {
		tabSite := permissions.URLSite(tab.URL)
		b.setTabSite(session, tab.ID, tabSite)
		lines = append(lines, t.tabLine(b, session, *tab, tabSite, tabSite == site && site != ""))
	}
	if t.name == "BrowserClose" {
		b.setTabSite(session, in.TabID, "")
	}
	if res.Tab != nil {
		return fencePage(strings.Join(lines, "\n")), nil
	}
	return strings.Join(lines, "\n"), nil
}

type listedTab struct {
	chrome.Tab
	Active bool `json:"active"`
}

func (t *browserTool) tabList(b *browserSession, session string, res chrome.Result) (string, error) {
	var tabs []listedTab
	if err := json.Unmarshal(res.Value, &tabs); err != nil {
		return "", fmt.Errorf("the extension sent a tab list piko can't read: %w", err)
	}
	var out strings.Builder
	if browser := b.service.client.Browser(); browser != "" {
		fmt.Fprintf(&out, "Browser: %s, the user's own profile\n", browser)
	}
	if len(tabs) == 0 {
		out.WriteString("This session has no tabs. Call BrowserOpen to open one.")
		return out.String(), nil
	}
	var list strings.Builder
	list.WriteString("Tabs in this session's group:")
	for _, tab := range tabs {
		site := permissions.URLSite(tab.URL)
		b.setTabSite(session, tab.ID, site)
		line := t.tabLine(b, session, tab.Tab, site, false)
		if tab.Active {
			line += " (active)"
		}
		list.WriteString("\n- " + line)
	}
	return out.String() + fencePage(list.String()), nil
}

// tabLine shows a tab's page when checked is set or the session may read its site without asking, and only its site
// otherwise.
func (t *browserTool) tabLine(b *browserSession, session string, tab chrome.Tab, site string, checked bool) string {
	if site == "" {
		return fmt.Sprintf("tab %d: no web page", tab.ID)
	}
	if !checked {
		d := t.engine.DecideSite(t.name, permissions.SiteRead, site, b.grant(session, site))
		checked = d.Allow && !d.NeedsConfirm
	}
	if !checked {
		return fmt.Sprintf("tab %d: on %s, not yet allowed to read", tab.ID, site)
	}
	return fmt.Sprintf("tab %d: %s %q", tab.ID, tab.URL, tab.Title)
}
