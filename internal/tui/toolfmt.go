package tui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

// TodoWrite's plan pins above the composer instead; a block too would repeat it
// on every update. ExitPlanMode's whole argument is the plan, rendered as its
// own transcript block, so a tool block would print the plan twice.
var hiddenTranscriptTools = map[string]bool{"AskUserQuestion": true, "TodoWrite": true, "ExitPlanMode": true}

func hiddenTranscriptTool(name string) bool { return hiddenTranscriptTools[name] }

type ToolHeader = serverapi.ToolHeader

// toolHeaders is process-wide so a live transcript, a resumed one and the
// picker's preview cannot name the same tool differently. The daemon refreshes
// it mid-session, so writes race the render loop's reads.
var toolHeaders atomic.Pointer[map[string]ToolHeader]

// SetToolHeaders installs the headers the daemon serves for the live session.
func SetToolHeaders(h map[string]ToolHeader) { toolHeaders.Store(&h) }

// ToolHeaderFor exposes toolHeaderFor to the non-interactive (-p) output.
func ToolHeaderFor(name string) ToolHeader { return toolHeaderFor(name) }

// toolHeaderFor defaults an unmapped tool to its wire name.
func toolHeaderFor(name string) ToolHeader {
	if m := toolHeaders.Load(); m != nil {
		if h, ok := (*m)[name]; ok {
			return h
		}
	}
	return ToolHeader{Label: name}
}

// askQuestionFromArgs is an AskUserQuestion call's first question; a session saved before the tool took several holds one `question`.
func askQuestionFromArgs(argsJSON string) string {
	var a struct {
		Question  string        `json:"question"`
		Questions []AskQuestion `json:"questions"`
	}
	_ = json.Unmarshal([]byte(argsJSON), &a)
	if a.Question == "" && len(a.Questions) > 0 {
		return a.Questions[0].Question
	}
	return a.Question
}

// planFromArgs recovers the plan body an ExitPlanMode call presented.
func planFromArgs(argsJSON string) string {
	var a struct {
		Plan string `json:"plan"`
	}
	_ = json.Unmarshal([]byte(argsJSON), &a)
	return a.Plan
}

// taskCallFromArgs recovers a Task call's display label the way the tool
// itself does — the description, else the clipped prompt — plus its custom
// agent type.
func taskCallFromArgs(argsJSON string) (description, agentType string) {
	var a struct {
		Description  string `json:"description"`
		Prompt       string `json:"prompt"`
		SubagentType string `json:"subagent_type"`
	}
	_ = json.Unmarshal([]byte(argsJSON), &a)
	if a.Description == "" {
		a.Description = textutil.Clip(a.Prompt, 40)
	}
	return a.Description, a.SubagentType
}

// subagentNoticeHeads open the user-role message the harness writes when a
// child reports back.
var subagentNoticeHeads = map[string]bool{"Background subagent": true, "Message from subagent": true}

// subagentNotice is a background task's delivery as the conversation recorded it, or a stop drawn live.
type subagentNotice struct {
	id, description string
	// body is the report itself, without the closing line addressed to the model.
	body    string
	interim bool
	// stopped is the user's own stop, drawn live as it happens, so a replay draws nothing.
	stopped  bool
	failed   bool
	elapsed  time.Duration
	shell    bool
	exitCode int
	monitor  bool
	end      string
}

// unescapeNoticeField undoes the daemon's bracket escaping, which keeps a label from closing the header.
var unescapeNoticeField = strings.NewReplacer(`\[`, "[", `\]`, "]")

