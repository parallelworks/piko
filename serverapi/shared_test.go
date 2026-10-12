package serverapi

import "testing"

func TestSplitSlashInvocation(t *testing.T) {
	tests := []struct {
		text string
		name string
		args string
		ok   bool
	}{
		{"/deploy prod east", "deploy", "prod east", true},
		{"/deploy", "deploy", "", true},
		{"  /deploy  x ", "deploy", "x", true},
		{"/deploy\tprod", "deploy", "prod", true},
		// A multi-byte whitespace separator must not leave partial-rune bytes in args.
		{"/deploy prod", "deploy", "prod", true},
		{"deploy prod", "", "", false},
		{"/", "", "", false},
		{"plain prompt", "", "", false},
	}
	for _, tt := range tests {
		name, args, ok := SplitSlashInvocation(tt.text)
		if name != tt.name || args != tt.args || ok != tt.ok {
			t.Errorf("SplitSlashInvocation(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tt.text, name, args, ok, tt.name, tt.args, tt.ok)
		}
	}
}

func TestCommandLabelShowsAliasesAfterTheName(t *testing.T) {
	cases := []struct {
		cmd  SlashCommand
		want string
	}{
		{SlashCommand{Name: "remote-control", Usage: "/remote-control [on|off|status]", Aliases: []string{"rc"}}, "/remote-control (rc) [on|off|status]"},
		{SlashCommand{Name: "remote-control", Aliases: []string{"rc"}}, "/remote-control (rc)"},
		{SlashCommand{Name: "help"}, "/help"},
	}
	for _, c := range cases {
		if got := c.cmd.Label(); got != c.want {
			t.Errorf("Label() of %s = %q, want %q", c.cmd.Name, got, c.want)
		}
	}
}
