package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

type fakeTab struct {
	name     string
	lines    int
	hintText string // "esc close" when empty
	result   surfaceResult
	got      []tea.Msg
	rows     []int // the body rows its clicks landed on
}

func (f *fakeTab) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	f.got = append(f.got, msg)
	return f.result, nil
}

func (f *fakeTab) body(int, int) string { return strings.Repeat(f.name+" line\n", f.lines) }
func (f *fakeTab) title() string        { return f.name }
func (f *fakeTab) hint() string         { return cmp.Or(f.hintText, "esc close") }

func (f *fakeTab) mouse(_ tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	f.rows = append(f.rows, row)
	return surfaceResult{}, nil, true
}

func fakePanel(names ...string) (*tabbedPanel, []*fakeTab) {
	p := &tabbedPanel{name: "panel"}
	tabs := make([]*fakeTab, len(names))
	for i, name := range names {
		tabs[i] = &fakeTab{name: name, lines: 1}
		p.tabs = append(p.tabs, tabs[i])
	}
	p.view(80, 20)
	return p, tabs
}

func shown(t *fakeTab) int {
	return len(slices.DeleteFunc(slices.Clone(t.got), func(msg tea.Msg) bool { return msg != tea.Msg(tabShownMsg{}) }))
}

func TestPanelTabAndShiftTabSwitchTabsAndWrap(t *testing.T) {
	p, tabs := fakePanel("One", "Two", "Three")
	for _, step := range []struct {
		key  tea.KeyPressMsg
		want int
	}{
		{tea.KeyPressMsg{Code: tea.KeyTab}, 1},
		{tea.KeyPressMsg{Code: tea.KeyTab}, 2},
		{tea.KeyPressMsg{Code: tea.KeyTab}, 0},
		{tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, 2},
	} {
		if p.update(step.key); p.active != step.want {
			t.Fatalf("%s: shows tab %d, want %d", step.key, p.active, step.want)
		}
	}
	// Each switch told the tab it showed and the one it replaced it was hidden, and no tab took a switch key.
	for i, want := range []struct{ shown, hidden int }{{1, 2}, {1, 1}, {2, 1}} {
		hidden := len(slices.DeleteFunc(slices.Clone(tabs[i].got), func(msg tea.Msg) bool { return msg != tea.Msg(tabHiddenMsg{}) }))
		if got := shown(tabs[i]); got != want.shown || hidden != want.hidden || len(tabs[i].got) != want.shown+want.hidden {
			t.Errorf("%s was shown %d times, hidden %d and got %d messages, want %+v", tabs[i].name, got, hidden, len(tabs[i].got), want)
		}
	}
}

func TestPanelOtherKeysReachOnlyTheShownTab(t *testing.T) {
	p, tabs := fakePanel("One", "Two")
	p.update(tea.KeyPressMsg{Code: tea.KeyTab})
	tabs[1].got = nil
	keys := []tea.KeyPressMsg{{Code: tea.KeyEscape}, {Code: tea.KeyLeft}, {Code: tea.KeyRight}, {Code: 'x', Text: "x"}}
	for _, k := range keys {
		p.update(k)
	}
	keysElsewhere := slices.ContainsFunc(tabs[0].got, func(m tea.Msg) bool { _, ok := m.(tea.KeyPressMsg); return ok })
	if len(tabs[1].got) != len(keys) || keysElsewhere {
		t.Errorf("the shown tab got %v and the other %v, want every key on the shown one", tabs[1].got, tabs[0].got)
	}
}

func TestPanelPassesTheTabsResultThrough(t *testing.T) {
	p, tabs := fakePanel("One")
	tabs[0].result = surfaceResult{push: &fakeSurface{name: "picker"}}
	if got, _ := p.update(tea.KeyPressMsg{Code: tea.KeyEnter}); got != tabs[0].result {
		t.Errorf("result %+v, want the tab's %+v", got, tabs[0].result)
	}
}

func TestPanelMessagesReachEveryTabButOnlyTheShownOneActs(t *testing.T) {
	p, tabs := fakePanel("One", "Two")
	tabs[1].result = surfaceResult{close: true}
	res, _ := p.update(asyncTickMsg{})
	if res.close {
		t.Error("a tab not shown closed the panel")
	}
	for _, tab := range tabs {
		if len(tab.got) != 1 {
			t.Errorf("%s got %v, want the message", tab.name, tab.got)
		}
	}
}

