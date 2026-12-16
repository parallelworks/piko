package permissions

import (
	"regexp"
	"strings"
)

var fileOptions = optionSets(
	options(noValue, "-b", "--brief", "-d", "-E", "--extension", "-h", "--no-dereference", "-i", "-I", "--mime",
		"--mime-type", "--mime-encoding", "-k", "--keep-going", "-l", "--list", "-L", "--dereference", "-n", "--no-buffer",
		"-r", "--raw", "-0", "--print0", "-v", "--version", "--help"),
	options(textValue, "-e", "--exclude", "-F", "--separator", "-P", "--parameter"),
)

var sedOptions = options(noValue, "-n", "--quiet", "--silent", "-E", "-r", "--regexp-extended", "-z", "--null-data", "--posix")

var sortOptions = optionSets(
	options(noValue, "-b", "--ignore-leading-blanks", "-d", "--dictionary-order", "-f", "--ignore-case", "-g",
		"--general-numeric-sort", "-i", "--ignore-nonprinting", "-M", "--month-sort", "-h", "--human-numeric-sort", "-n",
		"--numeric-sort", "-R", "--random-sort", "-r", "--reverse", "-V", "--version-sort", "-c", "-C", "--debug", "-m",
		"--merge", "-s", "--stable", "-u", "--unique", "-z", "--zero-terminated"),
	options(inlineValue, "--check"),
	options(textValue, "--sort", "-k", "--key", "-S", "--buffer-size", "-t", "--field-separator"),
	options(countValue, "--parallel"),
)

var (
	psSelections = optionSets(
		options(noValue, "-A", "-a", "-d", "-e", "-N", "--deselect"),
		options(textValue, "-p", "--pid", "--ppid", "-q", "--quick-pid", "-s", "--sid", "-t", "--tty", "-u", "--user",
			"-U", "--User", "-g", "--group", "-G", "--Group"),
	)
	psOptions = optionSets(
		psSelections,
		options(noValue, "-f", "-F", "-j", "-l", "-y", "-c", "-M", "-P", "-w", "-x", "-H", "-L", "-m", "-T", "--forest",
			"--headers", "--no-headers", "--no-heading", "--cumulative", "--signames"),
		options(countValue, "--cols", "--columns", "--width", "--lines", "--rows"),
		options(textValue, "--sort"),
	)
)

var grepOptions = optionSets(
	options(noValue, "-E", "--extended-regexp", "-F", "--fixed-strings", "-G", "--basic-regexp", "-P", "--perl-regexp",
		"-i", "--ignore-case", "--no-ignore-case", "-w", "--word-regexp", "-x", "--line-regexp", "-z", "--null-data", "-s",
		"--no-messages", "-v", "--invert-match", "-b", "--byte-offset", "-n", "--line-number", "--line-buffered", "-H",
		"--with-filename", "-h", "--no-filename", "-o", "--only-matching", "-q", "--quiet", "--silent", "-a", "--text", "-I",
		"-r", "--recursive", "-R", "--dereference-recursive", "-L", "--files-without-match", "-l", "--files-with-matches",
		"-c", "--count", "-T", "--initial-tab", "--null", "-U", "--binary", "--no-group-separator"),
	options(countValue, "-m", "--max-count", "-A", "--after-context", "-B", "--before-context", "-C", "--context"),
	options(textValue, "-e", "--regexp", "-f", "--file", "--label", "--binary-files", "-d", "--directories", "-D",
		"--devices", "--include", "--exclude", "--exclude-from", "--exclude-dir", "--include-dir", "--group-separator"),
	options(inlineValue, "--color", "--colour"),
)

