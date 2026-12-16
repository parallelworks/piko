package permissions

import (
	"regexp"
	"strings"
)

// readingGitSubcommands aren't refused outright where writes are; those with a writing form (stash, config, tag, branch, fetch, reflog, remote, bisect, symbolic-ref) still ask unless a table vouches for the exact call.
var readingGitSubcommands = nameSet(
	"status", "log", "diff", "show", "ls-files", "ls-tree", "cat-file", "rev-parse", "rev-list", "describe", "shortlog",
	"blame", "grep", "name-rev", "merge-base", "for-each-ref", "var", "diff-tree", "diff-index", "diff-files", "range-diff",
	"check-ignore", "check-attr", "count-objects", "verify-commit", "verify-tag", "whatchanged", "help", "version",
	"ls-remote",
	"stash", "config", "tag", "branch", "fetch", "reflog", "remote", "bisect", "symbolic-ref",
)

var gitDiffOptions = optionSets(
	options(noValue, "-p", "-u", "--patch", "-s", "--no-patch", "--raw", "--patch-with-raw", "--indent-heuristic",
		"--no-indent-heuristic", "--minimal", "--patience", "--histogram", "--compact-summary", "--numstat", "--shortstat",
		"--cumulative", "--summary", "--patch-with-stat", "-z", "--name-only", "--name-status", "--no-color",
		"--no-color-moved", "--no-color-moved-ws", "--no-renames", "--rename-empty", "--no-rename-empty", "--check",
		"--full-index", "--binary", "-B", "-M", "-C", "--find-copies-harder", "-D", "--irreversible-delete", "--pickaxe-all",
		"--pickaxe-regex", "-R", "--no-relative", "-a", "--text", "--ignore-cr-at-eol", "--ignore-space-at-eol", "-b",
		"--ignore-space-change", "-w", "--ignore-all-space", "--ignore-blank-lines", "-W", "--function-context",
		"--exit-code", "--quiet", "--no-ext-diff", "--no-textconv", "--no-prefix", "--default-prefix",
		"--ita-invisible-in-index"),
	options(inlineValue, "--stat", "--dirstat", "--dirstat-by-file", "--color", "--color-moved", "--word-diff",
		"--color-words", "--abbrev", "--break-rewrites", "--find-renames", "--find-copies", "--ignore-submodules",
		"--relative"),
	options(countValue, "--unified", "--inter-hunk-context", "--max-depth"),
	options(textValue, "--output-indicator-new", "--output-indicator-old", "--output-indicator-context", "--anchored",
		"--diff-algorithm", "--color-moved-ws", "--word-diff-regex", "--ws-error-highlight", "--diff-filter",
		"--find-object", "--skip-to", "--rotate-to", "-S", "-G", "-I", "--ignore-matching-lines", "--src-prefix",
		"--dst-prefix", "--line-prefix"),
)

var gitCommitLimiting = optionSets(
	options(countValue, "-n", "--max-count", "--max-count-oldest", "--skip", "--min-parents", "--max-parents"),
	options(textValue, "--since", "--after", "--since-as-filter", "--until", "--before", "--author", "--committer",
		"--grep-reflog", "--grep", "--glob", "--exclude", "--exclude-hidden"),
	options(noValue, "--all-match", "--invert-grep", "-i", "--regexp-ignore-case", "--basic-regexp", "-E",
		"--extended-regexp", "-F", "--fixed-strings", "-P", "--perl-regexp", "--remove-empty", "--merges", "--no-merges",
		"--no-min-parents", "--no-max-parents", "--first-parent", "--exclude-first-parent-only", "--maximal-only", "--not",
		"--all", "--reflog", "--single-worktree", "--ignore-missing", "--bisect", "--cherry-mark", "--cherry-pick",
		"--left-only", "--right-only", "--cherry", "-g", "--walk-reflogs", "--merge", "--boundary",
		"--simplify-by-decoration", "--show-pulls", "--full-history", "--dense", "--sparse", "--simplify-merges",
		"--date-order", "--author-date-order", "--topo-order", "--reverse", "--do-walk"),
	options(inlineValue, "--branches", "--tags", "--remotes", "--ancestry-path", "--no-walk"),
)

var gitCommitFormatting = optionSets(
	options(inlineValue, "--pretty", "--expand-tabs", "--notes", "--show-notes", "--show-linear-break"),
	options(textValue, "--format", "--date"),
	options(countValue, "--graph-lane-limit"),
	options(noValue, "--abbrev-commit", "--no-abbrev-commit", "--oneline", "--no-expand-tabs", "--no-notes",
		"--show-notes-by-default", "--standard-notes", "--no-standard-notes", "--relative-date", "--parents", "--children",
		"--left-right", "--graph", "--graph-indent", "--no-graph-indent"),
)

