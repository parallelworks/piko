// Package prdetect identifies pull and merge requests opened by Bash commands.
package prdetect

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	"mvdan.cc/sh/v3/syntax"
)

// existingPullRequestHead reads gh's refusal to open a second pull request for a branch, which it follows with the
// URL of the one the branch has.
var existingPullRequestHead = regexp.MustCompile(`^a pull request for branch ("(?:[^"\\]|\\.)*") into branch "(?:[^"\\]|\\.)*" already exists:$`)

// Opened returns the URLs printed by successful `gh pr create`, `glab mr create` or pushes with GitLab's merge_request.create option. When the command fails, it leaves out those it can't tell from a URL an earlier step printed.
// It consults ownBranch only when gh reports an existing PR, which it includes if the branch is the session's own.
func Opened(command, output string, ownBranch func() string) []string {
	forges, pushes := pullRequestCreates(command)
	if len(forges) == 0 && !pushes {
		return nil
	}
	var own []string
	if slices.Contains(forges, serverapi.ForgeGitHub) {
		own = ownExistingPullRequests(output, ownBranch)
	}
	// The step that failed can be a later one than the create, as gh pr checks fails while checks are pending.
	if _, _, failed := serverapi.BashExitCode(output); failed {
		if len(forges) > 0 && earlierStepMayPrintURL(command) {
			return own
		}
		pushes = pushes && !strings.Contains(output, "error: failed to push some refs")
	}
	// gh prints a created PR on stdout, even if it then fails to add a reviewer or label; the URL on stderr is the PR a failed create found, which may be another session's.
	stdout, _, _ := strings.Cut("\n"+output, "\nSTDERR:\n")
	// gh and glab print each new PR on a line of its own and last, so a forge's n creates take its last n URLs. n counts the creates the command names, not those that run: one an || or if skips lets an earlier step's URL in, and a loop over items known only when it runs links only the last PR.
	left := make(map[string]int)
	for _, forge := range forges {
		left[forge]++
	}
	lines := slices.Collect(strings.Lines(stdout))
	labeled, captured := labeledGitHubCreates(command, lines, left[serverapi.ForgeGitHub])
	left[serverapi.ForgeGitHub] -= captured
	var urls []string
	for i, line := range slices.Backward(lines) {
		if url := labeled[i]; url != "" {
			urls = append(urls, url)
			continue
		}
		line = strings.TrimSpace(line)
		if ref, ok := serverapi.ParsePullRequestURL(line); ok && left[ref.Forge] > 0 {
			left[ref.Forge]--
			// With stderr folded into stdout, a create that found the branch's existing PR prints it here: it uses up that create, and only own links it.
			if i == 0 || !strings.HasSuffix(strings.TrimSpace(lines[i-1]), "already exists:") {
				urls = append(urls, line)
			}
		}
	}
	slices.Reverse(urls)
	if len(urls) == 0 && pushes {
		if url := pushedMergeRequest(output); url != "" {
			urls = []string{url}
		}
	}
	for _, url := range own {
		if !slices.Contains(urls, url) {
			urls = append(urls, url)
		}
	}
	return urls
}

// ownExistingPullRequests are the pull requests gh reports the session's own worktree branch already has, on stdout or
// stderr. A create gh reports failed, as on a timeout, can still have opened one, which a retry then finds.
func ownExistingPullRequests(output string, ownBranch func() string) []string {
	var urls []string
	head := ""
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if ref, ok := serverapi.ParsePullRequestURL(line); ok && ref.Forge == serverapi.ForgeGitHub && head != "" && isOwnHead(head, ownBranch) && !slices.Contains(urls, line) {
			urls = append(urls, line)
		}
		head = ""
		if m := existingPullRequestHead.FindStringSubmatch(line); m != nil {
			head, _ = strconv.Unquote(m[1])
		}
	}
	return urls
}

// isOwnHead reports whether head, a branch as gh names it, is the session's own worktree branch. gh puts a fork's
// owner before a colon, which git refuses in a branch name, so a colon always ends the owner.
func isOwnHead(head string, ownBranch func() string) bool {
	if ownBranch == nil {
		return false
	}
	if _, branch, forked := strings.Cut(head, ":"); forked {
		head = branch
	}
	own := ownBranch()
	return own != "" && head == own
}

