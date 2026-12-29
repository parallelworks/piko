package hostkey

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"testing"

	"github.com/parallelworks/piko/internal/env"
)

func TestDaemonHostKeyIsConsumedOnce(t *testing.T) {
	const child = "PIKO_TEST_DAEMON_HOST_KEY"
	const predecessor = "predecessor-0123456789ab"
	const checked = "daemon host key assertions completed"
	if wantInherited, childProcess := os.LookupEnv(child); childProcess {
		if inherited, set := os.LookupEnv(env.DaemonHostKey); !set || inherited != wantInherited {
			t.Fatalf("inherited key = %q (set: %t), want %q", inherited, set, wantInherited)
		}
		key := Current()
		if wantInherited == predecessor && key != predecessor {
			t.Fatalf("Current() = %q, want inherited key %q", key, predecessor)
		}
		if wantInherited != predecessor && key == wantInherited {
			t.Fatalf("Current() accepted invalid inherited key %q", wantInherited)
		}
		if _, set := os.LookupEnv(env.DaemonHostKey); set {
			t.Fatal("the inherited key stayed in the environment for the daemon's subprocesses")
		}
		next := "another-key"
		if next == key {
			next = predecessor
		}
		t.Setenv(env.DaemonHostKey, next)
		if got := Current(); got != key {
			t.Fatalf("after changing the environment Current() = %q, want its original value %q", got, key)
		}
		_, _ = os.Stdout.WriteString(checked + "\n")
		return
	}

	// A fresh process has not already cached its key in another test.
	selector := "-test.run=^" + regexp.QuoteMeta(t.Name()) + "$"
	for _, inherited := range []string{predecessor, "../escape", ""} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], selector)
		cmd.Env = append(cmd.Environ(), child+"="+inherited, env.DaemonHostKey+"="+inherited)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("with inherited key %q: %v\n%s", inherited, err, out)
		} else if !bytes.Contains(out, []byte(checked+"\n")) {
			t.Errorf("with inherited key %q: child exited without completing assertions\n%s", inherited, out)
		}
	}
}