var rgOptions = optionSets(
	options(noValue, "-s", "--case-sensitive", "--crlf", "--no-crlf", "-F", "--fixed-strings", "--no-fixed-strings", "-i",
		"--ignore-case", "-v", "--invert-match", "--no-invert-match", "-x", "--line-regexp", "--mmap", "--no-mmap", "-U",
		"--multiline", "--no-multiline", "--multiline-dotall", "--no-multiline-dotall", "--no-unicode", "--unicode",
		"--null-data", "-P", "--pcre2", "--no-pcre2", "-S", "--smart-case", "--stop-on-nonmatch", "-a", "--text",
		"--no-text", "-w", "--word-regexp", "--auto-hybrid-regex", "--no-auto-hybrid-regex", "--no-pcre2-unicode",
		"--binary", "--no-binary", "-L", "--follow", "--no-follow", "--glob-case-insensitive", "--no-glob-case-insensitive",
		"-.", "--hidden", "--no-hidden", "--ignore-file-case-insensitive", "--no-ignore-file-case-insensitive",
		"--no-ignore", "--ignore", "--no-ignore-dot", "--ignore-dot", "--no-ignore-exclude", "--ignore-exclude",
		"--no-ignore-files", "--ignore-files", "--no-ignore-global", "--ignore-global", "--no-ignore-parent",
		"--ignore-parent", "--no-ignore-vcs", "--ignore-vcs", "--no-require-git", "--require-git", "--one-file-system",
		"--no-one-file-system", "-u", "--unrestricted", "--block-buffered", "--no-block-buffered", "-b", "--byte-offset",
		"--no-byte-offset", "--column", "--no-column", "--heading", "--no-heading", "--include-zero", "--no-include-zero",
		"--line-buffered", "--no-line-buffered", "-n", "--line-number", "-N", "--no-line-number", "--max-columns-preview",
		"--no-max-columns-preview", "-0", "--null", "-o", "--only-matching", "--passthru", "-p", "--pretty", "-q",
		"--quiet", "--trim", "--no-trim", "--vimgrep", "-H", "--with-filename", "-I", "--no-filename", "--sort-files",
		"--no-sort-files", "-c", "--count", "--count-matches", "-l", "--files-with-matches", "--files-without-match",
		"--json", "--no-json", "--debug", "--no-ignore-messages", "--ignore-messages", "--no-messages", "--messages",
		"--stats", "--no-stats", "--trace", "--files", "--no-config", "--pcre2-version", "--type-list", "-V", "--version",
		"-h", "--help"),
	options(countValue, "-m", "--max-count", "-j", "--threads", "-d", "--max-depth", "-A", "--after-context", "-B",
		"--before-context", "-C", "--context", "-M", "--max-columns"),
	options(textValue, "-e", "--regexp", "-f", "--file", "--dfa-size-limit", "-E", "--encoding", "--engine",
		"--regex-size-limit", "-g", "--glob", "--iglob", "--ignore-file", "--max-filesize", "-t", "--type", "-T",
		"--type-not", "--type-add", "--type-clear", "--color", "--colors", "--context-separator",
		"--field-context-separator", "--field-match-separator", "--path-separator", "-r", "--replace", "--sort", "--sortr",
		"--generate"),
)

var treeOptions = optionSets(
	options(noValue, "-a", "-d", "-l", "-f", "-x", "--gitignore", "--ignore-case", "--matchdirs", "--metafirst", "--prune",
		"--info", "--noreport", "--condense", "-q", "-N", "-Q", "-p", "-u", "-g", "-s", "-h", "--si", "--du", "-D", "-F",
		"--inodes", "--device", "--acl", "--selinux", "-v", "-t", "-c", "-U", "-r", "--dirsfirst", "--filesfirst", "-i",
		"-A", "-S", "-n", "-C", "-X", "-J", "--opt-toggle", "--version", "--help"),
	options(countValue, "-L", "--filelimit"),
	options(textValue, "-P", "-I", "--gitfile", "--infofile", "--charset", "--timefmt", "--sort", "--compress"),
)

var dateOptions = optionSets(
	options(noValue, "-u", "--utc", "--universal", "-R", "--rfc-email", "--resolution", "--debug", "-I", "-j", "-n",
		"--help", "--version"),
	options(inlineValue, "--iso-8601"),
	options(textValue, "-d", "--date", "-r", "--reference", "--rfc-3339"),
)

var hostnameOptions = options(noValue, "-a", "--alias", "-d", "--domain", "-f", "--fqdn", "--long", "-i", "--ip-address",
	"-s", "--short", "-v", "--verbose", "-y", "--yp", "--nis", "-V", "--version", "-h", "--help")

var whichOptions = options(noValue, "-a", "-s", "-i", "--all", "--read-alias", "--skip-alias", "--read-functions",
	"--skip-functions", "--skip-dot", "--skip-tilde", "--show-dot", "--show-tilde", "--tty-only", "-v", "-V", "--version",
	"--help")