var gitLogOptions = optionSets(
	gitCommitLimiting,
	gitCommitFormatting,
	gitDiffOptions,
	options(noValue, "--follow", "--no-decorate", "--clear-decorations", "--source", "--mailmap", "--no-mailmap",
		"--use-mailmap", "--no-use-mailmap", "--full-diff", "--log-size", "-m", "-c", "--cc", "--dd", "--no-diff-merges",
		"--combined-all-paths", "-t"),
	options(inlineValue, "--decorate"),
	options(textValue, "--decorate-refs", "--decorate-refs-exclude", "-L"),
)

var gitReaders = map[string]optionTable{
	"git status": gitTable(nil,
		options(noValue, "-s", "--short", "-b", "--branch", "--show-stash", "--long", "-v", "--verbose", "-u", "-z",
			"--no-column", "--ahead-behind", "--no-ahead-behind", "--renames", "--no-renames"),
		options(inlineValue, "--porcelain", "--untracked-files", "--ignore-submodules", "--ignored", "--column",
			"--find-renames"),
	),
	"git diff": gitTable(nil, gitDiffOptions,
		options(noValue, "--cached", "--staged", "--merge-base", "--base", "--ours", "--theirs"),
	),
	"git log":    gitTable(gitFormatRisk, gitLogOptions),
	"git show":   gitTable(gitFormatRisk, gitLogOptions),
	"git reflog": gitTable(reflogWrites, gitLogOptions),
	"git rev-list": gitTable(gitFormatRisk, gitCommitLimiting, gitCommitFormatting,
		options(noValue, "--quiet", "--header", "--no-commit-header", "--commit-header", "--count", "--timestamp",
			"--objects", "--in-commit-order", "--objects-edge", "--objects-edge-aggressive", "--indexed-objects",
			"--unpacked", "--object-names", "--no-object-names", "--bisect-vars", "--bisect-all", "--use-bitmap-index", "-z"),
		options(inlineValue, "--disk-usage"),
	),
	"git shortlog": gitTable(gitFormatRisk, gitCommitLimiting,
		options(noValue, "-n", "--numbered", "-s", "--summary", "-e", "--email", "-c", "--committer"),
		options(inlineValue, "--format"),
		options(textValue, "--date", "--group"),
	),
	"git ls-remote": gitTable(lsRemoteReachesAnyServer,
		options(noValue, "-b", "--branches", "--heads", "-t", "--tags", "--refs", "-q", "--quiet", "--exit-code",
			"--get-url", "--symref"),
		options(textValue, "--sort"),
	),
	"git ls-files": gitTable(nil,
		options(noValue, "-c", "--cached", "-d", "--deleted", "-m", "--modified", "-o", "--others", "-i", "--ignored", "-s",
			"--stage", "--directory", "--no-empty-directory", "-u", "--unmerged", "-k", "--killed", "--resolve-undo", "-z",
			"--deduplicate", "--exclude-standard", "--error-unmatch", "-t", "-v", "-f", "--full-name", "--debug", "--eol",
			"--sparse"),
		options(textValue, "-x", "--exclude", "-X", "--exclude-from", "--exclude-per-directory", "--with-tree", "--format"),
		options(inlineValue, "--abbrev"),
	),
	"git ls-tree": gitTable(nil,
		options(noValue, "-d", "-r", "-t", "-l", "--long", "-z", "--name-only", "--name-status", "--object-only",
			"--full-name", "--full-tree"),
		options(inlineValue, "--abbrev"),
		options(textValue, "--format"),
	),
	"git cat-file": gitTable(nil,
		options(noValue, "-t", "-s", "-e", "-p", "--mailmap", "--no-mailmap", "--use-mailmap", "--no-use-mailmap",
			"--batch-all-objects", "--buffer", "--unordered", "--follow-symlinks", "-Z", "-z"),
		options(inlineValue, "--batch", "--batch-check"),
	),
	"git rev-parse": gitTable(nil,
		options(noValue, "--keep-dashdash", "--stop-at-non-option", "--stuck-long", "--revs-only", "--no-revs", "--flags",
			"--no-flags", "--verify", "-q", "--quiet", "--sq", "--sq-quote", "--not", "--symbolic", "--symbolic-full-name",
			"--all", "--local-env-vars", "--git-dir", "--git-common-dir", "--show-toplevel",
			"--show-superproject-working-tree", "--shared-index-path", "--absolute-git-dir", "--is-inside-git-dir",
			"--is-inside-work-tree", "--is-bare-repository", "--is-shallow-repository", "--show-cdup", "--show-prefix",
			"--show-ref-format"),
		options(inlineValue, "--short", "--abbrev-ref", "--branches", "--tags", "--remotes", "--show-object-format"),
		options(textValue, "--default", "--prefix", "--output-object-format", "--glob", "--exclude", "--exclude-hidden",
			"--disambiguate", "--path-format", "--resolve-git-dir", "--git-path", "--since", "--after", "--until",
			"--before"),
	),
	"git name-rev": gitTable(nil,
		options(noValue, "--tags", "--all", "--annotate-stdin", "--name-only", "--no-undefined", "--always"),
		options(textValue, "--refs", "--exclude"),
	),
	"git describe": gitTable(nil,
		options(noValue, "--all", "--tags", "--contains", "--exact-match", "--debug", "--long", "--always", "--first-parent"),
		options(inlineValue, "--dirty", "--broken"),
		options(countValue, "--abbrev", "--candidates"),
		options(textValue, "--match", "--exclude"),
	),
	"git grep": gitTable(nil,
		options(noValue, "--cached", "--untracked", "--no-index", "--no-exclude-standard", "--exclude-standard", "-a",
			"--text", "--no-textconv", "-i", "--ignore-case", "-I", "-r", "--recursive", "--no-recursive", "-w",
			"--word-regexp", "-v", "--invert-match", "-h", "-H", "--full-name", "-E", "--extended-regexp", "-G",
			"--basic-regexp", "-P", "--perl-regexp", "-F", "--fixed-strings", "-n", "--line-number", "--column", "-l",
			"--files-with-matches", "--name-only", "-L", "--files-without-match", "-z", "--null", "-o", "--only-matching",
			"-c", "--count", "--no-color", "--break", "--heading", "-p", "--show-function", "-W", "--function-context",
			"--and", "--or", "--not", "--all-match", "-q", "--quiet"),
		options(inlineValue, "--color"),
		options(countValue, "--max-depth", "-C", "--context", "-A", "--after-context", "-B", "--before-context", "-m",
			"--max-count", "--threads"),
		options(textValue, "-f", "-e"),
	),
	"git blame": {
		flags: optionSets(
			options(noValue, "-b", "--root", "--show-stats", "-l", "-t", "--reverse", "--first-parent", "-p", "--porcelain",
				"--line-porcelain", "--incremental", "--progress", "--no-progress", "-M", "-C", "--color-lines",
				"--color-by-age", "-c", "--score-debug", "-f", "--show-name", "-n", "--show-number", "-s", "-e",
				"--show-email", "-w"),
			options(textValue, "-L", "-S", "--contents", "--date", "--ignore-rev", "--ignore-revs-file",
				"--diff-algorithm"),
			options(countValue, "--abbrev"),
		),
		optionsPastDoubleDash: true,
		family:                gitFamily,
	},
}