func TestPanelIsAsTallAsItsTallestTab(t *testing.T) {
	p, tabs := fakePanel("Short", "Long")
	tabs[1].lines = 5
	short := p.view(80, 20)
	p.update(tea.KeyPressMsg{Code: tea.KeyTab})
	if long := p.view(80, 20); strings.Count(long, "\n") != strings.Count(short, "\n") {
		t.Errorf("the tabs drew %d and %d rows, want one height:\n%s\n---\n%s", strings.Count(short, "\n")+1, strings.Count(long, "\n")+1, short, long)
	}
	if tall := p.view(80, 40); strings.Count(tall, "\n") != strings.Count(short, "\n") {
		t.Errorf("a taller terminal drew %d rows, want the %d its tallest tab needs:\n%s", strings.Count(tall, "\n")+1, strings.Count(short, "\n")+1, tall)
	}
}

// A hint wider than the panel wraps, and every tab's hint takes the tallest one's rows, so switching keeps one height.
func TestPanelWrapsItsHintAndKeepsOneHeight(t *testing.T) {
	p, tabs := fakePanel("One", "Two")
	tabs[1].hintText = "↑/↓ scroll · ctrl+r refresh · esc close"
	heights := make([]int, len(tabs))
	for i := range tabs {
		p.show(i)
		view := p.view(16, 20)
		for line := range strings.SplitSeq(view, "\n") {
			if w := ansi.StringWidth(line); w > 16 {
				t.Errorf("tab %d: line %q is %d wide, want at most 16", i, ansi.Strip(line), w)
			}
		}
		heights[i] = strings.Count(view, "\n")
	}
	if !strings.Contains(ansi.Strip(p.view(16, 20)), "ctrl+r refresh ·\nesc close") {
		t.Errorf("the hint did not wrap whole:\n%s", ansi.Strip(p.view(16, 20)))
	}
	if heights[0] != heights[1] {
		t.Errorf("the tabs are %v rows tall, want one height", heights)
	}
}

func TestPanelClicksSwitchTabsOnTheStripAndReachTheTabBelowIt(t *testing.T) {
	p, tabs := fakePanel("One", "Two")
	strip := ansi.Strip(strings.Split(p.view(80, 20), "\n")[1])
	col := strings.Index(strip, "Two")
	if _, _, took := p.mouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: col}, 1); !took || p.active != 1 {
		t.Fatalf("a click on Two's label: taken %v, shows tab %d; want Two shown", took, p.active)
	}
	p.mouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: 0}, 3+4)
	if !slices.Equal(tabs[1].rows, []int{4}) {
		t.Errorf("a click on the body's fifth row reached Two at rows %v, want [4]", tabs[1].rows)
	}
}

func TestTabStripWrapsWholeLabels(t *testing.T) {
	var strip tabStrip
	rows := strip.draw("", []string{"Settings", "Status", "Usage"}, 0, 26)
	plain := make([]string, len(rows))
	for i, row := range rows {
		plain[i] = ansi.Strip(row)
		if w := ansi.StringWidth(row); w > 26 {
			t.Errorf("strip row %d is %d wide, want at most 26: %q", i, w, plain[i])
		}
	}
	want := []string{" Settings   Status ", " Usage     tab/⇧tab switch"}
	if !slices.Equal(plain, want) {
		t.Errorf("strip = %q, want %q", plain, want)
	}
}

type commandFunc func(name string) (string, error)

func (f commandFunc) HandleSlashCommand(_ context.Context, name, _ string) (string, error) {
	return f(name)
}

func answering(answers map[string]string) commandFunc {
	return func(name string) (string, error) { return answers[name], nil }
}

// land runs a tab's work and hands it every answer, as the host's broadcast does.
func land(tab *commandTab, cmd tea.Cmd) {
	for _, msg := range collectCmdMsgs(cmd) {
		tab.update(msg)
	}
}