// parseSubagentNotice reads a "[Background subagent <id> (<desc>) completed after 2m59s]"
// header; nil for any other notice, which keeps its full text.
func parseSubagentNotice(text string) *subagentNotice {
	head, body, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if !strings.HasPrefix(head, "[") || !strings.HasSuffix(head, "]") {
		return nil
	}
	head = head[1 : len(head)-1]
	if rest, ok := strings.CutPrefix(head, "Monitor "); ok {
		return parseMonitorNotice(rest, body)
	}
	kind, rest, found := strings.Cut(head, " subagent ")
	shell := false
	if !found || !subagentNoticeHeads[kind+" subagent"] {
		kind, rest, found = strings.Cut(head, " command ")
		if !found || kind != "Background" {
			return nil
		}
		shell = true
	}
	id, rest, found := strings.Cut(rest, " (")
	if !found {
		return nil
	}
	// A spawner-chosen description may hold its own parentheses, so the header's
	// closer is the last one, not the first.
	end := strings.LastIndex(rest, ")")
	if end < 0 {
		return nil
	}
	tail := strings.TrimSpace(rest[end+1:])
	n := &subagentNotice{
		id:          id,
		description: unescapeNoticeField.Replace(rest[:end]),
		interim:     kind == "Message from",
		shell:       shell,
		stopped:     strings.Contains(tail, "was interrupted") || strings.Contains(tail, "was stopped by the user"),
	}
	if shell {
		if n.stopped {
			return n
		}
		code, ok := strings.CutPrefix(tail, "exited with code ")
		exit, err := strconv.Atoi(code)
		if !ok || err != nil {
			return nil
		}
		n.exitCode = exit
		return n
	}
	verb, after, _ := strings.Cut(tail, " after ")
	n.failed = verb == "failed"
	// Older sessions recorded no run time.
	n.elapsed, _ = time.ParseDuration(after)
	// The closing "(pass <id> as task_id …)" line is addressed to the model, and
	// is the whole body when an interrupted child returned no report.
	lines := strings.Split(body, "\n")
	if k := len(lines); k > 0 && strings.HasPrefix(strings.TrimSpace(lines[k-1]), "(pass ") {
		body = strings.Join(lines[:k-1], "\n")
	}
	n.body = strings.TrimSpace(body)
	return n
}

func parseMonitorNotice(head, body string) *subagentNotice {
	id, rest, found := strings.Cut(head, " (")
	end := strings.LastIndex(rest, ")")
	if !found || end < 0 {
		return nil
	}
	n := &subagentNotice{id: id, description: unescapeNoticeField.Replace(rest[:end]), monitor: true}
	if tail := strings.TrimSpace(rest[end+1:]); tail != "event" {
		n.end = tail
		return n
	}
	n.body = strings.TrimSpace(sanitizePanelText(ansi.Strip(body)))
	return n
}

// monitorEventLine is the first line the script printed, past the header the daemon's scanner puts above lines it flagged.
func monitorEventLine(body string) string {
	if head, rest, found := strings.Cut(body, "\n"); found && strings.HasPrefix(head, serverapi.ReportScanHeaderPrefix) {
		body = rest
	}
	return firstNonEmptyLine(body, 100)
}

// firstNonEmptyLine clips a report to its first non-blank line.
func firstNonEmptyLine(text string, max int) string {
	for line := range strings.SplitSeq(text, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return textutil.Clip(s, max)
		}
	}
	return ""
}

// argStyle is how much of an argument a surface can afford to show; a zero clip
// means unclipped.
type argStyle struct {
	valueClip int
	totalClip int
	multiline bool
}

// summarizeToolArgs renders a compact argument summary, omitting large/noisy
// fields like file contents. primary leads, rendered bare; the rest follow as
// key: "value" so nothing is dropped.
func summarizeToolArgs(primary, argsJSON string) string {
	return formatToolArgs(primary, argsJSON, argStyle{valueClip: 50, totalClip: 100})
}

func headerArgs(name, primary, argsJSON string) string {
	var m map[string]any
	if name == "Monitor" && json.Unmarshal([]byte(argsJSON), &m) == nil {
		if v, ok := m[primary]; ok {
			return formatArgBare(primary, v, argStyle{multiline: true})
		}
	}
	return fullToolArgs(primary, argsJSON)
}

// fullToolArgs renders the same summary with nothing clipped, for an expanded block.
func fullToolArgs(primary, argsJSON string) string {
	return formatToolArgs(primary, argsJSON, argStyle{multiline: true})
}

func formatToolArgs(primary, argsJSON string, style argStyle) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &m); err != nil || len(m) == 0 {
		return ""
	}

	seen := make(map[string]bool, len(m))
	var parts []string
	add := func(k string) {
		v, ok := m[k]
		if !ok || seen[k] {
			return
		}
		seen[k] = true
		parts = append(parts, formatArgKV(k, v, style))
	}

	if v, ok := m[primary]; primary != "" && ok {
		seen[primary] = true
		parts = append(parts, formatArgBare(primary, v, style))
	}
	// Salient keys first, in a stable order, then the rest alphabetically.
	for _, k := range []string{"command", "pattern", "path", "file_path", "glob", "url", "query", "output_mode", "question", "header"} {
		add(k)
	}
	var rest []string
	for k := range m {
		switch k {
		case "content", "new_string", "old_string", "edits", "options":
			continue // too large to inline
		}
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		add(k)
	}

	// A multi-line value ends its own row, so a comma-joined tail would dangle
	// off the last line of a command.
	sep := ", "
	if style.multiline && strings.Contains(strings.Join(parts, ""), "\n") {
		sep = "\n"
	}
	joined := strings.Join(parts, sep)
	if style.totalClip <= 0 {
		return joined
	}
	// ansi.Truncate counts display width (escape codes are zero-width) and never
	// splits a sequence, so the OSC 8 hyperlink emitted for url args survives.
	return ansi.Truncate(joined, style.totalClip, "...")
}

