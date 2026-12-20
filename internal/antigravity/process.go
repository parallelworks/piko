package antigravity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/parallelworks/piko/internal/bridgetool"
	"github.com/parallelworks/piko/procgroup"
)

// Binary is the Antigravity CLI's command.
const Binary = "agy"

type Config struct {
	Binary string
	Home   Home
	// Env is the process's environment, os.Environ when nil.
	Env []string
	// Version names piko to agy.
	Version string
}

// Process is one agy acp process serving one piko session's conversations.
type Process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	conn   *acp.ClientSideConnection
	client *client
	home   Home
	exited chan struct{}
	stderr *tail
	err    error
	// Agent is the version agy reported.
	Agent string
	// Images reports agy taking images in a prompt.
	Images bool

	watchMu sync.Mutex
	// unwatch stops shutting agy down with the context Start took.
	unwatch func() bool
}

// Start runs agy and agrees the protocol with it; the process lasts until Shutdown or ctx ends.
func Start(ctx context.Context, cfg Config) (*Process, error) {
	binary := executable(cmp.Or(cfg.Binary, Binary))
	cmd := exec.Command(binary, "acp", "--gemini-dir", string(cfg.Home), "--agent", agentName)
	cmd.Dir = cfg.Home.Workspace()
	env := cfg.Env
	if env == nil {
		env = os.Environ()
	}
	// piko's tool server listens on loopback, which a proxy must not carry its token to.
	cmd.Env = bridgetool.BypassProxy(env, "127.0.0.1")
	procgroup.Set(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &Process{cmd: cmd, stdin: stdin, client: newClient(), home: cfg.Home, exited: make(chan struct{}), stderr: &tail{limit: 8 << 10}}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotInstalled
		}
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		_ = procgroup.Kill(cmd)
		p.err = err
		close(p.exited)
	}()
	p.conn = acp.NewClientSideConnection(p.client, stdin, stdout)
	p.conn.SetLogger(slog.New(slog.DiscardHandler))
	stop := context.AfterFunc(ctx, p.Shutdown)
	defer stop()
	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	init, err := p.conn.Initialize(startCtx, acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber,
		ClientInfo:      &acp.Implementation{Name: "piko", Version: cmp.Or(cfg.Version, "dev")},
	})
	if err != nil {
		p.Shutdown()
		return nil, p.failure("start Antigravity", err)
	}
	if init.ProtocolVersion != acp.ProtocolVersionNumber {
		p.Shutdown()
		return nil, fmt.Errorf("Antigravity speaks ACP version %d; piko speaks version %d", init.ProtocolVersion, acp.ProtocolVersionNumber)
	}
	sessions := init.AgentCapabilities.SessionCapabilities
	if sessions.Fork == nil || sessions.Resume == nil || sessions.Close == nil {
		p.Shutdown()
		return nil, errors.New("this Antigravity CLI can't fork, resume and close sessions over ACP; update it with `agy update`")
	}
	if init.AgentInfo != nil {
		p.Agent = init.AgentInfo.Version
	}
	p.Images = init.AgentCapabilities.PromptCapabilities.Image
	stop()
	p.watchMu.Lock()
	p.unwatch = context.AfterFunc(ctx, p.Shutdown)
	p.watchMu.Unlock()
	return p, nil
}

// Installed is ErrNotInstalled when agy can't be found.
func Installed(binary string) error {
	if _, err := exec.LookPath(executable(cmp.Or(binary, Binary))); err != nil {
		return ErrNotInstalled
	}
	return nil
}

// executable finds agy where its installer puts it, which a daemon's PATH may leave out.
func executable(name string) string {
	if name != Binary {
		return name
	}
	if _, err := exec.LookPath(name); err == nil {
		return name
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return name
	}
	if installed, err := exec.LookPath(filepath.Join(home, ".local", "bin", name)); err == nil {
		return installed
	}
	return name
}

// Exited closes when agy does.
func (p *Process) Exited() <-chan struct{} { return p.exited }

func (p *Process) Shutdown() {
	p.watchMu.Lock()
	if p.unwatch != nil {
		p.unwatch()
	}
	p.watchMu.Unlock()
	select {
	case <-p.exited:
		return
	default:
	}
	_ = p.stdin.Close()
	select {
	case <-p.exited:
	case <-time.After(2 * time.Second):
		_ = procgroup.Kill(p.cmd)
		<-p.exited
	}
}

