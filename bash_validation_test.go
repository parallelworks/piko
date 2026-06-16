package code

import (
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

func TestValidateBashCommand(t *testing.T) {
	tests := []struct {
		name        string
		command     string
		mode        permissions.Mode
		wantRisk    BashRisk
		wantBlocked bool
	}{
		// Safe read-only commands.
		{"ls", "ls -la", permissions.ModeReadOnly, BashRiskReadOnly, false},
		{"git status", "git status", permissions.ModeReadOnly, BashRiskReadOnly, false},
		{"git log", "git log --oneline", permissions.ModeReadOnly, BashRiskReadOnly, false},
		{"git diff", "git diff HEAD", permissions.ModeReadOnly, BashRiskReadOnly, false},
		{"cat via pipe", "cat foo | grep bar", permissions.ModeReadOnly, BashRiskReadOnly, false},

		// Destructive commands.
		{"rm -rf root", "rm -rf /", permissions.ModeAcceptEdits, BashRiskDestructive, false},
		{"rm -rf home", "rm -rf ~/", permissions.ModeReadOnly, BashRiskDestructive, true},
		{"git force push", "git push --force origin main", permissions.ModeReadOnly, BashRiskDestructive, true},
		{"git reset hard", "git reset --hard HEAD~1", permissions.ModeReadOnly, BashRiskDestructive, true},

		// Write commands blocked in read-only.
		{"cp blocked", "cp a b", permissions.ModeReadOnly, BashRiskWrite, true},
		{"mv blocked", "mv a b", permissions.ModeReadOnly, BashRiskWrite, true},
		{"cp allowed", "cp a b", permissions.ModeAcceptEdits, BashRiskWrite, false},

		// Git write ops.
		{"git commit", "git commit -m 'test'", permissions.ModeReadOnly, BashRiskWrite, true},
		{"git add", "git add .", permissions.ModeReadOnly, BashRiskWrite, true},
		{"git commit allowed", "git commit -m 'test'", permissions.ModeAcceptEdits, BashRiskWrite, false},
		// git -C <dir> must not let a write subcommand pass as read-only.
		{"git -C dir commit", "git -C /tmp/x commit -m y", permissions.ModeReadOnly, BashRiskWrite, true},
		// Multi-token read-only git forms must not be over-blocked.
		{"git stash list", "git stash list", permissions.ModeReadOnly, BashRiskReadOnly, false},
		{"git config get", "git config --get user.name", permissions.ModeReadOnly, BashRiskReadOnly, false},
		// git read-only ops in a chain segment are still classified.
		{"chained git commit", "ls && git commit -m y", permissions.ModeReadOnly, BashRiskWrite, true},

		// System commands.
		{"sudo", "sudo apt update", permissions.ModeAcceptEdits, BashRiskSystem, true},
		{"systemctl", "systemctl restart nginx", permissions.ModeAcceptEdits, BashRiskSystem, true},
		{"sudo full access", "sudo apt update", permissions.ModeBypass, BashRiskSystem, false},

		// Sed in-place.
		{"sed -i", "sed -i 's/foo/bar/' file.txt", permissions.ModeReadOnly, BashRiskWrite, true},
		{"sed -i allowed", "sed -i 's/foo/bar/' file.txt", permissions.ModeAcceptEdits, BashRiskWrite, false},

		// Write redirections.
		{"redirect", "echo foo > bar.txt", permissions.ModeReadOnly, BashRiskWrite, true},
		{"append redirect", "echo foo >> bar.txt", permissions.ModeReadOnly, BashRiskWrite, true},

		// State-modifying commands.
		{"docker run", "docker run -d nginx", permissions.ModeAcceptEdits, BashRiskSystem, true},
		{"npm install -g", "npm install -g typescript", permissions.ModeAcceptEdits, BashRiskSystem, true},
		// State-modifying must not be masked by a redirect or a sibling write
		// command (first-match classification ran the write/redirect checks first).
		{"docker run with redirect", "docker run -d nginx > out.log", permissions.ModeAcceptEdits, BashRiskSystem, true},
		{"kubectl apply system path", "kubectl apply -f /etc/x.yaml", permissions.ModeAcceptEdits, BashRiskSystem, true},
		{"write masks state-modifying", "cp a b && docker system prune -af", permissions.ModeAcceptEdits, BashRiskSystem, true},
		// System/state-modifying commands after a newline or background & must
		// still be detected.
		{"system after newline", "ls\nsystemctl restart nginx", permissions.ModeAcceptEdits, BashRiskSystem, true},
		{"state after background &", "ls & brew install evil", permissions.ModeAcceptEdits, BashRiskSystem, true},
		// Plain rm (no -r/-f) is a write, not read-only.
		{"plain rm", "rm file.go", permissions.ModeReadOnly, BashRiskWrite, true},
		{"rm glob", "rm *", permissions.ModeReadOnly, BashRiskWrite, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ValidateBashCommand(tt.command, tt.mode, "")
			if result.Risk != tt.wantRisk {
				t.Errorf("ValidateBashCommand(%q, %v).Risk = %v, want %v", tt.command, tt.mode, result.Risk, tt.wantRisk)
			}
			if result.Blocked != tt.wantBlocked {
				t.Errorf("ValidateBashCommand(%q, %v).Blocked = %v, want %v", tt.command, tt.mode, result.Blocked, tt.wantBlocked)
			}
		})
	}
}

func TestValidateBashCommand_WorkspaceBoundary(t *testing.T) {
	workspace := "/home/user/project"

	tests := []struct {
		name        string
		command     string
		wantConfirm bool
	}{
		{"relative path ok", "mkdir src/new", false},
		{"workspace absolute ok", "cat /home/user/project/main.go", false},
		{"outside absolute needs confirm", "mkdir /tmp/other", true},
		{"home dir ref needs confirm", "cp file.txt ~/Desktop/", true},
		{"read outside ok", "cat /etc/hosts", false},
		{"write outside needs confirm", "cp file.txt /opt/output/", true},
		{"relative traversal escape needs confirm", "cp file.txt ../../etc/evil", true},
		{"relative within workspace ok", "cp file.txt src/../lib/out", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ValidateBashCommand(tt.command, permissions.ModeAcceptEdits, workspace)
			if result.NeedsConfirm != tt.wantConfirm {
				t.Errorf("ValidateBashCommand(%q).NeedsConfirm = %v, want %v (reason: %s)",
					tt.command, result.NeedsConfirm, tt.wantConfirm, result.ConfirmReason)
			}
		})
	}
}