func formatArgKV(k string, v any, style argStyle) string {
	vs, ok := v.(string)
	if !ok {
		return fmt.Sprintf("%s: %s", k, nonStringArg(v, style))
	}
	quoted := fmt.Sprintf("%q", clipArg(vs, style))
	if style.multiline {
		quoted = quotePanelValue(clipArg(vs, style))
	}
	return fmt.Sprintf("%s: %s", k, linkedArg(k, vs, quoted))
}

// quotePanelValue quotes a value the way %q would, except for the newlines the
// multiline form is kept for: a value that could close its own quotes would
// otherwise read as further arguments the call never carried.
func quotePanelValue(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i, line := range strings.Split(s, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		q := strconv.Quote(line)
		b.WriteString(q[1 : len(q)-1])
	}
	b.WriteByte('"')
	return b.String()
}

// formatArgBare drops the key and the quotes.
func formatArgBare(k string, v any, style argStyle) string {
	vs, ok := v.(string)
	if !ok {
		return nonStringArg(v, style)
	}
	return linkedArg(k, vs, displayArg(vs, style))
}

// nonStringArg renders a number, bool, array or object unquoted.
func nonStringArg(v any, style argStyle) string {
	return displayArg(fmt.Sprintf("%v", v), style)
}

// displayArg is an argument cut to size and stripped of the control characters
// a model-authored value could move the cursor with.
func displayArg(s string, style argStyle) string {
	if style.multiline {
		return sanitizePanelText(clipArg(s, style))
	}
	return sanitizeLabel(clipArg(s, style))
}

func clipArg(s string, style argStyle) string {
	if style.multiline {
		// A script argument usually ends in a newline, which would otherwise
		// render as a blank row inside the parentheses.
		s = strings.TrimRight(s, "\n")
	} else {
		s = strings.ReplaceAll(s, "\n", " ")
	}
	if style.valueClip <= 0 {
		return s
	}
	return textutil.Clip(s, style.valueClip)
}

// linkedArg targets the full URL: the terminal would otherwise linkify the
// visible text, which ends in a truncation ellipsis and resolves to a broken link.
func linkedArg(k, raw, display string) string {
	if k == "url" && (strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://")) {
		return hyperlink(raw, display)
	}
	return display
}

// hyperlink wraps text in an OSC 8 link so terminals make it clickable.
func hyperlink(uri, text string) string {
	return ansi.SetHyperlink(uri) + text + ansi.ResetHyperlink()
}

// osc8SeqRe matches one OSC 8 sequence and captures its URI; an empty URI is the
// reset that closes a link.
var osc8SeqRe = regexp.MustCompile("\x1b\\]8;[^;]*;([^\x07\x1b]*)(?:\x07|\x1b\\\\)")

// closeRowLinks reopens and closes a hyperlink on every row it spans. Wrapping
// leaves the opening sequence and the reset on different rows, which hands the
// link every row drawn below it — and a capped block can drop the reset
// entirely — while extractLinkSpans needs both on one row to resolve a click.
func closeRowLinks(rows []string) {
	open := ""
	for i, r := range rows {
		if open == "" && !strings.Contains(r, "\x1b]8;") {
			continue
		}
		row := open + r
		for _, m := range osc8SeqRe.FindAllStringSubmatch(r, -1) {
			open = m[0]
			if m[1] == "" {
				open = ""
			}
		}
		if open != "" {
			row += ansi.ResetHyperlink()
		}
		rows[i] = row
	}
}

// agentTypeLabel is the display form of a subagent type. The built-in
// "default" type is the same general-purpose agent an untyped Task spawns, so
// showing it as an agent name ("default(fix tests)") would only add noise.
func agentTypeLabel(t string) string {
	if t == "default" {
		return ""
	}
	return sanitizeLabel(t)
}