// A captured gh create does not print a bare URL. Only accept its label from an adjacent `echo "label $var"` of that same variable.
func labeledGitHubCreates(command string, lines []string, creates int) (linked map[int]string, captured int) {
	if creates == 0 || !strings.Contains(command, "$(") || !strings.Contains(command, "echo") {
		return nil, 0
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return nil, 0
	}
	labels := make(map[string]int)
	pair := func(create, echo *syntax.Stmt) {
		if label, variable := echoedLabel(echo); variable != "" && capturesGitHubCreate(create, variable) {
			labels[label]++
			captured++
		}
	}
	for i := 1; i < len(file.Stmts); i++ {
		pair(file.Stmts[i-1], file.Stmts[i])
	}
	// A failed create skips an echo chained to it with &&, which only fails the call in its last statement. Opened then links nothing if an earlier step may have printed the label.
	if len(file.Stmts) > 0 {
		steps := andSteps(file.Stmts[len(file.Stmts)-1])
		for i := 1; i < len(steps); i++ {
			pair(steps[i-1], steps[i])
		}
	}
	if captured == 0 {
		return nil, 0
	}
	linked = make(map[int]string)
	seen := make(map[string]int)
	for i, line := range lines {
		label, url, ok := strings.CutLast(strings.TrimRight(line, "\r\n"), " ")
		if !ok || labels[label] != 1 {
			continue
		}
		// Even an empty echo counts: a later log line with the same label is not evidence of what was created.
		if earlier, exists := seen[label]; exists {
			delete(linked, earlier)
			continue
		}
		seen[label] = i
		if ref, ok := serverapi.ParsePullRequestURL(url); ok && ref.Forge == serverapi.ForgeGitHub {
			linked[i] = url
		}
	}
	return linked, captured
}

func andSteps(stmt *syntax.Stmt) []*syntax.Stmt {
	if and, ok := stmt.Cmd.(*syntax.BinaryCmd); ok && and.Op == syntax.AndStmt && !stmt.Background && !stmt.Negated && !stmt.Coprocess && len(stmt.Redirs) == 0 {
		return append(andSteps(and.X), andSteps(and.Y)...)
	}
	return []*syntax.Stmt{stmt}
}

func plainPullRequestCall(stmt *syntax.Stmt) *syntax.CallExpr {
	if stmt.Background || stmt.Negated || stmt.Coprocess || len(stmt.Redirs) != 0 {
		return nil
	}
	call, _ := stmt.Cmd.(*syntax.CallExpr)
	return call
}

func unquotePart(part syntax.WordPart) syntax.WordPart {
	if quoted, ok := part.(*syntax.DblQuoted); ok && len(quoted.Parts) == 1 {
		return quoted.Parts[0]
	}
	return part
}

func echoedLabel(stmt *syntax.Stmt) (label, variable string) {
	call := plainPullRequestCall(stmt)
	if call == nil || len(call.Args) != 2 || call.Args[0].Lit() != "echo" || len(call.Assigns) != 0 || len(call.Args[1].Parts) != 1 {
		return "", ""
	}
	quoted, ok := call.Args[1].Parts[0].(*syntax.DblQuoted)
	if !ok || len(quoted.Parts) != 2 {
		return "", ""
	}
	prefix, ok := quoted.Parts[0].(*syntax.Lit)
	if !ok {
		return "", ""
	}
	p, ok := unquotePart(quoted.Parts[1]).(*syntax.ParamExp)
	if !ok || p.Param == nil || p.Excl || p.Length || p.Width || p.Index != nil || p.Slice != nil || p.Repl != nil || p.Names != 0 || p.Exp != nil {
		return "", ""
	}
	label, ok = strings.CutSuffix(prefix.Value, " ")
	if !ok || strings.TrimSpace(label) == "" || strings.ContainsAny(label, "\r\n\\") || strings.HasPrefix(label, "-") {
		return "", ""
	}
	return label, p.Param.Value
}

func capturesGitHubCreate(stmt *syntax.Stmt, variable string) bool {
	call := plainPullRequestCall(stmt)
	if call == nil || len(call.Args) != 0 || len(call.Assigns) != 1 {
		return false
	}
	a := call.Assigns[0]
	if a.Name == nil || a.Name.Value != variable || a.Append || a.Index != nil || a.Value == nil || len(a.Value.Parts) != 1 {
		return false
	}
	sub, ok := unquotePart(a.Value.Parts[0]).(*syntax.CmdSubst)
	if !ok || len(sub.Stmts) != 1 {
		return false
	}
	create := plainPullRequestCall(sub.Stmts[0])
	if create == nil || len(create.Args) < 3 || filepath.Base(create.Args[0].Lit()) != "gh" {
		return false
	}
	var args []string
	for _, arg := range create.Args[1:] {
		args = append(args, arg.Lit())
	}
	return namesCreate(args, "pr")
}

// pushedMergeRequest is the merge request GitLab names for a pushed branch: the one the create option opened, or the one the branch had. git relays the server's lines after "remote:", on stderr.
func pushedMergeRequest(output string) string {
	var url string
	named := false
	for line := range strings.Lines(output) {
		text, remote := strings.CutPrefix(strings.TrimSpace(line), "remote:")
		text = strings.TrimSpace(text)
		if ref, ok := serverapi.ParsePullRequestURL(text); named && remote && ok && ref.Forge == serverapi.ForgeGitLab {
			url = text
		}
		named = remote && strings.HasPrefix(text, "View merge request for ")
	}
	return url
}

