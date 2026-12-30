package textutil

import (
	"strconv"
	"strings"
)

// ParseSubagentSeq reads the number of a subagent's task id, such as task-12. It and CompareTaskIds must agree with how
// internal/piko mints these ids, or a resumed session can reissue a live child's id.
func ParseSubagentSeq(id string) (int64, bool) {
	n, ok := strings.CutPrefix(id, "task-")
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseInt(n, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// CompareTaskIds orders ids that share a prefix by their number, so task-10 comes after task-2.
func CompareTaskIds(x, y string) int {
	if len(x) != len(y) {
		return len(x) - len(y)
	}
	return strings.Compare(x, y)
}