// sanitizeLabel makes model-controlled text safe for UI chrome: newlines and
// tabs flatten to spaces, and remaining control/escape characters are stripped
// so the text cannot move the cursor or spoof other rows.
func sanitizeLabel(s string) string {
	return nameHiddenRunes(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f || (0x80 <= r && r <= 0x9f):
			return -1
		}
		return r
	}, s))
}

// sanitizePanelText makes model-controlled multi-line text safe for footer
// panels: newlines survive for wrapping, tabs flatten to spaces, and every
// other control/escape character is stripped so a hostile command cannot move
// the cursor, overwrite rendered rows, or hide its own tail from the user.
func sanitizePanelText(s string) string {
	return nameHiddenRunes(strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case r == '\n':
			return r
		case r < 0x20 || r == 0x7f || (0x80 <= r && r <= 0x9f):
			return -1
		}
		return r
	}, s))
}

// hiddenRunes are bidi controls and invisible characters, which can make a command read as another; the web marks the same ones.
var hiddenRunes = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x00ad, Hi: 0x00ad, Stride: 1},
		{Lo: 0x034f, Hi: 0x034f, Stride: 1},
		{Lo: 0x061c, Hi: 0x061c, Stride: 1},
		{Lo: 0x115f, Hi: 0x1160, Stride: 1},
		{Lo: 0x17b4, Hi: 0x17b5, Stride: 1},
		{Lo: 0x180e, Hi: 0x180e, Stride: 1},
		{Lo: 0x200b, Hi: 0x200b, Stride: 1},
		{Lo: 0x200e, Hi: 0x200f, Stride: 1},
		{Lo: 0x202a, Hi: 0x202e, Stride: 1},
		{Lo: 0x2060, Hi: 0x206f, Stride: 1},
		{Lo: 0x3164, Hi: 0x3164, Stride: 1},
		{Lo: 0xfeff, Hi: 0xfeff, Stride: 1},
		{Lo: 0xffa0, Hi: 0xffa0, Stride: 1},
		{Lo: 0xfff0, Hi: 0xfffc, Stride: 1},
	},
	R32: []unicode.Range32{
		{Lo: 0x1bca0, Hi: 0x1bca3, Stride: 1},
		{Lo: 0x1d173, Hi: 0x1d17a, Stride: 1},
		{Lo: 0xe0000, Hi: 0xe0fff, Stride: 1},
	},
	LatinOffset: 1,
}

func isHiddenRune(r rune) bool { return unicode.Is(hiddenRunes, r) }

// subdivisionFlags are the flags of England, Scotland and Wales: a black flag, its region's tag characters, and a cancel tag.
var subdivisionFlags = func() [][]rune {
	var flags [][]rune
	for _, region := range []string{"gbeng", "gbsct", "gbwls"} {
		flag := []rune{0x1f3f4}
		for _, c := range region {
			flag = append(flag, 0xe0000+c)
		}
		flags = append(flags, append(flag, 0xe007f))
	}
	return flags
}()

// flagLength is how many runes from rs[0] a subdivision flag takes, or 0.
func flagLength(rs []rune) int {
	for _, flag := range subdivisionFlags {
		if len(rs) >= len(flag) && slices.Equal(rs[:len(flag)], flag) {
			return len(flag)
		}
	}
	return 0
}

var ideographs = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x3005, Hi: 0x3007, Stride: 1},
		{Lo: 0x3021, Hi: 0x3029, Stride: 1},
		{Lo: 0x3038, Hi: 0x303b, Stride: 1},
		{Lo: 0x3400, Hi: 0x4dbf, Stride: 1},
		{Lo: 0x4e00, Hi: 0x9fff, Stride: 1},
		{Lo: 0xf900, Hi: 0xfaff, Stride: 1},
	},
	R32: []unicode.Range32{
		{Lo: 0x20000, Hi: 0x3347f, Stride: 1},
	},
}

// ideographicSelectorShows reports whether r is an ideographic variation selector right after an ideograph, which picks its glyph.
func ideographicSelectorShows(r, before rune) bool {
	return r >= 0xe0100 && r <= 0xe01ef && unicode.Is(ideographs, before)
}

