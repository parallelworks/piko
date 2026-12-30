package textutil

import (
	"strconv"
	"strings"
)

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

func CompareTaskIds(x, y string) int {
	if len(x) != len(y) {
		return len(x) - len(y)
	}
	return strings.Compare(x, y)
}