// failure explains err, including why agy exited if it did.
func (p *Process) failure(action string, err error) error {
	select {
	case <-p.exited:
		detail := strings.TrimSpace(p.stderr.String())
		if detail == "" && p.err != nil {
			detail = p.err.Error()
		}
		if detail == "" {
			detail = "it exited"
		}
		return fmt.Errorf("%s: %w (%s)", action, ErrExited, detail)
	default:
	}
	return classify(err)
}

// Session is a conversation agy holds, and its options at the time.
type Session struct {
	ID      string
	Options Options
	// Plan is the Google AI plan agy reported for the account, such as "Google AI Ultra".
	Plan string
}

func (p *Process) New(ctx context.Context) (Session, error) {
	resp, err := p.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: p.home.Workspace(), McpServers: []acp.McpServer{}})
	if err != nil {
		return Session{}, p.failure("start an Antigravity session", err)
	}
	return Session{ID: string(resp.SessionId), Options: parseOptions(resp.ConfigOptions), Plan: planName(resp.Meta)}, nil
}

// Fork copies a conversation into a new one, which takes the agent's current system prompt.
func (p *Process) Fork(ctx context.Context, id string) (Session, error) {
	resp, err := p.conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: acp.SessionId(id), Cwd: p.home.Workspace(), McpServers: []acp.McpServer{}})
	if err != nil {
		return Session{}, p.failure("fork an Antigravity session", err)
	}
	return Session{ID: string(resp.SessionId), Options: parseOptions(resp.ConfigOptions), Plan: planName(resp.Meta)}, nil
}

// Resume reopens a conversation this home holds, such as after agy restarted.
func (p *Process) Resume(ctx context.Context, id string) (Session, error) {
	resp, err := p.conn.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(id), Cwd: p.home.Workspace(), McpServers: []acp.McpServer{}})
	if err != nil {
		return Session{}, p.failure("resume an Antigravity session", err)
	}
	return Session{ID: id, Options: parseOptions(resp.ConfigOptions), Plan: planName(resp.Meta)}, nil
}

func (p *Process) Close(ctx context.Context, id string) error {
	if _, err := p.conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: acp.SessionId(id)}); err != nil {
		return p.failure("close an Antigravity session", err)
	}
	return nil
}

// Set chooses value for the session's option and returns all its options, which can change with it.
func (p *Process) Set(ctx context.Context, id string, option Option, value string) (Options, error) {
	resp, err := p.conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{
		SessionId: acp.SessionId(id), ConfigId: acp.SessionConfigId(option), Value: acp.SessionConfigValueId(value),
	}})
	if err != nil {
		return Options{}, p.failure("change the Antigravity session's "+string(option), err)
	}
	return parseOptions(resp.ConfigOptions), nil
}

// cancelGrace is how long a cancelled turn has to stop on its own before piko stops waiting for it.
const cancelGrace = 5 * time.Second

// Prompt runs one turn, handing each of the session's updates to update until it ends. When ctx ends, it asks agy to stop the turn and returns ctx's cause; an agy that hasn't stopped after cancelGrace is shut down, so the turn's tool calls can't reach a later one.
func (p *Process) Prompt(ctx context.Context, id string, prompt []acp.ContentBlock, update func(acp.SessionUpdate)) (acp.PromptResponse, error) {
	p.client.listen(id, update)
	defer p.client.listen(id, nil)
	callCtx, cancelCall := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelCall()
	stopping := context.AfterFunc(ctx, func() {
		_ = p.conn.Cancel(context.WithoutCancel(ctx), acp.CancelNotification{SessionId: acp.SessionId(id)})
		timer := time.NewTimer(cancelGrace)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancelCall()
			p.Shutdown()
		case <-callCtx.Done():
		}
	})
	defer stopping()
	type result struct {
		resp acp.PromptResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := p.conn.Prompt(callCtx, acp.PromptRequest{SessionId: acp.SessionId(id), Prompt: prompt})
		done <- result{resp, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-p.exited:
	}
	// agy answers a cancelled turn with a cancelled stop and no error, which is still the turn ctx ended.
	if ctx.Err() != nil {
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled, Usage: r.resp.Usage}, context.Cause(ctx)
	}
	if r.err == nil && r.resp.StopReason == "" {
		return acp.PromptResponse{}, p.failure("run the Antigravity turn", ErrExited)
	}
	if r.err != nil {
		return acp.PromptResponse{}, p.failure("run the Antigravity turn", r.err)
	}
	return r.resp, nil
}

// tail keeps the end of what a process wrote.
type tail struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, b...)
	if extra := len(t.data) - t.limit; extra > 0 {
		t.data = t.data[extra:]
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.data)
}