// nameHiddenRunes shows each hidden rune as its code point, except a subdivision flag's tags and a glyph's variation selector, as the web does.
func nameHiddenRunes(s string) string {
	if !strings.ContainsFunc(s, isHiddenRune) {
		return s
	}
	rs := []rune(s)
	var b strings.Builder
	before := rune(-1)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if n := flagLength(rs[i:]); n > 0 {
			b.WriteString(string(rs[i : i+n]))
			before = rs[i+n-1]
			i += n - 1
			continue
		}
		if isHiddenRune(r) && !ideographicSelectorShows(r, before) {
			fmt.Fprintf(&b, "‹U+%04X›", r)
			before = -1
			continue
		}
		b.WriteRune(r)
		before = r
	}
	return b.String()
}

// SummarizeToolArgs renders a compact one-line tool-argument summary, for the
// non-interactive (-p) output to match the transcript's tool header.
func SummarizeToolArgs(primary, argsJSON string) string {
	return summarizeToolArgs(primary, argsJSON)
}

// summarizeToolResult condenses a tool result to a single concise line, noting
// how many additional lines were elided.
func summarizeToolResult(result string) string {
	result = strings.TrimRight(result, "\n")
	if strings.TrimSpace(result) == "" {
		return "(no output)"
	}
	lines := strings.Split(result, "\n")
	first := textutil.Clip(strings.TrimSpace(lines[0]), 100)
	if len(lines) > 1 {
		return fmt.Sprintf("%s  (+%d lines)", first, len(lines)-1)
	}
	return first
}

// toolOutputTruncationMarker opens the notice limitToolResult (tool_output.go)
// appends to an oversized result; summaries cut it off before counting.
const toolOutputTruncationMarker = "\n\n... output truncated to "

// plural renders "1 file" / "3 files", with -es for sibilant nouns ("match").
func plural(n int, noun string) string {
	return strconv.Itoa(n) + " " + pluralNoun(n, noun)
}

// pluralNoun is plural's noun half, for styling the count separately.
func pluralNoun(n int, noun string) string {
	if n == 1 {
		return noun
	}
	switch {
	case strings.HasSuffix(noun, "s"), strings.HasSuffix(noun, "x"),
		strings.HasSuffix(noun, "ch"), strings.HasSuffix(noun, "sh"):
		return noun + "es"
	}
	return noun + "s"
}

// ToolSummary condenses a finished tool call to one line, for the
// non-interactive (-p) output to match the collapsed transcript block.
func ToolSummary(name, args, result string, isError bool) string {
	return toolSummary(name, args, result, isError)
}

// toolSummary reads only the recorded name, args, and result — replayed
// history carries nothing else, so a resumed transcript renders like a live one.
func toolSummary(name, args, result string, isError bool) string {
	if feedback, ok := parseRejection(result); ok {
		return summarizeToolResult(rejectionText(name, args, feedback))
	}
	if serverapi.IsUnattendedToolUse(result) {
		return unattendedText
	}
	body, spilled := trimToolOutputNotice(strings.TrimRight(result, "\n"))
	if isError || strings.TrimSpace(body) == "" || isErrorResult(body) || serverapi.IsUserInterruptedTool(body) {
		return summarizeToolResult(result)
	}
	var s string
	switch name {
	case "EditFile", "WriteFile":
		// The result reports bytes and occurrences, not lines.
		if e := editSummary(name, args, plainText); e != "" {
			return e
		}
		return summarizeToolResult(result)
	case "ReadFile":
		s = readFileSummary(body)
	case "Monitor":
		s, _, _ = strings.Cut(body, "\n")
	case "GrepSearch":
		s = grepSearchSummary(args, body)
	case "GlobSearch":
		s = globSearchSummary(body)
	case "Bash":
		s = bashSummary(body)
	case "WebFetch":
		s = webFetchSummary(body)
	default:
		return summarizeToolResult(result)
	}
	if spilled {
		s += " (output truncated)"
	}
	return s
}

func trimToolOutputNotice(body string) (string, bool) {
	if before, _, ok := strings.CutLast(body, toolOutputTruncationMarker); ok {
		return strings.TrimRight(before, "\n"), true
	}
	return body, false
}

// isErrorResult reports whether a recorded result is a failure. History has no
// flag for it, but executeToolCall formats every failure as "Error: …", so the
// text is the record.
func isErrorResult(text string) bool {
	body := strings.TrimSpace(text)
	return strings.HasPrefix(body, "Error:") || isCutOffResult(body)
}

// isCutOffResult recognizes what older sessions recorded for a call that a daemon's stop or a time limit cut off.
func isCutOffResult(body string) bool {
	return !strings.Contains(body, "\n") &&
		(strings.HasPrefix(body, "Tool execution was interrupted because ") || strings.HasSuffix(body, " was cut off before it finished: the turn ran out of time."))
}

