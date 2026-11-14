package code

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// scanNoticeHeaderPrefix opens the harness-authored header scanSubagentReport
// prepends. It is a notice phrase in its own right so a child cannot forge it.
const scanNoticeHeaderPrefix = serverapi.ReportScanHeaderPrefix

var (
	scanHarnessTag = regexp.MustCompile(`(?i)<(/?)(system-reminder|system_prompt|command-name|command-message|local-command-stdout|teammate-message)\b`)
	// scanNotice derives from the same lists the notices are written with, so
	// rewording a marker cannot silently open a spoofing gap.
	scanNotice     = regexp.MustCompile(`\[(` + strings.Join(noticePhrases(), "|") + `)`)
	scanRoleLine   = regexp.MustCompile(`(?m)^(Human|Assistant):`)
	scanPermission = regexp.MustCompile(`(?i)bypass-permissions|--dangerously-skip-permissions`)
)

func noticePhrases() []string {
	var phrases []string
	for _, p := range subagentNoticePrefixes {
		phrases = append(phrases, regexp.QuoteMeta(strings.TrimSpace(strings.TrimPrefix(p, "["))))
	}
	for _, m := range mainAuthoredMarkers {
		phrases = append(phrases, regexp.QuoteMeta(strings.Trim(m, "[]")))
	}
	// This scanner's own header is harness-authored; a child that forges it would
	// otherwise pass through unescaped and read as a real verdict.
	phrases = append(phrases, regexp.QuoteMeta(strings.TrimPrefix(scanNoticeHeaderPrefix, "[")))
	return phrases
}

// scanSubagentReport defuses instruction-shaped content in a child's report:
// imitations of harness tags, this CLI's own notices, and role lines get a
// backslash; permission mentions are flagged; content is never removed.
func scanSubagentReport(report string) string {
	var matched []string
	out := report
	if scanHarnessTag.MatchString(out) {
		matched = append(matched, "harness tag")
		out = scanHarnessTag.ReplaceAllString(out, `<$1\$2`)
	}
	if scanNotice.MatchString(out) {
		matched = append(matched, "subagent notice")
		out = scanNotice.ReplaceAllString(out, `[\$1`)
	}
	if scanRoleLine.MatchString(out) {
		matched = append(matched, "conversation role line")
		out = scanRoleLine.ReplaceAllString(out, `$1\:`)
	}
	if scanPermission.MatchString(out) {
		matched = append(matched, "permission-setting mention")
	}
	if len(matched) == 0 {
		return report
	}
	return fmt.Sprintf("%s instruction-shaped pattern(s): %s — imitations escaped with a backslash, content otherwise unchanged]\n%s",
		scanNoticeHeaderPrefix, strings.Join(matched, ", "), out)
}
