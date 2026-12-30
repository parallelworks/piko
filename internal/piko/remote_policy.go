package piko

import (
	"context"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

// remotePolicy is the owner's word on what a remote origin may do on this
// machine. It is read from the machine's and the user's settings files alone: a
// workspace file is repository-controlled and must never open a machine to
// remote drive.
type remotePolicy struct {
	// newSessionsOn starts new sessions with remote control on; a resumed
	// session keeps the reach its owner gave it.
	newSessionsOn bool
	// remoteStart lets a remote origin start sessions here.
	remoteStart bool
	// remoteShell lets a remote origin run ! commands in a session here.
	remoteShell bool
	// ceiling is the widest mode a remote origin may drive.
	ceiling permissions.Mode
	// selfConnect lets the daemon dial the platform itself.
	selfConnect bool
	// managed is the machine's administrator taking the policy out of the user's hands; see settings.SystemCode.
	managed bool
}

// loadRemotePolicy reads the settings files each time, so a change applies to
// the next request without restarting the daemon. The machine's file sets
// defaults the user's file overrides, unless it manages the policy.
func loadRemotePolicy() remotePolicy {
	policy := remotePolicy{ceiling: permissions.DefaultRemoteCeiling, selfConnect: true}
	system := settings.LoadSystemCode()
	policy.apply(system.RemoteControl)
	policy.managed = system.Managed
	if !policy.managed {
		policy.apply(settings.LoadCode().RemoteControl)
	}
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
	if cfg.Shell != nil {
		p.remoteShell = *cfg.Shell
	}
	if mode, ok := permissions.ParseMode(cfg.MaxPermissionMode); ok {
		p.ceiling = mode
	}
	if cfg.SelfConnect != nil {
		p.selfConnect = *cfg.SelfConnect
	}
}

// managedRemote holds every request on a managed machine to the remote gate: there the platform is the daemon's
// only rightful client, and anything else that reaches the socket runs as the daemon's user, as the agent's own
// commands do.
func managedRemote(next http.Handler) http.Handler {
	remote := forceRemote(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if settings.LoadSystemCode().Managed {
			remote.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func remoteCeiling() permissions.Mode { return loadRemotePolicy().ceiling }

// refusesRemoteShell reports a remote ! command the owner hasn't allowed. It is checked before forwarding one to a
// peer daemon, as an older build there runs it whatever the setting says.
func refusesRemoteShell(r *http.Request) bool {
	if r.Method != http.MethodPost || r.Header.Get(serverapi.UserHeader) == "" {
		return false
	}
	id, ok := sessionPath(r.URL.Path)
	return ok && r.URL.Path == "/v1/sessions/"+id+"/shell" && !loadRemotePolicy().remoteShell
}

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
	return "https://" + host + "/code?session=" + agent.SessionId()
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
	return serverapi.RemotePolicy{NewSessions: p.newSessionsOn, Start: p.remoteStart, Shell: p.remoteShell, MaxPermissionMode: p.ceiling.String(), Managed: p.managed}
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

func requireLocalRemoteSetup(remoteUser string) error {
	if loadRemotePolicy().managed {
		return problems.MachineManaged.New(msgMachineManaged)
	}
	if remoteUser != "" {
		return mapSessionErr(errRemoteControlLocal)
	}
	return nil
}

func (s *appServer) registerRemotePolicyRoutes(api huma.API) {
	huma.Get(api, "/v1/remote-policy", func(ctx context.Context, _ *struct{}) (*remotePolicyOutput, error) {
		return &remotePolicyOutput{Body: s.refreshRemotePolicy()}, nil
	})
	huma.Post(api, "/v1/remote-policy/enable-existing", func(ctx context.Context, input *struct {
		RemoteUser string `header:"X-PW-User"`
	}) (*struct {
		Body serverapi.EnableExistingResult
	}, error) {
		if err := requireLocalRemoteSetup(input.RemoteUser); err != nil {
			return nil, err
		}
		result, err := s.enableExistingRemoteControl(ctx)
		if err != nil {
			return nil, err
		}
		return &struct {
			Body serverapi.EnableExistingResult
		}{result}, nil
	})
	huma.Patch(api, "/v1/remote-policy", func(ctx context.Context, input *remotePolicyInput) (*remotePolicyOutput, error) {
		if err := requireLocalRemoteSetup(input.RemoteUser); err != nil {
			return nil, err
		}
		p := input.Body
		if p.MaxPermissionMode != nil {
			if _, ok := permissions.ParseMode(*p.MaxPermissionMode); !ok {
				return nil, invalid(problems.PermissionModeInvalid, "invalid remote permission ceiling %q", *p.MaxPermissionMode)
			}
		}
		if p.NewSessions == nil && p.Start == nil && p.Shell == nil && p.MaxPermissionMode == nil {
			return &remotePolicyOutput{Body: s.refreshRemotePolicy()}, nil
		}
		if err := settings.SaveCodeRemoteControl(func(rc *settings.RemoteControlSettings) {
			if p.NewSessions != nil {
				rc.NewSessions = p.NewSessions
			}
			if p.Start != nil {
				rc.Start = p.Start
			}
			if p.Shell != nil {
				rc.Shell = p.Shell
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