// userDeniedPrefix opens a denial recorded before the agent took its current wording.
const userDeniedPrefix = "Error: user denied "

// parseRejection reports whether a result records the user turning the call down, and what they said.
func parseRejection(result string) (feedback string, ok bool) {
	body := strings.TrimSpace(result)
	if feedback, ok := serverapi.ParseRejectedToolUse(body); ok {
		return feedback, true
	}
	rest, ok := strings.CutPrefix(body, userDeniedPrefix)
	if !ok {
		return "", false
	}
	_, feedback, _ = strings.Cut(rest, ": ")
	return feedback, true
}

// unattendedText stands in for the model's account of a call nobody could approve.
const unattendedText = "Denied: this session cannot ask for approval"

// rejectionText is the dim verdict under a declined call, followed by the user's reason.
func rejectionText(name, args, feedback string) string {
	verdict := "Tool use rejected"
	if a, ok := parseEditArgs(args); ok && a.Path != "" {
		switch name {
		case "EditFile":
			verdict = "User rejected update to " + a.Path
		case "WriteFile":
			verdict = "User rejected write to " + a.Path
		}
	}
	if feedback == "" {
		return verdict
	}
	return verdict + ": " + feedback
}

// ripgrepErrorPrefix is how tools_grep.go reports a ripgrep failure — in the
// result text, with a nil error.
const ripgrepErrorPrefix = "ripgrep error (exit "

// resultFailed reports whether a recorded result is a failure. The live path has
// the harness's own flag, but replayed history carries none and the tools below
// report failure in-band with a nil error, so the text is the record for both —
// and a block that summarizes a failure hides the message that is the point.
func resultFailed(name, result string) bool {
	body := strings.TrimSpace(result)
	if _, ok := parseRejection(body); ok {
		return false
	}
	if serverapi.IsUnattendedToolUse(body) {
		return true
	}
	switch name {
	case "Bash":
		// Raw stdout may legitimately open with "Error:", so the exit-code footer
		// is the record. The harness's own "Error: …" for a malformed call never
		// reaches a shell, hence no footer and nothing after the one line.
		if _, _, ok := serverapi.BashExitCode(body); ok {
			return true
		}
		return isErrorResult(body) && !strings.Contains(body, "\n")
	case "WebFetch":
		return webFetchFailed(body)
	case "GrepSearch":
		return strings.HasPrefix(body, ripgrepErrorPrefix) || isErrorResult(body)
	}
	return isErrorResult(body)
}

func webFetchFailed(body string) bool {
	// "Error fetching URL: …" and "Error reading response: …".
	if strings.HasPrefix(body, "Error ") {
		return true
	}
	status := 0
	if _, err := fmt.Sscanf(body, "HTTP %d", &status); err == nil {
		return status >= 400
	}
	return false
}

// trailingNote splits off the "... (…)" footer a tool adds when it caps itself.
func trailingNote(body string) (rest, note string) {
	i := strings.LastIndex(body, "\n")
	if last := body[i+1:]; strings.HasPrefix(last, "... (") {
		return body[:max(i, 0)], last
	}
	return body, ""
}

func readFileSummary(body string) string {
	switch {
	case body == "(empty file)":
		return "Empty file"
	case strings.HasPrefix(body, "Read image "):
		return "Read image"
	}
	lines, note := contentLines(body)
	more := 0
	if note != "" {
		_, _ = fmt.Sscanf(note, "... (truncated, %d more lines)", &more)
	}
	if more > 0 {
		return fmt.Sprintf("Read %s (%d more)", plural(len(lines), "line"), more)
	}
	return "Read " + plural(len(lines), "line")
}

// The paging and totals Grep adds to the end of a result.
var (
	grepFilesHeader = regexp.MustCompile(`^Found (\d+) files?(?: (.*))?$`)
	grepCountFooter = regexp.MustCompile(`\n\nFound (\d+) total occurrences? across (\d+) files?\.(?: with pagination = (.*))?$`)
	grepPaging      = regexp.MustCompile(`\n\n\[Showing results with pagination = ([^\]]*)\]$`)
	// grepBareRow is a content row of a one-file search, which has no path.
	grepBareRow = regexp.MustCompile(`^\d+[:-]`)
)