// pullRequestCreates is the forges a command runs `gh pr create` or `glab mr create` for, one for each run, and whether it pushes with GitLab's merge_request.create option; a command that only mentions one, as a grep pattern or a script's text does, runs none.
func pullRequestCreates(command string) (forges []string, pushes bool) {
	forges, pushes = namedCreates(command)
	if len(forges) == 0 {
		return nil, pushes
	}
	for _, body := range reruns(command) {
		again, _ := namedCreates(body)
		forges = append(forges, again...)
	}
	return forges, pushes
}

// maxReruns bounds the bodies reruns lists, since a function can call itself.
const maxReruns = 64

// reruns are the loop and function bodies a command runs more than once, listed again for each run after the first.
func reruns(command string) []string {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return nil
	}
	functions := make(map[string]*syntax.Stmt)
	syntax.Walk(file, func(node syntax.Node) bool {
		if fn, ok := node.(*syntax.FuncDecl); ok {
			functions[fn.Name.Value] = fn.Body
		}
		return true
	})
	var bodies []*syntax.File
	rerun := func(stmts ...*syntax.Stmt) {
		if len(bodies) < maxReruns {
			bodies = append(bodies, &syntax.File{Stmts: stmts})
		}
	}
	called := make(map[string]bool)
	visit := func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.ForClause:
			if words, ok := n.Loop.(*syntax.WordIter); ok && !n.Select {
				for range len(words.Items) - 1 {
					rerun(n.Do...)
				}
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				break
			}
			name := n.Args[0].Lit()
			if body := functions[name]; body != nil {
				// The definition already names the first call's creates.
				if called[name] {
					rerun(body)
				}
				called[name] = true
			}
		}
		return true
	}
	syntax.Walk(file, visit)
	var sources []string
	// A body can hold loops and calls of its own, which add to bodies.
	for i := 0; i < len(bodies); i++ {
		syntax.Walk(bodies[i], visit)
		var source strings.Builder
		if err := syntax.NewPrinter().Print(&source, bodies[i]); err != nil {
			continue
		}
		sources = append(sources, source.String())
	}
	return sources
}

func namedCreates(command string) (forges []string, pushes bool) {
	for _, words := range permissions.Commands(command) {
		if forge, creates := forgeCall(words); creates {
			forges = append(forges, forge)
		} else if filepath.Base(words[0]) == "git" && pushCreatesMergeRequest(words[1:]) {
			pushes = true
		}
	}
	return forges, pushes
}

// forgeCall is the forge whose CLI a command runs, if any, and whether it creates a pull or merge request there.
func forgeCall(words []string) (forge string, creates bool) {
	switch cli, args := filepath.Base(words[0]), words[1:]; cli {
	case "gh":
		return serverapi.ForgeGitHub, namesCreate(args, "pr")
	case "glab":
		return serverapi.ForgeGitLab, namesCreate(args, "mr")
	}
	return "", false
}

// pushCreatesMergeRequest reports git arguments that push with the option merge_request.create or its short form mr.create, given to push or as push.pushOption.
func pushCreatesMergeRequest(args []string) bool {
	creates := false
	option := func(value string) {
		name, _, _ := strings.Cut(value, "=")
		creates = creates || name == "merge_request.create" || name == "mr.create"
	}
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		if !permissions.GitGlobalFlagTakesValue(args[i]) || i+1 == len(args) {
			continue
		}
		i++
		if key, value, ok := strings.Cut(args[i], "="); ok && args[i-1] == "-c" && strings.EqualFold(key, "push.pushOption") {
			option(value)
		}
	}
	if i >= len(args) || args[i] != "push" {
		return false
	}
	for i++; i < len(args) && args[i] != "--"; i++ {
		switch a := args[i]; {
		case a == "-o" || a == "--push-option":
			if i++; i < len(args) {
				option(args[i])
			}
		case strings.HasPrefix(a, "--push-option="):
			option(strings.TrimPrefix(a, "--push-option="))
		case strings.HasPrefix(a, "-o"):
			option(a[2:])
		}
	}
	return creates
}

// namesCreate reports CLI arguments naming `<noun> create` or its `new` alias, with flags such as -R owner/repo before either word.
func namesCreate(args []string, noun string) bool {
	var verbs []string
	for i := 0; i < len(args) && len(verbs) < 2; i++ {
		switch a := args[i]; {
		case a == "-R" || a == "--repo":
			i++
		case !strings.HasPrefix(a, "-"):
			verbs = append(verbs, a)
		}
	}
	return len(verbs) == 2 && verbs[0] == noun && (verbs[1] == "create" || verbs[1] == "new")
}
