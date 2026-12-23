package tui

import (
	"hash/fnv"
	"slices"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

var turnVerbs = [...]string{"Baked", "Brewed", "Churned", "Cogitated", "Cooked", "Crunched", "Sautéed", "Worked"}

// turnEndItem is the dim line a main-conversation turn ends with.
type turnEndItem struct {
	verb     string
	duration time.Duration
	done     string
	// pending counts the background agents the turn left running; the line waits on them only while they still are.
	pending int
	waiting bool
	// shells counts the background commands running when the line was drawn.
	shells, monitors int
}

func newTurnEndItem(te serverapi.TurnEnd, now time.Time) *turnEndItem {
	// Keyed on when the turn ended, so a rebuilt line keeps its verb.
	h := fnv.New32a()
	h.Write([]byte(te.EndedAt.UTC().Format(time.RFC3339Nano)))
	return &turnEndItem{
		verb:     turnVerbs[h.Sum32()%uint32(len(turnVerbs))],
		duration: time.Duration(te.DurationMs) * time.Millisecond,
		done:     doneAt(te.EndedAt.In(now.Location()), now),
		pending:  te.PendingAgents,
	}
}

func liveTurnEndItem(te serverapi.TurnEnd, shells, monitors int) *turnEndItem {
	t := newTurnEndItem(te, time.Now())
	t.waiting = t.pending > 0
	t.shells, t.monitors = shells, monitors
	return t
}

// waitOnBackgroundAgents shows the rebuilt lines of the wait still under way as waiting again; a line with nothing pending ended every earlier wait.
func waitOnBackgroundAgents(items []transcriptItem) {
	for _, it := range slices.Backward(items) {
		t, ok := it.(*turnEndItem)
		if !ok {
			continue
		}
		if t.pending == 0 {
			return
		}
		t.waiting = true
	}
}

// noteRunningShells puts the background commands running now on the last rebuilt line, the way a live line notes those running when it's drawn.
func noteRunningShells(items []transcriptItem, shells, monitors int) {
	for _, it := range slices.Backward(items) {
		if t, ok := it.(*turnEndItem); ok {
			t.shells, t.monitors = shells, monitors
			return
		}
	}
}

func (t *turnEndItem) render(width int) []string {
	text := t.verb + " for " + textutil.FormatDuration(t.duration) + " · done " + t.done
	if t.shells > 0 {
		text += " · " + backgroundTasks(t.shells, t.monitors) + " still running"
	}
	if t.waiting {
		text = "Waiting for " + plural(t.pending, "background agent") + " to finish"
	}
	return styledLines(dimStyle, "", ansi.Wrap("✻ "+text, max(width, 1), ""))
}

// doneAt is the time of day for today, with the weekday within a week and the date before that.
func doneAt(at, now time.Time) string {
	day := func(t time.Time) time.Time {
		y, m, d := t.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	switch days := day(now).Sub(day(at)) / (24 * time.Hour); {
	case days == 0:
		return at.Format("3:04 PM")
	case days > 0 && days < 7:
		return at.Format("Monday 3:04 PM")
	}
	return at.Format("Monday, Jan 2, 3:04 PM")
}