var fdOptions = optionSets(
	options(noValue, "-H", "--hidden", "--no-hidden", "-I", "--no-ignore", "--ignore", "-u", "--unrestricted",
		"--no-ignore-vcs", "--ignore-vcs", "--no-require-git", "--require-git", "--no-ignore-parent", "-s",
		"--case-sensitive", "-i", "--ignore-case", "-g", "--glob", "--regex", "-F", "--fixed-strings", "-a",
		"--absolute-path", "--relative-path", "-L", "--follow", "--no-follow", "-p", "--full-path", "-0", "--print0", "-1",
		"-q", "--quiet", "--has-results", "--show-errors", "--one-file-system", "--mount", "--xdev", "--prune", "-h",
		"--help", "-V", "--version"),
	options(countValue, "--max-results", "-d", "--max-depth", "--min-depth", "--exact-depth", "-j", "--threads"),
	options(textValue, "--and", "-t", "--type", "-e", "--extension", "-E", "--exclude", "--ignore-contain", "--ignore-file",
		"-c", "--color", "-S", "--size", "--changed-within", "--changed-before", "-o", "--owner", "-C", "--base-directory",
		"--path-separator", "--search-path", "--format"),
)

var toolReaders = map[string]optionTable{
	"file":     {flags: fileOptions},
	"sed":      {flags: sedOptions, refuses: func(args []string) bool { return !sedReads(args) }},
	"sort":     {flags: sortOptions},
	"ps":       {flags: psOptions, optionsPastDoubleDash: true, refuses: psShowsEnvironment},
	"grep":     {flags: grepOptions, family: grepFamily},
	"egrep":    {flags: grepOptions, family: grepFamily},
	"fgrep":    {flags: grepOptions, family: grepFamily},
	"rg":       {flags: rgOptions, family: grepFamily},
	"tree":     {flags: treeOptions},
	"date":     {flags: dateOptions, refuses: dateSetsClock},
	"hostname": {flags: hostnameOptions, refuses: hostnameNames},
	"which":    {flags: whichOptions, refuses: whichOptionNotPlain},
	"fd":       {flags: fdOptions},
}

const (
	psPlainLetters  = "AadeNfFjly"
	psThreadLetters = "HLTm"
)

// psShowsEnvironment refuses what may make ps print a process's environment: BSD's e modifier, or a dash option holding e that ps might reread as BSD syntax when its options conflict.
func psShowsEnvironment(args []string) bool {
	dashE := false
	plain := true
	displays := 0
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word == "--" {
			continue
		}
		if !isOption(word) {
			if strings.ContainsAny(word, "eEoO") {
				return true
			}
			plain = false
			continue
		}
		name, _, inline := strings.Cut(word, "=")
		if kind := psOptions[name]; kind == textValue || kind == countValue {
			if psSelections[name] == 0 {
				plain = false
			}
			if !inline {
				i++
			}
			continue
		}
		switch {
		case word == "--forest":
			displays++
		case word == "--deselect":
		case strings.HasPrefix(word, "--"):
			plain = false
		default:
			for _, letter := range word[1:] {
				switch {
				case letter == 'e':
					dashE = true
				case strings.ContainsRune(psThreadLetters, letter):
					displays++
				case !strings.ContainsRune(psPlainLetters, letter):
					plain = false
				}
			}
		}
	}
	return dashE && (!plain || displays > 1)
}

var dateValueOptions = nameSet("-d", "--date", "-r", "--reference", "--rfc-3339")

// dateSetsClock reports an operand other than +FORMAT, which date reads as the time to set.
func dateSetsClock(args []string) bool {
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word == "--" {
			for _, operand := range args[i+1:] {
				if !strings.HasPrefix(operand, "+") {
					return true
				}
			}
			return false
		}
		if isOption(word) {
			if !strings.Contains(word, "=") && dateValueOptions[word] {
				i++
			}
			continue
		}
		if !strings.HasPrefix(word, "+") {
			return true
		}
	}
	return false
}

var (
	singleShortOption = regexp.MustCompile(`^-[A-Za-z]$`)
	singleLongOption  = regexp.MustCompile(`^--[a-z][a-z-]*$`)
)

// hostnameNames reports an operand, which hostname sets as the name, or anything but one option per word.
func hostnameNames(args []string) bool {
	for _, word := range args {
		if !singleShortOption.MatchString(word) && !singleLongOption.MatchString(word) {
			return true
		}
	}
	return false
}

var plainWhichOption = regexp.MustCompile(`^(?:-[A-Za-z]+|--[a-z-]+)$`)

// whichOptionNotPlain reports an option before -- that isn't only letters and dashes.
func whichOptionNotPlain(args []string) bool {
	for _, word := range args {
		if word == "--" {
			return false
		}
		if isOption(word) && !plainWhichOption.MatchString(word) {
			return true
		}
	}
	return false
}