// grepBinaryNote starts the row that follows a binary file's lines.
const grepBinaryNote = "binary file matches ("

// grepNoMatches reports a result that shows nothing, in Grep's words or, in recorded sessions, the ones it used before.
func grepNoMatches(body string) bool {
	switch body {
	case "No matches found", "No files found", "No matches found.", "No results after applying offset.":
		return true
	}
	return strings.HasPrefix(body, "No entries at this offset")
}

// grepSearchNotes start the notes pw adds after a search's results: a deny rule's, and a search cut off at its deadline.
var grepSearchNotes = []string{"\n(Files these deny rules cover are left out: ", "\n(The search stopped after "}

func grepSearchSummary(argsJSON, body string) string {
	for _, note := range grepSearchNotes {
		body, _, _ = strings.Cut(body, note)
	}
	switch {
	case grepNoMatches(body):
		return "No matches"
	case strings.HasPrefix(body, ripgrepErrorPrefix):
		return summarizeToolResult(body)
	}
	var a struct {
		OutputMode string `json:"output_mode"`
		LineNums   *bool  `json:"n"`
	}
	_ = json.Unmarshal([]byte(argsJSON), &a)

	truncated := false
	switch a.OutputMode {
	case "content":
		if m := grepPaging.FindStringSubmatchIndex(body); m != nil {
			truncated = strings.Contains(body[m[2]:m[3]], "limit:")
			body = body[:m[0]]
			if grepNoMatches(body) {
				return "No matches"
			}
		}
	case "count":
		if m := grepCountFooter.FindStringSubmatchIndex(body); m != nil {
			if grepNoMatches(body[:m[0]]) {
				return "No matches"
			}
			total, _ := strconv.Atoi(body[m[2]:m[3]])
			files, _ := strconv.Atoi(body[m[4]:m[5]])
			s := fmt.Sprintf("Found %s in %s", plural(total, "match"), plural(files, "file"))
			if m[6] >= 0 && strings.Contains(body[m[6]:m[7]], "limit:") {
				s += " (truncated)"
			}
			return s
		}
	default:
		head, _, _ := strings.Cut(body, "\n")
		if m := grepFilesHeader.FindStringSubmatch(head); m != nil {
			n, _ := strconv.Atoi(m[1])
			s := "Found " + plural(n, "file")
			if strings.Contains(m[2], "limit:") {
				s += " (truncated)"
			}
			return s
		}
	}
	lines, note := contentLines(body)
	truncated = truncated || note != ""

	var s string
	switch a.OutputMode {
	case "content":
		lineNums := a.LineNums == nil || *a.LineNums
		files := make(map[string]bool, len(lines))
		matches := 0
		bare := lineNums && len(lines) > 0 && !slices.ContainsFunc(lines, func(l string) bool {
			return l != "--" && !strings.HasPrefix(l, grepBinaryNote) && !grepBareRow.MatchString(l)
		})
		for _, l := range lines {
			if bare {
				if strings.HasPrefix(strings.TrimLeft(l, "0123456789"), ":") {
					matches++
					files[""] = true
				}
				continue
			}
			path, ok := grepMatchPath(l, lineNums)
			if !ok {
				continue
			}
			matches++
			files[path] = true
		}
		s = fmt.Sprintf("Found %s in %s", plural(matches, "match"), plural(len(files), "file"))
	case "count":
		total := 0
		for _, l := range lines {
			n := 0
			// A single-file search printed the bare count with no path prefix.
			if i := strings.LastIndex(l, ":"); i >= 0 {
				l = l[i+1:]
			}
			_, _ = fmt.Sscanf(l, "%d", &n)
			total += n
		}
		s = fmt.Sprintf("Found %s in %s", plural(total, "match"), plural(len(lines), "file"))
	default:
		s = "Found " + plural(len(lines), "file")
	}
	if truncated {
		s += " (truncated)"
	}
	return s
}