func gitTable(refuses func([]string) bool, sets ...map[string]optionValue) optionTable {
	return optionTable{flags: optionSets(sets...), refuses: refuses, family: gitFamily}
}

var (
	// signaturePlaceholder is git's %G… placeholder family, with any modifier after %, or a signature atom; either runs gpg.
	signaturePlaceholder = regexp.MustCompile(`%[-+ ]?G|%\(\*?signature`)
	builtinPrettyFormats = nameSet("oneline", "short", "medium", "full", "fuller", "reference", "email", "mboxrd", "raw")
	formatOptions        = nameSet("--format", "--pretty", "--sort", "--group")
)

// gitFormatRisk reports a format that runs gpg, holds a ~ the shell may expand, or names a format git would read from config.
func gitFormatRisk(args []string) bool {
	for i, word := range args {
		if signaturePlaceholder.MatchString(word) {
			return true
		}
		if !isOption(word) {
			continue
		}
		name, value, inline := strings.Cut(word, "=")
		if !formatOptions[name] {
			continue
		}
		if !inline {
			if i+1 == len(args) {
				continue
			}
			value = args[i+1]
		}
		if riskyFormatValue(name, value) {
			return true
		}
	}
	return false
}

func riskyFormatValue(name, value string) bool {
	if tildeExpansion.MatchString(value) || strings.Contains(value, "~") && strings.Contains(value, "{") ||
		strings.Contains(strings.ToLower(value), "signature") {
		return true
	}
	if name != "--format" && name != "--pretty" {
		return false
	}
	return value != "" && !strings.Contains(value, "%") && !strings.HasPrefix(value, "format:") &&
		!strings.HasPrefix(value, "tformat:") && !builtinPrettyFormats[value]
}

func reflogWrites(args []string) bool {
	if gitFormatRisk(args) {
		return true
	}
	return len(args) > 0 && !isOption(args[0]) && args[0] != "show" && args[0] != "list"
}

// lsRemoteReachesAnyServer refuses a remote or URL, which may name any server, and a format rule hit.
func lsRemoteReachesAnyServer(args []string) bool {
	if gitFormatRisk(args) {
		return true
	}
	for i := 0; i < len(args); i++ {
		switch word := args[i]; {
		case word == "--" || !isOption(word):
			return true
		case word == "--sort":
			i++
		}
	}
	return false
}