func TestCommandTabAsksWhenFirstShownAndAgainOnCtrlR(t *testing.T) {
	var asked []string
	viewed := commandFunc(func(name string) (string, error) {
		asked = append(asked, name)
		return "the " + name + " answer", nil
	})
	root := answering(map[string]string{"usage": "the root's usage"})
	tab := newCommandTab(t.Context(), "Usage", tabCommand{svc: viewed, name: "cost"}, tabCommand{svc: root, name: "usage"})
	_, cmd := tab.update(tabShownMsg{})
	if body := ansi.Strip(tab.body(80, 10)); !strings.Contains(body, "Loading") {
		t.Errorf("before the answers land the tab should say it's loading:\n%s", body)
	}
	land(tab, cmd)
	if body := ansi.Strip(tab.body(80, 10)); body != "the cost answer\n\nthe root's usage" {
		t.Errorf("body = %q, want each answer in order, a blank line between", body)
	}
	_, cmd = tab.update(tabShownMsg{})
	land(tab, cmd)
	if !slices.Equal(asked, []string{"cost"}) {
		t.Errorf("showing the tab again asked %v, want the first answer kept", asked)
	}
	_, cmd = tab.update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	land(tab, cmd)
	if !slices.Equal(asked, []string{"cost", "cost"}) {
		t.Errorf("ctrl+r asked %v, want /cost asked again", asked)
	}
}

type argsFunc func(name, args string) (string, error)

func (f argsFunc) HandleSlashCommand(_ context.Context, name, args string) (string, error) {
	return f(name, args)
}

// /usage answers from the daemon's cache when the tab shows, and ctrl+r has it read again.
func TestCommandTabSendsRefreshArgsOnCtrlR(t *testing.T) {
	var asked []string
	root := argsFunc(func(name, args string) (string, error) {
		asked = append(asked, strings.TrimSpace(name+" "+args))
		return "usage", nil
	})
	tab := newCommandTab(t.Context(), "Usage", tabCommand{svc: root, name: "usage", refresh: "refresh"})
	_, cmd := tab.update(tabShownMsg{})
	land(tab, cmd)
	_, cmd = tab.update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	land(tab, cmd)
	if !slices.Equal(asked, []string{"usage", "usage refresh"}) {
		t.Errorf("asked %v, want the cached answer first and a refresh on ctrl+r", asked)
	}
}

type notedAnswer serverapi.CommandResponse

func (n notedAnswer) HandleSlashCommand(context.Context, string, string) (string, error) {
	return serverapi.CommandResponse(n).Text(), nil
}

func (n notedAnswer) SlashCommandAnswer(context.Context, string, string) (serverapi.CommandResponse, error) {
	return serverapi.CommandResponse(n), nil
}

func TestCommandTabMutesTheAnswersNoteAndOffersCtrlR(t *testing.T) {
	answer := notedAnswer{Output: "Claude Code account: work", Note: "Limits aren't in yet"}
	tab := newCommandTab(t.Context(), "Usage", tabCommand{svc: answer, name: "usage"})
	_, cmd := tab.update(tabShownMsg{})
	land(tab, cmd)
	want := "Claude Code account: work\n\n" + dimStyle.Render("Limits aren't in yet; ctrl+r to try again")
	if body := tab.body(200, 10); body != want {
		t.Errorf("body = %q, want the note muted with the terminal's retry key, not an error", body)
	}
}

// A change made in another tab, such as a new model on Settings, may change the answers, so they are asked for again.
func TestCommandTabAsksAgainAfterAnotherTabTookInput(t *testing.T) {
	var asked int
	viewed := commandFunc(func(string) (string, error) { asked++; return "the status", nil })
	status := newCommandTab(t.Context(), "Status", tabCommand{svc: viewed, name: "status"})
	p := &tabbedPanel{tabs: []tab{status, &fakeTab{name: "Other"}}}
	switchTo := func(k tea.KeyPressMsg) {
		_, cmd := p.update(k)
		land(status, cmd)
	}
	switchTo(tea.KeyPressMsg{Code: tea.KeyTab})
	switchTo(tea.KeyPressMsg{Code: tea.KeyTab})
	land(status, p.show(0))
	if asked != 1 {
		t.Fatalf("switching back and forth asked %d times, want the first answer kept", asked)
	}
	switchTo(tea.KeyPressMsg{Code: tea.KeyTab})
	p.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	switchTo(tea.KeyPressMsg{Code: tea.KeyTab})
	if asked != 2 {
		t.Errorf("after enter on the other tab, showing Status asked %d times in all, want it asked again", asked)
	}
}

