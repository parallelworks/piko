package permissions

import "strings"

var (
	ghOutputOptions = optionSets(
		options(textValue, "-q", "--jq", "--json", "-t", "--template"),
		options(inlineValue, "--help"),
	)
	ghRepoOption = options(textValue, "-R", "--repo")
	ghLimit      = options(countValue, "-L", "--limit")
)

var ghSearchFilters = optionSets(
	ghOutputOptions,
	ghLimit,
	options(textValue, "-R", "--repo", "--owner", "--language", "--match", "--order", "--sort", "--visibility", "--created",
		"--updated"),
)

var ghIssueSearchFilters = optionSets(
	ghSearchFilters,
	options(textValue, "--app", "--assignee", "--author", "--closed", "--commenter", "--comments", "--interactions",
		"--involves", "--label", "--mentions", "--milestone", "--project", "--reactions", "--search-type", "--state",
		"--team-mentions"),
	ghBooleans("--archived", "--include-prs", "--locked", "--no-assignee", "--no-label", "--no-milestone", "--no-project"),
)

var ghReaders = map[string]optionTable{
	"gh pr view": ghTable(ghRepoOption, ghBooleans("-c", "--comments")),
	"gh pr list": ghTable(ghRepoOption, ghLimit, ghBooleans("-d", "--draft"),
		options(textValue, "--app", "-a", "--assignee", "-A", "--author", "-B", "--base", "-H", "--head", "-l", "--label",
			"-S", "--search", "-s", "--state")),
	"gh pr diff": ghTable(ghRepoOption, ghBooleans("--name-only", "--patch"),
		options(textValue, "--color", "-e", "--exclude")),
	"gh pr checks": ghTable(ghRepoOption, ghBooleans("--fail-fast", "--required", "--watch"),
		options(countValue, "-i", "--interval")),
	"gh pr status": ghTable(ghRepoOption, ghBooleans("-c", "--conflict-status")),

	"gh issue view": ghTable(ghRepoOption, ghBooleans("-c", "--comments")),
	"gh issue list": ghTable(ghRepoOption, ghLimit,
		options(textValue, "--app", "-a", "--assignee", "-A", "--author", "-l", "--label", "--mention", "-m", "--milestone",
			"-S", "--search", "-s", "--state", "--type")),
	"gh issue status": ghTable(ghRepoOption),

	"gh repo view": ghTable(options(textValue, "-b", "--branch")),

	"gh run list": ghTable(ghRepoOption, ghLimit, ghBooleans("-a", "--all"),
		options(textValue, "-b", "--branch", "-c", "--commit", "--created", "-e", "--event", "-s", "--status", "-u", "--user",
			"--workflow")),
	"gh run view": ghTable(ghRepoOption, ghBooleans("--exit-status", "--log", "--log-failed", "-v", "--verbose"),
		options(countValue, "-a", "--attempt"),
		options(textValue, "-j", "--job")),

	"gh auth status": ghTable(ghBooleans("-a", "--active", "--no-refresh")),

	"gh release list": ghTable(ghRepoOption, ghLimit, ghBooleans("--exclude-drafts", "--exclude-pre-releases"),
		options(textValue, "-O", "--order")),
	"gh release view": ghTable(ghRepoOption),

	"gh workflow list": ghTable(ghRepoOption, ghLimit, ghBooleans("-a", "--all")),
	"gh workflow view": ghTable(ghRepoOption, ghBooleans("-y", "--yaml"), options(textValue, "-r", "--ref")),

	"gh label list": ghTable(ghRepoOption, ghLimit, options(textValue, "--order", "-S", "--search", "--sort")),

	"gh search repos": ghSearchTable(ghSearchFilters, ghBooleans("--archived"),
		options(textValue, "--followers", "--forks", "--good-first-issues", "--help-wanted-issues", "--include-forks",
			"--license", "--number-topics", "--size", "--stars", "--topic")),
	"gh search issues": ghSearchTable(ghIssueSearchFilters),
	"gh search prs": ghSearchTable(ghIssueSearchFilters, ghBooleans("--draft", "--merged"),
		options(textValue, "-B", "--base", "--checks", "-H", "--head", "--merged-at", "--review", "--review-requested",
			"--reviewed-by")),
	"gh search commits": ghSearchTable(ghSearchFilters, ghBooleans("--merge"),
		options(textValue, "--author", "--author-date", "--author-email", "--author-name", "--committer", "--committer-date",
			"--committer-email", "--committer-name", "--hash", "--parent", "--tree")),
	"gh search code": ghSearchTable(ghSearchFilters, options(textValue, "--extension", "--filename", "--size")),
}

// ghBooleans are gh's switches, which take true or false only attached with =.
func ghBooleans(names ...string) map[string]optionValue {
	return options(inlineValue, names...)
}

func ghTable(sets ...map[string]optionValue) optionTable {
	return optionTable{flags: optionSets(append([]map[string]optionValue{ghOutputOptions}, sets...)...), refuses: ghReachesElsewhere}
}

func ghSearchTable(sets ...map[string]optionValue) optionTable {
	return optionTable{flags: optionSets(sets...), refuses: ghFilterReadsMore}
}

// ghReachesElsewhere refuses a word that may point gh at a host or repository the user didn't name: a URL, a user@host, a HOST/OWNER/REPO, or a ~ path.
func ghReachesElsewhere(args []string) bool {
	if ghFilterReadsMore(args) {
		return true
	}
	for _, word := range args {
		if strings.Contains(word, "~") {
			return true
		}
		if isOption(word) {
			_, value, inline := strings.Cut(word, "=")
			if !inline {
				continue
			}
			word = value
		}
		if strings.Contains(word, "://") || strings.Contains(word, "@") || strings.Count(word, "/") >= 2 {
			return true
		}
	}
	return false
}

// ghFilterReadsMore refuses a --jq filter that reads more than gh's own JSON, as the jq rule refuses one.
func ghFilterReadsMore(args []string) bool {
	for i, word := range args {
		name, value, inline := strings.Cut(word, "=")
		if name != "-q" && name != "--jq" {
			continue
		}
		if !inline {
			if i+1 == len(args) {
				continue
			}
			value = args[i+1]
		}
		if !jqFilterStaysInInput(value) {
			return true
		}
	}
	return false
}
