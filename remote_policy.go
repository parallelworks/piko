package code

import (
	"context"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
)

// remotePolicy is the owner's word on what a remote origin may do on this
// machine. It is read from the user-level settings file, over the machine
// administrator's defaults: a workspace file is repository-controlled and must
// never open a machine to remote drive.
type remotePolicy struct {
	// newSessionsOn starts new sessions with remote control on; a resumed
	// session keeps the reach its owner gave it.
	newSessionsOn bool
	// remoteStart lets a remote origin start sessions here.
	remoteStart bool
	// ceiling is the widest mode a remote origin may drive.
	ceiling permissions.Mode
	// selfConnect lets the daemon dial the platform itself.
	selfConnect bool
}

// loadRemotePolicy reads the settings file each time, so a change applies to
// the next request without restarting the daemon.
func loadRemotePolicy() remotePolicy {
	policy := remotePolicy{ceiling: permissions.DefaultRemoteCeiling, selfConnect: true}
	policy.apply(settings.LoadSystemRemoteControl())
	policy.apply(settings.LoadCode().RemoteControl)
	return policy
}

func (p *remotePolicy) apply(cfg *settings.RemoteControlSettings) {
	if cfg == nil {
		return
	}
	if cfg.NewSessions != nil {
		p.newSessionsOn = *cfg.NewSessions
	}
	if cfg.Start != nil {
		p.remoteStart = *cfg.Start
	}
	if mode, ok := permissions.ParseMode(cfg.MaxPermissionMode); ok {
		p.ceiling = mode
	}
	if cfg.SelfConnect != nil {
		p.selfConnect = *cfg.SelfConnect
	}
}

func remoteCeiling() permissions.Mode { return loadRemotePolicy().ceiling }

// applyOwnerSettings re-reads the permission settings only the user's own file sets, so a change applies from the next turn.
func applyOwnerSettings(engine *permissions.Engine) {
	engine.SetRemoteCeiling(remoteCeiling())
	engine.SetPlanReview(settings.LoadCode().AutoModeDuringPlan())
}

// remoteSessionURL is where the web app shows the session, empty while remote
// control is off or no platform is configured.
func remoteSessionURL(agent *Agent) string {
	if !agent.RemoteControl() {
		return ""
	}
	client := agent.currentClient()
	if client == nil {
		return ""
	}
	host := platformAddr(client.PlatformHost())
	if host == "" {
		return ""
	}
	return "https://" + host + "/code?session=" + agent.sessionId
}

// platformAddr reduces a platform URL to the host[:port] the web app and tunnel use.
func platformAddr(server string) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(server, "https://"), "http://"), "/")
}

func aboveRemoteCeiling(mode permissions.Mode) bool {
	return exceedsCeiling(mode, remoteCeiling())
}

// remoteCantEdit reports whether a remote origin driving a session at mode may not change files.
func remoteCantEdit(mode permissions.Mode) bool {
	return permissions.ReadOnlyMode(permissions.Clamp(mode, remoteCeiling()))
}

// errWorktreeReadOnly refuses a remote origin removing a worktree, which is an edit, for a session it drives where
// edits are refused.
func errWorktreeReadOnly(mode permissions.Mode) error {
	if remoteCantEdit(mode) {
		return problems.WorktreeReadOnly.New("the session can't change files when driven remotely, so its worktree was kept")
	}
	return nil
}

// exceedsCeiling is the one spelling of the ceiling predicate; every route that
// refuses or clamps remote drive answers to it.
func exceedsCeiling(mode, ceiling permissions.Mode) bool {
	return permissions.Clamp(mode, ceiling) != mode
}

func (p remotePolicy) wire() serverapi.RemotePolicy {
	return serverapi.RemotePolicy{NewSessions: p.newSessionsOn, Start: p.remoteStart, MaxPermissionMode: p.ceiling.String()}
}

func (s *appServer) refreshRemotePolicy() serverapi.RemotePolicy {
	policy := loadRemotePolicy().wire()
	s.remotePolicyState.Store(&policy)
	return policy
}

func (s *appServer) remotePolicySnapshot() serverapi.RemotePolicy {
	if s != nil {
		if policy := s.remotePolicyState.Load(); policy != nil {
			return *policy
		}
	}
	return serverapi.RemotePolicy{MaxPermissionMode: permissions.DefaultRemoteCeiling.String()}
}

type remotePolicyOutput struct {
	Body serverapi.RemotePolicy
}

type remotePolicyInput struct {
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.RemotePolicyPatch
}

func (s *appServer) registerRemotePolicyRoutes(api huma.API) {
	huma.Get(api, "/v1/remote-policy", func(ctx context.Context, _ *struct{}) (*remotePolicyOutput, error) {
		return &remotePolicyOutput{Body: s.refreshRemotePolicy()}, nil
	})
	huma.Patch(api, "/v1/remote-policy", func(ctx context.Context, input *remotePolicyInput) (*remotePolicyOutput, error) {
		if input.RemoteUser != "" {
			return nil, mapSessionErr(errRemoteControlLocal)
		}
		p := input.Body
		if p.MaxPermissionMode != nil {
			if _, ok := permissions.ParseMode(*p.MaxPermissionMode); !ok {
				return nil, invalid(problems.PermissionModeInvalid, "invalid remote permission ceiling %q", *p.MaxPermissionMode)
			}
		}
		if p.NewSessions == nil && p.Start == nil && p.MaxPermissionMode == nil {
			return &remotePolicyOutput{Body: s.refreshRemotePolicy()}, nil
		}
		if err := settings.SaveCodeRemoteControl(func(rc *settings.RemoteControlSettings) {
			if p.NewSessions != nil {
				rc.NewSessions = p.NewSessions
			}
			if p.Start != nil {
				rc.Start = p.Start
			}
			if p.MaxPermissionMode != nil {
				rc.MaxPermissionMode = *p.MaxPermissionMode
			}
		}); err != nil {
			return nil, err
		}
		policy := s.refreshRemotePolicy()
		s.emitStateAll()
		s.tunnel.nudge(true)
		return &remotePolicyOutput{Body: policy}, nil
	})
}