func TestCommandTabDropsAnswersItIsNotWaitingFor(t *testing.T) {
	answer := "old"
	viewed := commandFunc(func(string) (string, error) { return answer, nil })
	tab := newCommandTab(t.Context(), "Status", tabCommand{svc: viewed, name: "status"})
	_, stale := tab.update(tabShownMsg{})
	staleMsgs := collectCmdMsgs(stale)
	answer = "new"
	_, refresh := tab.update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	land(tab, refresh)
	for _, msg := range staleMsgs {
		tab.update(msg)
	}
	other := newCommandTab(t.Context(), "Usage")
	tab.update(commandTabMsg{from: other, gen: tab.gen, answer: serverapi.CommandResponse{Output: "another tab's"}})
	if body := ansi.Strip(tab.body(80, 10)); body != "new" {
		t.Errorf("body = %q, want the refresh's answer over the stale run's and another tab's", body)
	}
}

// untilCanceled answers only once its request is canceled.
type untilCanceled struct{}

func (untilCanceled) HandleSlashCommand(ctx context.Context, _, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestCommandTabCancelsItsRunWhenThePanelClosesOrItRefreshes(t *testing.T) {
	for name, stop := range map[string]func(*tabbedPanel){
		"close":   func(p *tabbedPanel) { p.closed() },
		"refresh": func(p *tabbedPanel) { p.update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl}) },
	} {
		t.Run(name, func(t *testing.T) {
			usage := newCommandTab(t.Context(), "Usage", tabCommand{svc: untilCanceled{}, name: "usage"})
			p := &tabbedPanel{tabs: []tab{usage}}
			cmd := p.show(0)
			stop(p)
			answers := 0
			for _, msg := range collectCmdMsgs(cmd) {
				if answer, ok := msg.(commandTabMsg); ok {
					answers++
					if !errors.Is(answer.err, context.Canceled) {
						t.Errorf("the first run answered %v, want it canceled", answer.err)
					}
				}
			}
			if answers != 1 {
				t.Errorf("the first run gave %d answers, want 1", answers)
			}
		})
	}
}

func TestCommandTabStripsEscapeSequencesFromAnswers(t *testing.T) {
	tab := newCommandTab(t.Context(), "Usage", tabCommand{svc: answering(map[string]string{"usage": "\x1b[2J5-hour limit\r"}), name: "usage"})
	_, cmd := tab.update(tabShownMsg{})
	land(tab, cmd)
	if body := tab.body(80, 10); body != "[2J5-hour limit" {
		t.Errorf("body = %q, want the escape and carriage return gone", body)
	}
}

func TestCommandTabDrawsAFailedCommandAsAnError(t *testing.T) {
	failing := commandFunc(func(string) (string, error) { return "", errors.New("daemon unreachable") })
	tab := newCommandTab(t.Context(), "Status", tabCommand{svc: failing, name: "status"})
	_, cmd := tab.update(tabShownMsg{})
	land(tab, cmd)
	if body := tab.body(80, 10); body != errorStyle.Render("Error: daemon unreachable") {
		t.Errorf("body = %q, want the error in the error style", body)
	}
}

func TestCommandTabScrollsAndOtherwisePagesTheTranscript(t *testing.T) {
	long := strings.TrimSuffix(strings.Repeat("line\n", 20), "\n")
	tab := newCommandTab(t.Context(), "Status", tabCommand{svc: answering(map[string]string{"status": long}), name: "status"})
	_, cmd := tab.update(tabShownMsg{})
	land(tab, cmd)
	tab.body(80, 5)
	if res, _ := tab.update(tea.KeyPressMsg{Code: tea.KeyPgDown}); res.page != "" || tab.scroll.offset == 0 {
		t.Errorf("pgdown over a long answer: page %q, offset %d; want the tab scrolled", res.page, tab.scroll.offset)
	}
	short := newCommandTab(t.Context(), "Status", tabCommand{svc: answering(map[string]string{"status": "one line"}), name: "status"})
	_, cmd = short.update(tabShownMsg{})
	land(short, cmd)
	short.body(80, 5)
	if res, _ := short.update(tea.KeyPressMsg{Code: tea.KeyPgUp}); res.page != "pgup" {
		t.Errorf("pgup with nothing to scroll: page %q, want the transcript paged", res.page)
	}
}

