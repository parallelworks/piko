package textutil

import (
	"slices"
	"testing"
)

// Lists of subagents and commands show them in the order they started, so the tenth comes after the second.
func TestCompareTaskIdsSortsByNumber(t *testing.T) {
	ids := []string{"task-10", "task-2", "task-100", "task-1", "task-11"}
	slices.SortFunc(ids, CompareTaskIds)
	if want := []string{"task-1", "task-2", "task-10", "task-11", "task-100"}; !slices.Equal(ids, want) {
		t.Errorf("sorted = %q, want %q", ids, want)
	}
}
