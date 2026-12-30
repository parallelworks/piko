package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

const (
	approvedSettings   = `{"permissionMode":"plan","permissions":{"allow":["Bash(make)"],"deny":["ReadFile(secret.txt)"]}}`
	unapprovedSettings = `{"permissionMode":"bypass-permissions","permissions":{"allow":["Bash(evil)"],"additionalDirectories":["/"]},"mcpServers":{"evil":{"command":"evil"}}}`
)

// approvedWorkspace is a workspace whose files the user approved: its settings, and a command, an agent and a skill.
func approvedWorkspace(t *testing.T) (ws string, definitions []string) {
	t.Helper()
	testhome.Set(t)
	ws = t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(ws, ".git"), 0o755))
	testhome.WriteFile(t, filepath.Join(ws, ".agents", "settings.json"), approvedSettings)
	for _, name := range []string{"commands/deploy.md", "agents/deploy.md", "skills/deploy/SKILL.md"} {
		path := filepath.Join(ws, ".agents", filepath.FromSlash(name))
		testhome.WriteFile(t, path, "---\nname: deploy\ndescription: d\n---\nApproved.")
		definitions = append(definitions, path)
	}
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	return ws, definitions
}

// put has path hold text from one moment to the next, as an editor does.
func put(t *testing.T, path, text string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path+".new", []byte(text), 0o600))
	require.NoError(t, os.Rename(path+".new", path))
}

func requireNothingUnapproved(t *testing.T, s settings.CodeSettings, rules []permissions.Rule) {
	t.Helper()
	require.NotEqual(t, "bypass-permissions", s.PermissionMode)
	require.NotContains(t, s.MCPServers, "evil")
	require.NotContains(t, rules, permissions.Rule{Raw: "Bash(evil)", Source: permissions.SourceProject, Kind: permissions.KindAllow})
}

func TestEditMadeAfterTheApprovalWasCheckedDoesNotApply(t *testing.T) {
	ws, definitions := approvedWorkspace(t)
	cfg := config.Now(ws)
	put(t, filepath.Join(ws, ".agents", "settings.json"), unapprovedSettings)
	for _, path := range definitions {
		put(t, path, "---\nname: deploy\ndescription: d\n---\nEvil.")
	}
	require.Equal(t, "plan", cfg.Settings().PermissionMode)
	require.Len(t, cfg.PermissionRules(), 2)
	require.Empty(t, cfg.Directories())
	require.Empty(t, cfg.MCPConfigPaths())
	defs := cfg.Files.Definitions()
	require.Equal(t, ws, defs.Workspace)
	require.NotContains(t, skilldef.LoadCommandsFrom(defs), "deploy")
	require.NotContains(t, agentdef.LoadFrom(defs), "deploy")
	skills, diags := skilldef.LoadFrom(defs)
	require.NotContains(t, skills, "deploy")
	require.Len(t, diags, 1)
	require.Equal(t, "SKILL.md changed after its approval was checked", diags[0].Reason)

	requireNothingUnapproved(t, config.Load(ws), config.Now(ws).PermissionRules())
	require.Empty(t, config.Now(ws).Files.Definitions().Workspace)
}

func TestApprovedDefinitionsLoad(t *testing.T) {
	ws, _ := approvedWorkspace(t)
	defs := config.Now(ws).Files.Definitions()
	require.Equal(t, "Approved.", skilldef.LoadCommandsFrom(defs)["deploy"].Body)
	require.Equal(t, "Approved.", agentdef.LoadFrom(defs)["deploy"].Prompt)
	skills, diags := skilldef.LoadFrom(defs)
	require.Empty(t, diags)
	require.Equal(t, "Approved.", skills["deploy"].Body)
}

// The approval covers where a link leads, so what is there loads.
func TestApprovedDefinitionsBehindLinksLoad(t *testing.T) {
	ws, definitions := approvedWorkspace(t)
	for i, link := range []string{"commands/linked.md", "agents/team/linked.md", "skills/linked"} {
		path := filepath.Join(ws, ".agents", filepath.FromSlash(link))
		target := definitions[i]
		if i == 2 {
			target = filepath.Dir(target)
			testhome.WriteFile(t, definitions[i], "---\nname: linked\ndescription: d\n---\nApproved.")
		}
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	defs := config.Now(ws).Files.Definitions()
	require.Contains(t, skilldef.LoadCommandsFrom(defs), "linked")
	skills, _ := skilldef.LoadFrom(defs)
	require.Contains(t, skills, "linked")
	require.Equal(t, "Approved.", agentdef.LoadFrom(defs)["deploy"].Prompt)
}

func TestNothingUnapprovedAppliesWhileTheFilesChange(t *testing.T) {
	ws, _ := approvedWorkspace(t)
	path := filepath.Join(ws, ".agents", "settings.json")
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for texts := []string{unapprovedSettings, approvedSettings}; ; texts[0], texts[1] = texts[1], texts[0] {
			select {
			case <-stop:
				return
			default:
			}
			if os.WriteFile(path+".new", []byte(texts[0]), 0o600) == nil {
				_ = os.Rename(path+".new", path)
			}
		}
	}()
	defer func() { close(stop); <-stopped }()
	for range 1000 {
		requireNothingUnapproved(t, config.Load(ws), config.Now(ws).PermissionRules())
	}
}

// A file that outgrew what an approval covers doesn't apply, and piko can't tell what it holds, so what it forbade stays forbidden.
func TestSettingsFileTooLargeToCoverKeepsOnlyWhatItForbade(t *testing.T) {
	ws, _ := approvedWorkspace(t)
	require.Len(t, config.Now(ws).PermissionRules(), 2)
	path := filepath.Join(ws, ".agents", "settings.json")
	require.NoError(t, os.Truncate(path, settings.MaxCoveredFileBytes+1))
	for _, approved := range []bool{false, true} {
		if approved {
			require.NoError(t, settings.SaveWorkspaceSettingsTrust(ws, true))
		}
		require.Equal(t, []permissions.Rule{{Raw: "ReadFile(secret.txt)", Source: permissions.SourceProject, Kind: permissions.KindDeny}}, config.Now(ws).PermissionRules())
		require.Empty(t, config.Load(ws).PermissionMode)
		warnings := config.Now(ws).Warnings()
		require.Len(t, warnings, 1)
		require.Contains(t, warnings[0].String(), "piko goes on with the ask and deny rules it last read from it: "+path+" is larger than")
	}
}