// The host counts a click's column and row from the panel's own view, past its rule and margin.
func TestFSClickOnATabLabelShowsThatTab(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}}), 80, 24)
	m.composer.textarea.SetValue("/status")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAll(u.(FSModel), cmd)
	var x, y int
	for row, line := range strings.Split(ansi.Strip(m.View().Content), "\n") {
		if before, _, found := strings.Cut(line, "Usage"); found && strings.Contains(line, "tab/⇧tab") {
			// The label's last cell, past "Usage", which a click counted from the screen's edge would miss.
			x, y = ansi.StringWidth(before)+len("Usage"), row
		}
	}
	if y == 0 {
		t.Fatal("the tab strip is not on screen")
	}
	u, cmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: x, Y: y})
	m = landAll(u.(FSModel), cmd)
	if p := requireSurface[*settingsSurface](t, m); p.active != settingsUsage {
		t.Errorf("a click on Usage's label shows tab %d, want Usage", p.active)
	}
}

// requireOnScreen fails when the open surface, as the host frames it, runs past the screen's edge, or when any of want is off the screen; the screen itself cuts lines at its edge, so it can't show the first.
func requireOnScreen(t *testing.T, m FSModel, want ...string) {
	t.Helper()
	for i, line := range strings.Split(framedView(m.host.owner(), m.width, m.host.budget(m.height)), "\n") {
		if w := ansi.StringWidth(line); w > m.width {
			t.Errorf("%d columns: line %d is %d wide: %q", m.width, i, w, ansi.Strip(line))
		}
	}
	screen := ansi.Strip(m.View().Content)
	for _, w := range want {
		if !strings.Contains(screen, w) {
			t.Errorf("%d columns: %q is off the screen:\n%s", m.width, w, screen)
		}
	}
}

type refreshingAnswers struct {
	asked      []string
	refreshing []bool
	uncached   bool
}

func (r *refreshingAnswers) HandleSlashCommand(ctx context.Context, name, args string) (string, error) {
	out, err := r.SlashCommandAnswer(ctx, name, args)
	return out.Text(), err
}

func (r *refreshingAnswers) SlashCommandAnswer(_ context.Context, name, args string) (serverapi.CommandResponse, error) {
	n := len(r.asked)
	r.asked = append(r.asked, strings.TrimSpace(name+" "+args))
	refreshing := n < len(r.refreshing) && r.refreshing[n]
	return serverapi.CommandResponse{Output: fmt.Sprintf("usage %d", n), Refreshing: refreshing, Cached: !r.uncached}, nil
}

// The daemon answers /usage from its cache and reads again in the background, so the tab asks again while it shows.
func TestCommandTabPollsWhileShownAndSoonerWhileRefreshing(t *testing.T) {
	answers := &refreshingAnswers{refreshing: []bool{true, false}}
	tab := newCommandTab(t.Context(), "Usage", tabCommand{svc: answers, name: "usage", refresh: "refresh"})
	tab.poll = time.Hour
	var waits []time.Duration
	tab.tick = func(d time.Duration, fn func(time.Time) tea.Msg) tea.Cmd {
		waits = append(waits, d)
		return func() tea.Msg { return fn(time.Time{}) }
	}
	step := func(cmd tea.Cmd) tea.Cmd {
		var next []tea.Cmd
		for _, msg := range collectCmdMsgs(cmd) {
			_, c := tab.update(msg)
			next = append(next, c)
		}
		return tea.Batch(next...)
	}
	_, cmd := tab.update(tabShownMsg{})
	poll := step(cmd)
	if !slices.Equal(waits, []time.Duration{commandTabRefreshingPoll}) {
		t.Fatalf("waits = %v, want an answer still refreshing asked for again soon", waits)
	}
	var polled tea.Msg
	for _, msg := range collectCmdMsgs(poll) {
		if _, ok := msg.(commandTabPollMsg); ok {
			polled = msg
		}
	}
	require.NotNil(t, polled)
	_, cmd = tab.update(polled)
	if body := ansi.Strip(tab.body(80, 10)); body != "usage 0" {
		t.Errorf("a poll should keep the last answer in view, not a spinner: %q", body)
	}
	stale := step(cmd)
	if body := ansi.Strip(tab.body(80, 10)); body != "usage 1" {
		t.Errorf("body = %q, want the polled answer", body)
	}
	if !slices.Equal(answers.asked, []string{"usage", "usage"}) {
		t.Errorf("asked %v, want the cached answer again, not a forced refresh", answers.asked)
	}
	if !slices.Equal(waits, []time.Duration{commandTabRefreshingPoll, time.Hour}) {
		t.Errorf("waits = %v, want a settled answer to wait the full interval", waits)
	}

	tab.update(tabHiddenMsg{})
	for _, msg := range collectCmdMsgs(stale) {
		if _, cmd := tab.update(msg); cmd != nil {
			t.Error("a hidden tab asked again")
		}
	}
	require.Len(t, answers.asked, 2)
	_, cmd = tab.update(tabShownMsg{})
	if cmd == nil || len(waits) != 3 {
		t.Errorf("showing the tab again should resume polling: waits=%v", waits)
	}

	tab.update(tabHiddenMsg{})
	tab.answered = tab.answered.Add(-tab.poll)
	_, cmd = tab.update(tabShownMsg{})
	step(cmd)
	if len(answers.asked) != 3 || len(waits) != 4 || ansi.Strip(tab.body(80, 10)) != "usage 2" {
		t.Errorf("a tab hidden past its interval should ask quietly as it shows again: asked=%v waits=%v", answers.asked, waits)
	}
}

