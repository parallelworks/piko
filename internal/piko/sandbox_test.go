package piko

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
)

func TestWritableShellRootsExcludeFileToolGrants(t *testing.T) {
	setTestHome(t)
	plans, err := PlanDir()
	if err != nil {
		t.Fatal(err)
	}
	plans = fspath.CanonicalizeAncestor(plans)
	scratch := fspath.Canonicalize(t.TempDir())
	exact := filepath.Join(scratch, "exact")
	d := newApprovedDirectories(map[string]bool{plans: true, exact: false, scratch: true})
	if got := d.roots(); !slices.Equal(got, []string{scratch}) {
		t.Fatalf("writable shell roots = %q, want only the approved subtree %q", got, scratch)
	}
	if !d.contains(plans) || !d.contains(exact) {
		t.Fatal("filtering shell roots removed a file tool grant")
	}
}
