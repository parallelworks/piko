package piko

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/serverapi"
)

// DaemonDialer opens one connection to a daemon socket: the local unix socket
// by default, or an SSH exec bridge under `pw piko attach`.
type DaemonDialer func(ctx context.Context) (net.Conn, error)

// LocalDaemonDialer dials this machine's daemon socket.
func LocalDaemonDialer() (DaemonDialer, error) {
	if _, err := daemonSockets(); err != nil {
		return nil, err
	}
	return dialDaemon, nil
}

// daemonConn is a typed HTTP+WS client for the app-server protocol. The host
// in request URLs is cosmetic; every connection comes from the dialer.
type daemonConn struct {
	dial DaemonDialer
	http *http.Client
	// terminalEnv rides on create, attach, and message requests so the
	// session's hooks see this terminal rather than the daemon's.
	terminalEnv     map[string]string
	terminalMu      sync.Mutex
	terminalChecked bool
}

func newDaemonConn(dial DaemonDialer) *daemonConn {
	return &daemonConn{
		dial: dial,
		http: &http.Client{
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return dial(ctx)
				},
			},
		},
	}
}

// daemonAPIError is a non-2xx daemon answer, preserving the status for callers
// that branch on conflict/not-found.
type daemonAPIError struct {
	Status  int
	Message string
}

func (e *daemonAPIError) Error() string { return e.Message }

func daemonErrStatus(err error, status int) bool {
	var apiErr *daemonAPIError
	return errors.As(err, &apiErr) && apiErr.Status == status
}

// daemonRouteMissing reports the router's 404 for a path the daemon does not
// serve, whose plain body sets it apart from a handler's problem-detail 404.
func daemonRouteMissing(err error) bool {
	var apiErr *daemonAPIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Message == "404 page not found"
}

// errPasteUploadUnsupported is a daemon older than paste uploads. After pw is
// updated such a daemon keeps serving its live sessions, so a client meets one.
var errPasteUploadUnsupported = errors.New("the running piko daemon is older than this pw and cannot save pastes; it restarts on the new version once its sessions end")

// call runs one JSON round-trip. out may be nil for empty responses.
func (c *daemonConn) call(ctx context.Context, method, path string, in, out any) error {
	return c.callWithHeader(ctx, method, path, nil, in, out)
}