func pollTicks(t *testing.T, tab *commandTab) (waits *[]time.Duration) {
	t.Helper()
	waits = new([]time.Duration)
	tab.tick = func(d time.Duration, fn func(time.Time) tea.Msg) tea.Cmd {
		*waits = append(*waits, d)
		return func() tea.Msg { return fn(time.Time{}) }
	}
	return waits
}

// settlePoll runs cmd's messages through tab until nothing is left but the next poll tick, which it returns.
func settlePoll(tab *commandTab, cmd tea.Cmd) (poll tea.Msg) {
	for cmd != nil {
		var next []tea.Cmd
		for _, msg := range collectCmdMsgs(cmd) {
			if p, ok := msg.(commandTabPollMsg); ok {
				poll = p
				continue
			}
			_, c := tab.update(msg)
			next = append(next, c)
		}
		cmd = tea.Batch(next...)
		if len(next) == 0 {
			break
		}
	}
	return poll
}

func TestCommandTabDoesNotPollAnAnswerNoCacheKeeps(t *testing.T) {
	answers := &refreshingAnswers{uncached: true}
	tab := newCommandTab(t.Context(), "Usage", tabCommand{svc: answers, name: "usage"})
	tab.poll = time.Hour
	waits := pollTicks(t, tab)
	_, cmd := tab.update(tabShownMsg{})
	require.Nil(t, settlePoll(tab, cmd))
	require.Empty(t, *waits, "a provider's usage the daemon doesn't cache is asked once")
	require.Len(t, answers.asked, 1)
}

func TestCommandTabSpacesOutPollsWhileTheAnswerKeepsRefreshing(t *testing.T) {
	answers := &refreshingAnswers{refreshing: []bool{true, true, true, true, true, false}}
	tab := newCommandTab(t.Context(), "Usage", tabCommand{svc: answers, name: "usage"})
	tab.poll = time.Hour
	waits := pollTicks(t, tab)
	_, cmd := tab.update(tabShownMsg{})
	for poll := settlePoll(tab, cmd); poll != nil && len(answers.asked) < 6; poll = settlePoll(tab, cmd) {
		_, cmd = tab.update(poll)
	}
	require.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second, time.Hour}, *waits)
}

func TestCommandTabWaitsWhileAnotherSurfaceCoversThePanel(t *testing.T) {
	answers := &refreshingAnswers{refreshing: []bool{true}}
	usage := newCommandTab(t.Context(), "Usage", tabCommand{svc: answers, name: "usage"})
	usage.poll = time.Hour
	waits := pollTicks(t, usage)
	panel := &tabbedPanel{name: "settings", tabs: []tab{usage}}
	other := &tabbedPanel{name: "model", tabs: []tab{newCommandTab(t.Context(), "Other")}}
	tab := usage
	_, cmd := tab.update(tabShownMsg{})
	poll := settlePoll(tab, cmd).(commandTabPollMsg)

	var host surfaceHost
	host.open(panel)
	require.True(t, showsCommandTab(host.owner(), poll.tab))
	host.open(other)
	require.False(t, showsCommandTab(host.owner(), poll.tab), "a surface over the panel covers the tab")

	poll.covered = true
	_, cmd = tab.update(poll)
	require.Len(t, answers.asked, 1, "a covered tab does not ask")
	next := settlePoll(tab, cmd).(commandTabPollMsg)
	require.Equal(t, []time.Duration{time.Second, time.Second}, *waits, "it waits again as long as it last did")
	_, cmd = tab.update(next)
	settlePoll(tab, cmd)
	require.Len(t, answers.asked, 2, "uncovered, the next tick asks")
}
