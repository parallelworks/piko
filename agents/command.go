package agents

import (
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/parallelworks/core/cmd/cli/internal/format"

	"github.com/parallelworks/core/cmd/cli/cmd/code"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/templates"
	"github.com/parallelworks/core/internal/auth"
	"github.com/spf13/cobra"
)

var (
	outputFormat string
	showAll      bool
)

// recentIdleShown caps the idle history the default view appends after the
// live sessions; the full store is behind --all.
const recentIdleShown = 10

// Cmd is the top-level `pw agents` command: the CLI view of the Agents
// surface. Today it lists this machine's pw code sessions; the platform
// registry extends it across machines.
var Cmd = &cobra.Command{
	Use:   "agents",
	Short: "Browse, attach to, and manage pw code agent sessions on this machine",
	Long: templates.LongDesc(`
		Browse pw code agent sessions and their live status: running, awaiting
		approval, idle, or live on another host that shares your home
		directory.

		The default interactive mode opens the agent command center: sessions
		grouped by project and filtered by status (needs you, working, ready,
		inactive, archived), with a details pane showing each one's last
		message. From it you can open, start, fork, rename, pin, stop, archive,
		restore, hide, or delete sessions, or start one in a new git worktree;
		press ? for the keys.
		Inside pw code, press ← at an empty prompt or run /agents to open it.
		It downgrades to the text listing when stdout is not a terminal.

		The text view shows every live session plus the most recent idle ones,
		leaving out archived sessions; **--all** lists every saved session.
		Listing sessions does not start the pw code daemon; attaching to one
		does.
	`),
	Example: templates.Examples(`
		# Open the agent command center
		pw agents

		# Live sessions plus recent history, as text
		pw agents -o text

		# Every saved session
		pw agents -o text --all

		# List as JSON
		pw agents -o json
	`),
	Args: cobra.NoArgs,
	RunE: run,
}

func init() {
	Cmd.Flags().StringVarP(&outputFormat, "output", "o", "interactive", "Output format (interactive, text, json); interactive opens the agent command center and downgrades to text when stdout is not a terminal")
	Cmd.Flags().BoolVarP(&showAll, "all", "a", false, "List every saved session, archived ones included, not just live ones and recent history")
}

func run(cmd *cobra.Command, _ []string) error {
	outputFormat = format.ResolveOutputFormat(cmd, outputFormat)
	switch outputFormat {
	case "interactive":
		return code.RunAgentsInteractive(cmd.Context())
	case "text", "json":
	default:
		return fmt.Errorf("invalid output format %q. Must be: interactive, text, json", outputFormat)
	}
	sessions, err := code.ListAgentSessions(cmd.Context())
	if err != nil {
		return err
	}
	omitted := 0
	if !showAll {
		sessions, omitted = defaultView(sessions)
	}
	if outputFormat == "json" {
		if sessions == nil {
			sessions = []serverapi.Session{}
		}
		return format.PrintJSON(sessions)
	}
	if len(sessions) == 0 {
		fmt.Println("No agent sessions on this machine. Start one with: " + auth.ProgramName() + " code")
		return nil
	}
	now := time.Now()
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tMODEL\tMSGS\tUPDATED\tTITLE")
	for _, s := range sessions {
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n",
			s.Id, renderStatus(s), s.Model, s.Messages,
			format.CompactAgeSince(s.UpdatedAt, now), title(s))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if omitted > 0 {
		fmt.Printf("… %d older idle or archived session(s) not shown; use --all to list every session\n", omitted)
	}
	return nil
}

// defaultView keeps every live session and the most recent idle ones, both in
// the listing's newest-first order, leaving out archived sessions,
// and reports how many rows were dropped.
func defaultView(sessions []serverapi.Session) ([]serverapi.Session, int) {
	var live, idle []serverapi.Session
	omitted := 0
	for _, s := range sessions {
		switch {
		case s.ArchivedAt != nil:
			omitted++
		case s.Status == serverapi.SessionStatusIdle:
			idle = append(idle, s)
		default:
			live = append(live, s)
		}
	}
	if len(idle) > recentIdleShown {
		omitted += len(idle) - recentIdleShown
		idle = idle[:recentIdleShown]
	}
	return append(live, idle...), omitted
}

func renderStatus(s serverapi.Session) string {
	if s.ArchivedAt != nil {
		return "archived"
	}
	if s.Status == serverapi.SessionStatusLiveElsewhere && s.LiveHost != "" {
		return "live on " + s.LiveHost
	}
	return s.Status
}

// title renders the session's label in the listing's column width.
func title(s serverapi.Session) string {
	label := serverapi.SessionLabel(s.Name, s.AutoName, s.Preview)
	if label == "" {
		return "(empty session)"
	}
	// A byte cut would land inside a multi-byte rune and print a mojibake tail.
	if runes := []rune(label); len(runes) > 60 {
		label = string(runes[:57]) + "..."
	}
	return label
}
