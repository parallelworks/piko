package podinit

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The subshell exits as soon as it has started sleep, which is then nobody's child: Run must reap it, or it stays a
// zombie in the container for good.
func TestRunReapsWhatIsOrphanedToIt(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "orphan")
	var mu sync.Mutex
	reaped := map[int]bool{}
	got := Run([]string{"/bin/sh", "-c", `(sleep 0.2 & echo $! > "$1"); sleep 1`, "sh", pidFile}, Options{OnReap: func(pid int) {
		mu.Lock()
		reaped[pid] = true
		mu.Unlock()
	}})
	if got != 0 {
		t.Fatalf("exit code %d", got)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	orphan, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reaped[orphan] {
		t.Fatalf("the orphan %d wasn't reaped; reaped %v", orphan, reaped)
	}
}
