package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
)

// Project settings ship with the repo, so their hooks are arbitrary code from
// whoever authored the clone. They stay inert until the user trusts the exact
// config (fingerprint match) via /hooks trust; any later edit re-gates them.

type trustStore struct {
	// Workspaces maps workspace path -> approved project-hooks fingerprint.
	Workspaces map[string]string `json:"workspaces"`
}

// TrustPath is the file that records which project hooks the user trusted.
func TrustPath() (string, error) {
	return appdirs.StatePath("code-hooks-trust.json")
}

func loadTrust() trustStore {
	store := trustStore{Workspaces: map[string]string{}}
	path, err := TrustPath()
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

// TrustedFingerprint is the project-hooks fingerprint the user trusted in
// workspace; "" means none.
func TrustedFingerprint(workspace string) string {
	return loadTrust().Workspaces[workspace]
}

// SaveTrustedFingerprint trusts the project hooks in workspace for as long as
// their fingerprint is this one.
func SaveTrustedFingerprint(workspace, fingerprint string) error {
	store := loadTrust()
	store.Workspaces[workspace] = fingerprint
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	path, err := TrustPath()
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

// UnmarshalableFingerprint marks a config that could not be hashed; it never
// compares equal to a trusted entry (fail closed) and is refused by trust.
const UnmarshalableFingerprint = "unmarshalable"

// ProjectFingerprint hashes the non-user layers' hook config; "" means no
// project hooks exist.
func ProjectFingerprint(layers []Layer) string {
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
		return UnmarshalableFingerprint
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// GateProject strips project-layer hooks unless the user has trusted the
// current config; a warning tells them how to review and enable. In a
// worktree of the checkout at launch, hooks trusted there stay trusted while
// they are the same.
func GateProject(workspace, launch string, layers []Layer) ([]Layer, []Warning) {
	fp := ProjectFingerprint(layers)
	trust := loadTrust().Workspaces
	if fp == "" || (fp != UnmarshalableFingerprint && fp == trust[workspace]) {
		return layers, nil
	}
	if launch != workspace && fp != UnmarshalableFingerprint && ProjectFingerprint(rebaseLayers(layers, workspace, launch)) == trust[launch] {
		return layers, nil
	}
	var kept []Layer
	var warns []Warning
	for _, l := range layers {
		if l.UserLevel || len(l.Hooks) == 0 {
			kept = append(kept, l)
			continue
		}
		warns = append(warns, Warning{Source: l.Source,
			Message: "project hooks are disabled until you trust them; run /hooks to review, then /hooks trust"})
	}
	return kept, warns
}

// rebaseLayers names each layer from inside dir as the same file inside launch would be named.
func rebaseLayers(layers []Layer, dir, launch string) []Layer {
	out := slices.Clone(layers)
	for i, l := range out {
		if rel, err := filepath.Rel(dir, l.Source); err == nil && filepath.IsLocal(rel) {
			out[i].Source = filepath.Join(launch, rel)
		}
	}
	return out
}

// UntrustedProjectBindings lists the gated project hooks so /hooks can show
// what /hooks trust would enable. It takes the caller's layer snapshot so the
// listing and the recorded reviewed-fingerprint describe the same bytes.
func UntrustedProjectBindings(workspace, launch string, layers []Layer) []BindingInfo {
	if _, warns := GateProject(workspace, launch, layers); len(warns) == 0 {
		return nil
	}
	var project []Layer
	for _, l := range layers {
		if !l.UserLevel && len(l.Hooks) > 0 {
			project = append(project, l)
		}
	}
	cfg, _ := ParseConfig(project)
	return cfg.Bindings()
}