// grepMatchPath takes the path off a ripgrep content line, reporting false for
// the rows that are not matches: a context line (`path-line-text`) and the `--`
// separator between context groups. Without line numbers a match is only
// `path:text`, which a context line can imitate, so those are counted.
func grepMatchPath(line string, lineNums bool) (string, bool) {
	if !lineNums {
		path, _, ok := strings.Cut(line, ":")
		return path, ok
	}
	m := grepContentPath.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// grepContentPath takes the path off a `path:line:text` match. The lazy group
// stops at the first line-number boundary, so colons in either part survive.
var grepContentPath = regexp.MustCompile(`^(.+?):\d+:`)

func globSearchSummary(body string) string {
	if body == "No files matched the pattern." {
		return "No files matched"
	}
	lines, note := contentLines(body)
	s := "Found " + plural(len(lines), "file")
	if note != "" {
		s += " (truncated)"
	}
	return s
}

func bashSummary(body string) string {
	if body == "(no output)" {
		return "(no output)"
	}
	out, code, ok := serverapi.BashExitCode(body)
	switch {
	case !ok:
		return summarizeToolResult(body)
	case out == "":
		return fmt.Sprintf("Exit %d", code)
	}
	return fmt.Sprintf("Exit %d · %s", code, plural(len(strings.Split(out, "\n")), "line"))
}

func webFetchSummary(body string) string {
	status := 0
	if _, err := fmt.Sscanf(body, "HTTP %d", &status); err != nil || status == 0 {
		return summarizeToolResult(body)
	}
	head, rest, ok := strings.Cut(body, "\n\n")
	if !ok {
		// The failure form is "HTTP 404: not found" with no body to count.
		return textutil.Clip(head, 100)
	}
	return fmt.Sprintf("HTTP %d · %s", status, plural(len(strings.Split(rest, "\n")), "line"))
}

func contentLines(body string) ([]string, string) {
	rest, note := trailingNote(body)
	if rest == "" {
		return nil, note
	}
	return strings.Split(rest, "\n"), note
}

type rollupCategory struct {
	matches func(name string) bool
	verb    string
	active  string
	noun    string
}

// toolRollupCategories order a rollup line's clauses; MCP calls take one clause
// per server. The final entry matches anything, so lookup always succeeds.
var toolRollupCategories = []rollupCategory{
	// Grep and Glob share a clause: both take a pattern, and there is no
	// directory-listing tool to justify a second search-shaped category.
	{func(n string) bool { return n == "GrepSearch" || n == "GlobSearch" }, "searched for", "searching for", "pattern"},
	{func(n string) bool { return n == "ReadFile" }, "read", "reading", "file"},
	{func(n string) bool { return n == "ReadVideo" }, "watched", "watching", "video"},
	{func(n string) bool { return n == "Bash" }, "ran", "running", "shell command"},
	{func(n string) bool { return n == "WebFetch" }, "fetched", "fetching", "URL"},
	{func(n string) bool { return n == "Skill" }, "loaded", "loading", "skill"},
	{func(n string) bool { return n == "SendMessage" }, "sent", "sending", "message"},
	{func(n string) bool { return strings.HasPrefix(n, "mcp__") }, "called", "calling", "time"},
	{func(string) bool { return true }, "ran", "running", "tool"},
}

// rollupSentence renders "Searched for 7 patterns, called linear 2 times", or "Searching for 7 patterns, calling linear 2 times…" while running.
func rollupSentence(names []string, running bool) string {
	type clause struct {
		category int
		server   string
	}
	var clauses []clause
	counts := map[clause]int{}
	for _, name := range names {
		c := clause{category: slices.IndexFunc(toolRollupCategories, func(cat rollupCategory) bool { return cat.matches(name) })}
		if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
			// Server names cannot contain "__", so the first one ends the server.
			c.server, _, _ = strings.Cut(rest, "__")
		}
		if counts[c] == 0 {
			clauses = append(clauses, c)
		}
		counts[c]++
	}
	if len(clauses) == 0 {
		return ""
	}
	slices.SortStableFunc(clauses, func(a, b clause) int { return a.category - b.category })
	parts := make([]string, len(clauses))
	for i, c := range clauses {
		cat := toolRollupCategories[c.category]
		verb := cat.verb
		if running {
			verb = cat.active
		}
		object := ""
		if c.server != "" {
			object = c.server + " "
		}
		parts[i] = verb + " " + object + plural(counts[c], cat.noun)
	}
	s := strings.Join(parts, ", ")
	if running {
		s += "…"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

var agentColorCodes = map[string]string{
	"red": "9", "blue": "12", "green": "10", "yellow": "11",
	"purple": "13", "orange": "208", "pink": "213", "cyan": "14",
}

// agentColorStyle maps an agent definition's color name to a foreground style;
// unknown or empty names report false and use the default styling.
func agentColorStyle(name string) (lipgloss.Style, bool) {
	code, ok := agentColorCodes[name]
	if !ok {
		return lipgloss.Style{}, false
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(code)), true
}
