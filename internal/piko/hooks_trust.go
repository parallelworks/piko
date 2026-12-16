package piko

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/hooks"
)

// Project settings ship with the repo, so their hooks are arbitrary code from
// whoever authored the clone. They stay inert until the user trusts the exact
// config (fingerprint match) via /hooks trust; any later edit re-gates them.

type hooksTrustStore struct {
	// Workspaces maps workspace path -> approved project-hooks fingerprint.
	Workspaces map[string]string `json:"workspaces"`
}

func hooksTrustPath() (string, error) {
	return appdirs.StatePath("code-hooks-trust.json")
}

func loadHooksTrust() hooksTrustStore {
	store := hooksTrustStore{Workspaces: map[string]string{}}
	path, err := hooksTrustPath()
	if err != nil {
		return store
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return store
	}
	_ = json.Unmarshal(data, &store)
	if store.Workspaces == nil {
		store.Workspaces = map[string]string{}
	}
	return store
}

func saveTrustedHooksFingerprint(workspace, fingerprint string) error {
	store := loadHooksTrust()
	store.Workspaces[workspace] = fingerprint
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	path, err := hooksTrustPath()
	if err != nil {
		return err
	}
	if err := appdirs.EnsureParent(path); err != nil {
		return err
	}
	// Atomic replace so a concurrent reader never sees a torn write. Two
	// sessions racing can still last-write-win, but only ever toward un-trust.
	return atomicfile.WriteFile(path, data, 0o600)
}

// unmarshalableFingerprint marks a config that could not be hashed; it never
// compares equal to a trusted entry (fail closed) and is refused by trust.
const unmarshalableFingerprint = "unmarshalable"

// projectHooksFingerprint hashes the non-user layers' hook config; "" means no
// project hooks exist.
func projectHooksFingerprint(layers []hooks.Layer) string {
	type entry struct {
		Source string                       `json:"source"`
		Hooks  map[string][]json.RawMessage `json:"hooks"`
	}
	var entries []entry
	for _, l := range layers {
		if l.UserLevel || len(l.Hooks) == 0 {
			continue
		}
		entries = append(entries, entry{Source: l.Source, Hooks: l.Hooks})
	}
	if len(entries) == 0 {
		return ""
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return unmarshalableFingerprint
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// gateProjectHooks strips project-layer hooks unless the user has trusted the
// current config; a warning tells them how to review and enable. In a
// worktree of the checkout at launch, hooks trusted there stay trusted while
// they are the same.
func gateProjectHooks(workspace, launch string, layers []hooks.Layer) ([]hooks.Layer, []hooks.Warning) {
	fp := projectHooksFingerprint(layers)
	trust := loadHooksTrust().Workspaces
	if fp == "" || (fp != unmarshalableFingerprint && fp == trust[workspace]) {
		return layers, nil
	}
	if launch != workspace && fp != unmarshalableFingerprint && projectHooksFingerprint(rebaseHookLayers(layers, workspace, launch)) == trust[launch] {
		return layers, nil
	}
	var kept []hooks.Layer
	var warns []hooks.Warning
	for _, l := range layers {
		if l.UserLevel || len(l.Hooks) == 0 {
			kept = append(kept, l)
			continue
		}
		warns = append(warns, hooks.Warning{Source: l.Source,
			Message: "project hooks are disabled until you trust them; run /hooks to review, then /hooks trust"})
	}
	return kept, warns
}

// untrustedProjectBindings lists the gated project hooks so /hooks can show
// what /hooks trust would enable. It takes the caller's layer snapshot so the
// listing and the recorded reviewed-fingerprint describe the same bytes.
func untrustedProjectBindings(workspace, launch string, layers []hooks.Layer) []hooks.BindingInfo {
	if _, warns := gateProjectHooks(workspace, launch, layers); len(warns) == 0 {
		return nil
	}
	var project []hooks.Layer
	for _, l := range layers {
		if !l.UserLevel && len(l.Hooks) > 0 {
			project = append(project, l)
		}
	}
	cfg, _ := hooks.ParseConfig(project)
	return cfg.Bindings()
}