func (c *daemonConn) callWithHeader(ctx context.Context, method, path string, header http.Header, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://daemon"+path, body)
	if err != nil {
		return err
	}
	maps.Copy(req.Header, header)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &daemonAPIError{Status: resp.StatusCode, Message: decodeDaemonError(resp)}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// decodeDaemonError extracts the human message from the daemon's problem
// body, with each invalid field's reason, falling back to the raw body. A
// daemon older than its problem details files reasons under errors[].message.
func decodeDaemonError(resp *http.Response) string {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var body struct {
		Detail string `json:"detail"`
		Errors []struct {
			Detail  string `json:"detail"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(data, &body) == nil && body.Detail != "" {
		reasons := make([]string, 0, len(body.Errors))
		for _, e := range body.Errors {
			if msg := strings.TrimSpace(cmp.Or(e.Detail, e.Message)); msg != "" && msg != body.Detail {
				reasons = append(reasons, msg)
			}
		}
		if len(reasons) == 0 {
			return body.Detail
		}
		return body.Detail + ": " + strings.Join(reasons, "; ")
	}
	if len(data) > 0 {
		return string(bytes.TrimSpace(data))
	}
	return resp.Status
}

// dialEvents opens a session's watcher feed from the given cursor.
func (c *daemonConn) dialEvents(ctx context.Context, sessionId string, after int64) (*websocket.Conn, error) {
	return c.dialWS(ctx, "/v1/sessions/"+url.PathEscape(sessionId)+"/events?after="+strconv.FormatInt(after, 10))
}

// dialPromptRunEvents is dialEvents for a -p run, whose background commands the daemon stops once the feed closes.
func (c *daemonConn) dialPromptRunEvents(ctx context.Context, sessionId string, after int64) (*websocket.Conn, error) {
	return c.dialWS(ctx, "/v1/sessions/"+url.PathEscape(sessionId)+"/events?after="+strconv.FormatInt(after, 10)+"&run="+serverapi.FeedOfPromptRun)
}

// dialListEvents opens the feed of session-list changes.
func (c *daemonConn) dialListEvents(ctx context.Context) (*websocket.Conn, error) {
	return c.dialWS(ctx, "/v1/events")
}

func (c *daemonConn) dialWS(ctx context.Context, path string) (*websocket.Conn, error) {
	dialer := &websocket.Dialer{
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return c.dial(ctx)
		},
		HandshakeTimeout: 15 * time.Second,
	}
	conn, resp, err := dialer.DialContext(ctx, "ws://daemon"+path, nil)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		if resp != nil {
			return nil, &daemonAPIError{Status: resp.StatusCode, Message: decodeDaemonError(resp)}
		}
		return nil, err
	}
	return conn, nil
}

func (c *daemonConn) status(ctx context.Context) (*serverapi.Status, error) {
	var out serverapi.Status
	if err := c.call(ctx, http.MethodGet, "/v1/status", nil, &out); err != nil {
		return nil, err
	}
	return &out, checkDaemonProtocol(out.ProtocolVersion)
}

func checkDaemonProtocol(version int) error {
	if version != serverapi.ProtocolVersion {
		return fmt.Errorf("daemon speaks protocol v%d, this client v%d; restart the daemon", version, serverapi.ProtocolVersion)
	}
	return nil
}

func (c *daemonConn) listSessions(ctx context.Context) ([]serverapi.Session, error) {
	var out []serverapi.Session
	err := c.call(ctx, http.MethodGet, "/v1/sessions", nil, &out)
	return out, err
}

// reportTerminal sends this terminal's context unless the daemon is on another
// host, where it would name a terminal that machine cannot reach.
func (c *daemonConn) reportTerminal(remote bool) *daemonConn {
	if !remote {
		c.terminalEnv = env.TerminalVars()
	}
	return c
}

// terminalReport is the context to send, or nil for a daemon predating the
// field: its request schemas refuse unknown properties, failing the request.
func (c *daemonConn) terminalReport(ctx context.Context) map[string]string {
	c.terminalMu.Lock()
	defer c.terminalMu.Unlock()
	if c.terminalEnv == nil || c.terminalChecked {
		return c.terminalEnv
	}
	status, err := c.status(ctx)
	if err != nil {
		return nil
	}
	c.terminalChecked = true
	if !status.TerminalEnv {
		c.terminalEnv = nil
	}
	return c.terminalEnv
}

func (c *daemonConn) createSession(ctx context.Context, req serverapi.CreateSessionRequest) (*serverapi.SessionDetail, error) {
	if err := c.requireInferenceModel(ctx, req.Model); err != nil {
		return nil, err
	}
	if req.Backend != "" || req.ClaudeAccount != "" || req.AntigravityAccount != "" || runsExternally(req.Model) {
		status, err := c.status(ctx)
		if err != nil {
			return nil, err
		}
		// ClaudeAccounts also marks support for the backend and claudeAccount request fields.
		if !status.ClaudeAccounts {
			if req.ClaudeAccount != "" && req.ClaudeAccount != "default" {
				return nil, errors.New("restart the piko daemon before selecting a Claude account")
			}
			if req.Backend == backendNative {
				req.Backend = ""
			}
			req.ClaudeAccount = ""
		}
		if !status.AntigravityAccounts {
			if !sameAccount(req.AntigravityAccount, "") {
				return nil, errors.New("restart the piko daemon before selecting an Antigravity account")
			}
			req.AntigravityAccount = ""
		}
		if (req.Backend == backendClaudeCode || runsOnClaudeCode(req.Model)) && !status.HasBackend(backendClaudeCode) {
			return nil, errors.New("restart the piko daemon before starting a Claude Code session")
		}
		if (req.Backend == backendACP || runsOnAntigravity(req.Model)) && !status.HasBackend(backendACP) {
			return nil, errors.New("restart the piko daemon before starting an Antigravity session")
		}
	}
	if req.HoldStartHooks {
		status, err := c.status(ctx)
		if err != nil {
			return nil, err
		}
		req.HoldStartHooks = status.HoldStartHooks
	}

	var out serverapi.SessionDetail
	if req.TerminalEnv == nil {
		req.TerminalEnv = c.terminalReport(ctx)
	}
	if err := c.call(ctx, http.MethodPost, "/v1/sessions", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) attach(ctx context.Context, id, workspace string, move bool) (*serverapi.SessionDetail, error) {
	detail, err := c.sessionDetail(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := c.requireInferenceModel(ctx, detail.Model); err != nil {
		return nil, err
	}
	var out serverapi.SessionDetail
	in := struct {
		Workspace     string            `json:"workspace,omitempty"`
		MoveWorkspace bool              `json:"moveWorkspace,omitempty"`
		TerminalEnv   map[string]string `json:"terminalEnv,omitzero"`
	}{Workspace: workspace, MoveWorkspace: move, TerminalEnv: c.terminalReport(ctx)}
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/attach", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) sessionDetail(ctx context.Context, id string) (*serverapi.SessionDetail, error) {
	var out serverapi.SessionDetail
	if err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) sessionState(ctx context.Context, id string) (*serverapi.SessionState, error) {
	var out serverapi.SessionState
	if err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/state", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) sendMessage(ctx context.Context, id string, req serverapi.MessageRequest) (*serverapi.MessageResponse, error) {
	var out serverapi.MessageResponse
	if req.TerminalEnv == nil {
		req.TerminalEnv = c.terminalReport(ctx)
	}
	var header http.Header
	if req.Unattended {
		header = http.Header{}
		header.Set(serverapi.UnattendedHeader, "true")
	}
	if err := c.callWithHeader(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/messages", header, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) interrupt(ctx context.Context, id, turnId string, retract bool) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/interrupt", serverapi.InterruptRequest{TurnId: turnId, Retract: retract}, nil)
}

func (c *daemonConn) withdrawQueued(ctx context.Context, id, turnId string) error {
	return c.call(ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(id)+"/queued/"+url.PathEscape(turnId), nil, nil)
}

func (c *daemonConn) stop(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/stop", nil, nil)
}

func (c *daemonConn) rename(ctx context.Context, id, name string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/rename", serverapi.RenameRequest{Name: name}, nil)
}

func (c *daemonConn) answerApproval(ctx context.Context, id, approvalId string, answer serverapi.ApprovalAnswer) error {
	var header http.Header
	if answer.Unattended {
		header = http.Header{}
		header.Set(serverapi.UnattendedHeader, "true")
	}
	return c.callWithHeader(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/approvals/"+url.PathEscape(approvalId), header, answer, nil)
}

func (c *daemonConn) clear(ctx context.Context, id, client string) (string, error) {
	var out serverapi.ClearResponse
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/clear", serverapi.ClearRequest{Client: client}, &out); err != nil {
		return "", err
	}
	return out.Id, nil
}

func (c *daemonConn) rewindCheckpoints(ctx context.Context, id string) ([]serverapi.RewindCheckpoint, error) {
	var out []serverapi.RewindCheckpoint
	if err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/checkpoints?timelines=true", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *daemonConn) workspaceDiff(ctx context.Context, id string) (serverapi.WorkspaceDiff, error) {
	var out serverapi.WorkspaceDiff
	err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/diff", nil, &out)
	return out, err
}

func (c *daemonConn) sessionWorktree(ctx context.Context, id string) (serverapi.SessionWorktree, error) {
	var out serverapi.SessionWorktree
	err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/worktree", nil, &out)
	return out, err
}

func (c *daemonConn) exitWorktree(ctx context.Context, id string, req serverapi.ExitWorktreeRequest) (string, error) {
	var out serverapi.ExitWorktreeResponse
	err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/worktree/exit", req, &out)
	return out.Message, err
}

func (c *daemonConn) reviewDenials(ctx context.Context, id string) ([]serverapi.ReviewDenial, error) {
	var out []serverapi.ReviewDenial
	if err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/review-denials", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// permissionRules are the session's rules, with the folder subId works in when it names a subagent; an older daemon answers with the session's.
func (c *daemonConn) permissionRules(ctx context.Context, id, subId string) (serverapi.PermissionRules, error) {
	var out serverapi.PermissionRules
	path := "/v1/sessions/" + url.PathEscape(id) + "/permission-rules"
	if subId != "" {
		path += "?subagent=" + url.QueryEscape(subId)
	}
	err := c.call(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

func (c *daemonConn) checkDirectory(ctx context.Context, id, path string) (serverapi.DirectoryCheck, error) {
	var out serverapi.DirectoryCheck
	err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/directories/check", serverapi.DirectoryCheckRequest{Path: path}, &out)
	return out, err
}

func (c *daemonConn) approveReviewDenial(ctx context.Context, id, denialID string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/review-denials/"+url.PathEscape(denialID)+"/approve", nil, nil)
}

func (c *daemonConn) rewind(ctx context.Context, id, checkpointID string, mode serverapi.RewindMode, client string) (*serverapi.RewindResponse, error) {
	var out serverapi.RewindResponse
	request := serverapi.RewindRequest{CheckpointId: checkpointID, Mode: mode}
	// Older daemons reject new body fields but ignore the window header and the query.
	header := http.Header{"X-Piko-Client": {client}}
	if err := c.callWithHeader(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/rewind?pastes=true", header, request, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) compact(ctx context.Context, id, focus, client string) (*serverapi.CompactResponse, error) {
	var out serverapi.CompactResponse
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/compact", serverapi.CompactRequest{Focus: focus, Client: client}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) goalCommand(ctx context.Context, id, args, client string) (*serverapi.GoalResponse, error) {
	var out serverapi.GoalResponse
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/goal", serverapi.GoalRequest{Args: args, Client: client}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) planCommand(ctx context.Context, id, args, client string) (*serverapi.PlanResponse, error) {
	var out serverapi.PlanResponse
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/plan", serverapi.PlanRequest{Args: args, Client: client}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) command(ctx context.Context, id, name, args string) (serverapi.CommandResponse, error) {
	if err := c.requireInferenceCommand(ctx, name, args); err != nil {
		return serverapi.CommandResponse{}, err
	}
	var out serverapi.CommandResponse
	err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/commands", serverapi.CommandRequest{Name: name, Args: args}, &out)
	if err != nil {
		return out, err
	}
	return out.WithSandboxStatus(name), nil
}

// upgrade runs /upgrade on the daemon itself, which needs no session.
func (c *daemonConn) upgrade(ctx context.Context) (serverapi.UpgradeResponse, error) {
	var out serverapi.UpgradeResponse
	err := c.call(ctx, http.MethodPost, "/v1/upgrade", nil, &out)
	return out, err
}

func (c *daemonConn) recordCommandOutput(ctx context.Context, id, name, args, output, client string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/command-output", serverapi.CommandOutputRequest{Name: name, Args: args, Output: output, Client: client}, nil)
}

func (c *daemonConn) uploadImage(ctx context.Context, id string, seq int, data []byte, mime string) (string, error) {
	var out serverapi.ImageUploadResponse
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/images", serverapi.ImageUploadRequest{Seq: seq, Mime: mime, Data: data}, &out); err != nil {
		return "", err
	}
	return out.Path, nil
}

func (c *daemonConn) uploadText(ctx context.Context, id, text string) (*serverapi.TextUploadResponse, error) {
	var out serverapi.TextUploadResponse
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/texts", serverapi.TextUploadRequest{Data: []byte(text)}, &out); err != nil {
		if daemonRouteMissing(err) {
			return nil, errPasteUploadUnsupported
		}
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) shell(ctx context.Context, id string, req serverapi.ShellRequest) (serverapi.ShellResponse, error) {
	var out serverapi.ShellResponse
	err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/shell", req, &out)
	return out, err
}

func (c *daemonConn) backgroundCommands(ctx context.Context, id, client string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/shell/background", serverapi.ShellBackgroundRequest{Client: client}, nil)
}

func (c *daemonConn) detachShell(ctx context.Context, id, client string) (bool, error) {
	var out serverapi.ShellDetachResponse
	err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/shell/detach", serverapi.ShellBackgroundRequest{Client: client}, &out)
	return out.Moved, err
}

func (c *daemonConn) promptCheck(ctx context.Context, id, name, args string) (*serverapi.PromptCheckResponse, error) {
	var out serverapi.PromptCheckResponse
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/prompt-check", serverapi.PromptCheckRequest{Name: name, Args: args}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) palette(ctx context.Context, id string) (*serverapi.Palette, error) {
	var out serverapi.Palette
	if err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/palette", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) hooksStatus(ctx context.Context, id string) (*serverapi.HooksStatus, error) {
	var out serverapi.HooksStatus
	if err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/hooks", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) skillsStatus(ctx context.Context, id string) (*serverapi.SkillsStatus, error) {
	var out serverapi.SkillsStatus
	if err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/skills", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) mcpServers(ctx context.Context, id string) ([]serverapi.MCPServer, error) {
	var out []serverapi.MCPServer
	err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/mcp", nil, &out)
	return out, err
}

func (c *daemonConn) mcpReconnect(ctx context.Context, id, name string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/mcp/"+url.PathEscape(name)+"/reconnect", nil, nil)
}

func (c *daemonConn) mcpSetEnabled(ctx context.Context, id, name string, enabled bool) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/mcp/"+url.PathEscape(name)+"/enabled", serverapi.MCPEnabledRequest{Enabled: enabled}, nil)
}

func (c *daemonConn) mcpPrompt(ctx context.Context, id, name, args string) (string, error) {
	var out serverapi.MCPPromptResponse
	path := "/v1/sessions/" + url.PathEscape(id) + "/mcp-prompts/" + url.PathEscape(name) + "?args=" + url.QueryEscape(args)
	if err := c.call(ctx, http.MethodGet, path, nil, &out); err != nil {
		return "", err
	}
	return out.Prompt, nil
}

func (c *daemonConn) searchFiles(ctx context.Context, id, query string) ([]string, error) {
	var out []string
	err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/files?q="+url.QueryEscape(query), nil, &out)
	return out, err
}

func (c *daemonConn) reauthenticate(ctx context.Context, id, credential string) (string, error) {
	var out serverapi.ReauthResponse
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/reauthenticate", serverapi.ReauthRequest{Credential: credential}, &out); err != nil {
		return "", err
	}
	return out.Message, nil
}

func (c *daemonConn) notifyIdle(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/idle", nil, nil)
}

func (c *daemonConn) recap(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/recap", nil, nil)
}

func (c *daemonConn) putDraft(ctx context.Context, id string, draft serverapi.DraftRequest) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/draft", draft, nil)
}

func (c *daemonConn) patchSettings(ctx context.Context, id string, patch serverapi.SessionSettingsPatch) (*serverapi.SessionState, error) {
	for _, model := range []*string{patch.Model, patch.SubagentModel} {
		if model != nil {
			if err := c.requireInferenceModel(ctx, *model); err != nil {
				return nil, err
			}
		}
	}
	var out serverapi.SessionState
	if err := c.call(ctx, http.MethodPatch, "/v1/sessions/"+url.PathEscape(id)+"/settings", patch, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) subagents(ctx context.Context, id string) ([]serverapi.Subagent, error) {
	var out []serverapi.Subagent
	err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/subagents", nil, &out)
	return out, err
}

func (c *daemonConn) subagentHistory(ctx context.Context, id, subId string) ([]serverapi.HistoryItem, error) {
	var out []serverapi.HistoryItem
	err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/subagents/"+url.PathEscape(subId)+"/history", nil, &out)
	return out, err
}

func (c *daemonConn) subagentMessage(ctx context.Context, id, subId string, message serverapi.MessageRequest) (*serverapi.MessageResponse, error) {
	var out serverapi.MessageResponse
	if err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/subagents/"+url.PathEscape(subId)+"/messages", message, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) sessionDirection(ctx context.Context, id string, direction serverapi.DirectionRequest) (noteID string, delivered bool, err error) {
	noteID, delivered, err = c.direct(ctx, "/v1/sessions/"+url.PathEscape(id)+"/direction", direction)
	// A daemon that predates this route keeps serving its live sessions
	// after pw is updated, so this client meets one routinely; it took no
	// direction, which is the same answer as a turn that ended.
	if daemonErrStatus(err, http.StatusNotFound) {
		return "", false, nil
	}
	return noteID, delivered, err
}

// direct steers direction into a running turn at path, returning the id the daemon gave it.
func (c *daemonConn) direct(ctx context.Context, path string, direction serverapi.DirectionRequest) (noteID string, delivered bool, err error) {
	var out serverapi.DirectionResponse
	if err := c.call(ctx, http.MethodPost, path, direction, &out); err != nil {
		return "", false, err
	}
	return out.Id, out.Delivered, nil
}

func (c *daemonConn) withdrawDirection(ctx context.Context, id string, noteIDs []string) ([]string, error) {
	return c.withdraw(ctx, "/v1/sessions/"+url.PathEscape(id)+"/direction/withdraw", noteIDs)
}

// withdraw takes back steered messages at path, returning the ids taken back; the model already has the rest.
func (c *daemonConn) withdraw(ctx context.Context, path string, noteIDs []string) ([]string, error) {
	var out serverapi.DirectionWithdrawResponse
	if err := c.call(ctx, http.MethodPost, path, serverapi.DirectionWithdrawRequest{Ids: noteIDs}, &out); err != nil {
		// A daemon that predates this route can't take a message back; it reaches the model.
		if daemonErrStatus(err, http.StatusNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return out.Withdrawn, nil
}

func (c *daemonConn) sendNow(ctx context.Context, id string) error {
	return c.sendNowAt(ctx, "/v1/sessions/"+url.PathEscape(id)+"/direction/now")
}

// sendNowAt asks the turn at path to take its steered messages at once; a daemon that predates it delivers them at the next step.
func (c *daemonConn) sendNowAt(ctx context.Context, path string) error {
	if err := c.call(ctx, http.MethodPost, path, nil, nil); err != nil && !daemonErrStatus(err, http.StatusNotFound) {
		return err
	}
	return nil
}

func (c *daemonConn) subagentDirection(ctx context.Context, id, subId string, direction serverapi.DirectionRequest) (noteID string, delivered bool, err error) {
	return c.direct(ctx, "/v1/sessions/"+url.PathEscape(id)+"/subagents/"+url.PathEscape(subId)+"/direction", direction)
}

func (c *daemonConn) subagentWithdrawDirection(ctx context.Context, id, subId string, noteIDs []string) ([]string, error) {
	return c.withdraw(ctx, "/v1/sessions/"+url.PathEscape(id)+"/subagents/"+url.PathEscape(subId)+"/direction/withdraw", noteIDs)
}

func (c *daemonConn) subagentSendNow(ctx context.Context, id, subId string) error {
	return c.sendNowAt(ctx, "/v1/sessions/"+url.PathEscape(id)+"/subagents/"+url.PathEscape(subId)+"/direction/now")
}

func (c *daemonConn) subagentCommand(ctx context.Context, id, subId, name, args string) (serverapi.CommandResponse, error) {
	if err := c.requireInferenceCommand(ctx, name, args); err != nil {
		return serverapi.CommandResponse{}, err
	}
	var out serverapi.CommandResponse
	err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/subagents/"+url.PathEscape(subId)+"/commands", serverapi.CommandRequest{Name: name, Args: args}, &out)
	if err != nil {
		return out, err
	}
	return out.WithSandboxStatus(name), nil
}

func (c *daemonConn) subagentStop(ctx context.Context, id, subId string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/subagents/"+url.PathEscape(subId)+"/stop", nil, nil)
}

func (c *daemonConn) subagentDismiss(ctx context.Context, id, subId string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/subagents/"+url.PathEscape(subId)+"/dismiss", nil, nil)
}

func (c *daemonConn) shells(ctx context.Context, id string) ([]serverapi.Shell, error) {
	var out []serverapi.Shell
	err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/shells", nil, &out)
	return out, err
}

func (c *daemonConn) shellOutput(ctx context.Context, id, shellId string) (serverapi.ShellOutput, error) {
	var out serverapi.ShellOutput
	err := c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/shells/"+url.PathEscape(shellId)+"/output", nil, &out)
	return out, err
}

func (c *daemonConn) stopShell(ctx context.Context, id, shellId string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/shells/"+url.PathEscape(shellId)+"/stop", nil, nil)
}

func (c *daemonConn) subagentStopAll(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/subagents/stop-all", nil, nil)
}

func (c *daemonConn) subagentClear(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/subagents/clear", nil, nil)
}

func (c *daemonConn) deleteSession(ctx context.Context, id, worktreeRoot string) error {
	path := "/v1/sessions/" + url.PathEscape(id)
	if worktreeRoot != "" {
		path += "?" + url.Values{"worktree": {"remove"}, "worktreeRoot": {worktreeRoot}}.Encode()
	}
	return c.call(ctx, http.MethodDelete, path, nil, nil)
}

func (c *daemonConn) forkSession(ctx context.Context, id string, req serverapi.ForkRequest) (serverapi.ForkResponse, error) {
	var out serverapi.ForkResponse
	if req.Prompt != "" && req.TerminalEnv == nil {
		req.TerminalEnv = c.terminalReport(ctx)
	}
	err := c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/fork", req, &out)
	return out, err
}

func (c *daemonConn) archiveSession(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/archive", nil, nil)
}

func (c *daemonConn) unarchiveSession(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(id)+"/archive", nil, nil)
}

func (c *daemonConn) pinSession(ctx context.Context, id string, pinned bool) error {
	method := http.MethodDelete
	if pinned {
		method = http.MethodPost
	}
	return c.call(ctx, method, "/v1/sessions/"+url.PathEscape(id)+"/pin", nil, nil)
}

// ListAgentSessions returns this machine's piko sessions: the daemon's
// listing (live status included) when one is serving, else the store's, with
// leased sessions marked by their holder. Listing never starts a daemon.
func ListAgentSessions(ctx context.Context) ([]serverapi.Session, error) {
	if dial, err := LocalDaemonDialer(); err == nil {
		if sessions, err := newDaemonConn(dial).listSessions(ctx); err == nil {
			return sessions, nil
		}
	}
	summaries, leases, err := ListSessionsAndLeases()
	if err != nil {
		return nil, err
	}
	out := make([]serverapi.Session, 0, len(summaries))
	for _, sum := range summaries {
		row := summaryRow(sum)
		if lease := leases[sum.Id]; lease != nil && lease.Host != "" && !lease.stale() && !lease.sameProcess() {
			row.Status = serverapi.SessionStatusLiveElsewhere
			row.LiveHost = lease.Host
		}
		out = append(out, row)
	}
	fillBranches(out)
	return out, nil
}

func (c *daemonConn) remotePolicy(ctx context.Context) (*serverapi.RemotePolicy, error) {
	var out serverapi.RemotePolicy
	if err := c.call(ctx, http.MethodGet, "/v1/remote-policy", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *daemonConn) enableExistingRemoteControl(ctx context.Context) (serverapi.EnableExistingResult, error) {
	var out serverapi.EnableExistingResult
	err := c.call(ctx, http.MethodPost, "/v1/remote-policy/enable-existing", nil, &out)
	if daemonRouteMissing(err) {
		return out, errors.New("restart the daemon to enable remote control for existing sessions")
	}
	return out, err
}

func (c *daemonConn) patchRemotePolicy(ctx context.Context, patch serverapi.RemotePolicyPatch) (*serverapi.RemotePolicy, error) {
	var out serverapi.RemotePolicy
	if err := c.call(ctx, http.MethodPatch, "/v1/remote-policy", patch, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
