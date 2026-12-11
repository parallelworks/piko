package format

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// PrintJSON marshals v as indented JSON to stdout, returning any encode error.
func PrintJSON(v any) error {
	return writeJSON(os.Stdout, v)
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("error encoding JSON: %w", err)
	}
	fmt.Fprintln(w, string(b))
	return nil
}

// FmtStrPtr renders a *string, returning empty for nil.
func FmtStrPtr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ResolveOutputFormat downgrades "interactive" to "text" when stdout is not a terminal, unless the user explicitly chose interactive.
func ResolveOutputFormat(cmd *cobra.Command, format string) string {
	if format == "interactive" && !cmd.Flags().Changed("output") && !term.IsTerminal(int(os.Stdout.Fd())) {
		return "text"
	}
	return format
}

// CompactAgeSince is a terse relative-time label for dense lists, measured
// against an explicit now: "now", "2m ago", "7h ago", "3d ago", "2mo ago".
func CompactAgeSince(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return fmt.Sprintf("%dmo ago", int(d.Hours()/24/30))
	}
}
