package code

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func newDiffStore(t *testing.T) (*checkpointStore, string) {
	t.Helper()
	setTestHome(t)
	workspace := t.TempDir()
	return newCheckpointStore(NewSessionId(), workspace), workspace
}

// setFiles sets each file under workspace to its content, deleting it for "".
func setFiles(t *testing.T, workspace string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(workspace, name)
		if content == "" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// startDiffTurn begins a checkpointed turn and writes files as the edit tools do, leaving it open.
func startDiffTurn(t *testing.T, store *checkpointStore, workspace, prompt string, files map[string]string) {
	t.Helper()
	if err := store.begin(prompt, "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	for name := range files {
		if err := store.beforeWrite(filepath.Join(workspace, name)); err != nil {
			t.Fatal(err)
		}
	}
	setFiles(t, workspace, files)
}

func runDiffTurn(t *testing.T, store *checkpointStore, workspace, prompt string, files map[string]string) {
	t.Helper()
	startDiffTurn(t, store, workspace, prompt, files)
	store.end()
}

func readDiff(t *testing.T, store *checkpointStore, workspace string) (serverapi.DiffSource, []serverapi.DiffTurn) {
	t.Helper()
	checkpoints, blobs, err := store.history()
	if err != nil {
		t.Fatal(err)
	}
	session, turns, err := checkpointDiffs(checkpoints, blobs, workspace)
	if err != nil {
		t.Fatal(err)
	}
	return session, turns
}

// fileLines names each file with its status, counts and changed lines.
func fileLines(files []serverapi.DiffFile) []string {
	var out []string
	for _, f := range files {
		parts := []string{fmt.Sprintf("%s %s +%d -%d", f.Path, f.Status, f.Added, f.Removed)}
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				if !strings.HasPrefix(l, " ") {
					parts = append(parts, l)
				}
			}
		}
		out = append(out, strings.Join(parts, " "))
	}
	return out
}

func assertFiles(t *testing.T, what string, got []serverapi.DiffFile, want ...string) {
	t.Helper()
	if lines := fileLines(got); !slices.Equal(lines, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, lines, want)
	}
}

func TestDiffTurnKeepsHowTheTurnLeftAFile(t *testing.T) {
	store, ws := newDiffStore(t)
	setFiles(t, ws, map[string]string{"a.txt": "one\n"})
	runDiffTurn(t, store, ws, "edit a", map[string]string{"a.txt": "two\n"})
	setFiles(t, ws, map[string]string{"a.txt": "three\n"})
	// A later turn saves the index again, which prunes blobs nothing references.
	runDiffTurn(t, store, ws, "add b", map[string]string{"b.txt": "b\n"})

	session, turns := readDiff(t, store, ws)
	if len(turns) != 2 || turns[1].Number != 1 {
		t.Fatalf("turns = %+v", turns)
	}
	assertFiles(t, "turn 1", turns[1].Diff.Files, "a.txt modified +1 -1 -one +two")
	assertFiles(t, "session", session.Files, "a.txt modified +1 -1 -one +three", "b.txt added +1 -0 +b")
}

func TestDiffSessionListsWhatDiffersFromBeforeTheSession(t *testing.T) {
	store, ws := newDiffStore(t)
	setFiles(t, ws, map[string]string{"keep.txt": "k\n", "gone.txt": "g\n", "back.txt": "x\n"})
	runDiffTurn(t, store, ws, "first", map[string]string{"keep.txt": "k2\n", "gone.txt": "", "back.txt": "y\n"})
	runDiffTurn(t, store, ws, "second", map[string]string{"new.txt": "n\n", "back.txt": "x\n"})

	session, _ := readDiff(t, store, ws)
	assertFiles(t, "session", session.Files,
		"gone.txt deleted +0 -1 -g",
		"keep.txt modified +1 -1 -k +k2",
		"new.txt added +1 -0 +n",
	)
}

func TestDiffListsTheNewestTurnsThatChangedFiles(t *testing.T) {
	store, ws := newDiffStore(t)
	runDiffTurn(t, store, ws, "only talk", nil)
	for i := range maxDiffTurns + 2 {
		runDiffTurn(t, store, ws, fmt.Sprintf("edit %d", i), map[string]string{"a.txt": fmt.Sprintf("%d\n", i)})
	}
	runDiffTurn(t, store, ws, "writes the same content", map[string]string{"a.txt": fmt.Sprintf("%d\n", maxDiffTurns+1)})

	_, turns := readDiff(t, store, ws)
	var numbers []int
	for _, turn := range turns {
		numbers = append(numbers, turn.Number)
	}
	// Turn 1 only talked, turns 2–13 edited, and turn 14 changed nothing.
	if want := []int{13, 12, 11, 10, 9, 8, 7, 6, 5, 4}; !slices.Equal(numbers, want) {
		t.Errorf("turn numbers = %v, want %v", numbers, want)
	}
	if turns[0].Prompt != "edit 11" {
		t.Errorf("newest turn's prompt = %q", turns[0].Prompt)
	}
}

// Past the turns /rewind keeps, Session still compares with how a file was before the session, and turns keep their numbers.
func TestDiffSessionOutlastsTrimmedTurns(t *testing.T) {
	store, ws := newDiffStore(t)
	setFiles(t, ws, map[string]string{"early.txt": "one\n"})
	runDiffTurn(t, store, ws, "first", map[string]string{"early.txt": "two\n"})
	for i := range maxCheckpoints {
		runDiffTurn(t, store, ws, "later", map[string]string{"a.txt": fmt.Sprintf("%d\n", i)})
	}
	runDiffTurn(t, store, ws, "last", map[string]string{"early.txt": "three\n"})

	session, turns := readDiff(t, store, ws)
	assertFiles(t, "session", session.Files, fmt.Sprintf("a.txt added +1 -0 +%d", maxCheckpoints-1), "early.txt modified +1 -1 -one +three")
	if turns[0].Number != maxCheckpoints+2 {
		t.Errorf("newest turn is T%d, want T%d", turns[0].Number, maxCheckpoints+2)
	}
}

// A turn that never recorded its end, such as one still running, ends where the next turn began, else at the file as it is now.
func TestDiffTurnWithoutARecordEndsWhereTheNextBegan(t *testing.T) {
	store, ws := newDiffStore(t)
	setFiles(t, ws, map[string]string{"a.txt": "one\n"})
	startDiffTurn(t, store, ws, "first", map[string]string{"a.txt": "two\n"})
	startDiffTurn(t, store, ws, "second", map[string]string{"a.txt": "three\n"})

	_, turns := readDiff(t, store, ws)
	if len(turns) != 2 {
		t.Fatalf("turns = %+v", turns)
	}
	assertFiles(t, "running turn", turns[0].Diff.Files, "a.txt modified +1 -1 -two +three")
	assertFiles(t, "earlier turn", turns[1].Diff.Files, "a.txt modified +1 -1 -one +two")
}

func TestDiffHunksNumberTheirLinesWithThreeLinesOfContext(t *testing.T) {
	var old []string
	for i := 1; i <= 20; i++ {
		old = append(old, fmt.Sprintf("line %d", i))
	}
	current := slices.Clone(old)
	current[4] = "line five"
	current = slices.Insert(current, 15, "inserted")

	hunks, added, removed := diffHunks(old, current)
	want := []serverapi.DiffHunk{
		{OldStart: 2, NewStart: 2, Lines: []string{" line 2", " line 3", " line 4", "-line 5", "+line five", " line 6", " line 7", " line 8"}},
		{OldStart: 13, NewStart: 13, Lines: []string{" line 13", " line 14", " line 15", "+inserted", " line 16", " line 17", " line 18"}},
	}
	if fmt.Sprint(hunks) != fmt.Sprint(want) || added != 2 || removed != 1 {
		t.Errorf("hunks = %+v (+%d -%d)\nwant %+v (+2 -1)", hunks, added, removed, want)
	}
}

func TestDiffListsBinaryAndLargeFilesWithoutLines(t *testing.T) {
	binary, _ := fileDiff("img.png", fileVersion{exists: true, data: []byte("a\x00b")}, fileVersion{exists: true, data: []byte("a\x00c")})
	large, _ := fileDiff("big.log", fileVersion{exists: true, data: []byte("a")}, fileVersion{exists: true, large: true})
	if !binary.Binary || binary.Hunks != nil || !large.Large || large.Hunks != nil {
		t.Errorf("binary = %+v, large = %+v", binary, large)
	}
}

func TestDiffReadsCRLFAsLF(t *testing.T) {
	f, _ := fileDiff("a.txt", fileVersion{exists: true, data: []byte("a\nb\n")}, fileVersion{exists: true, data: []byte("a\r\nc\r\n")})
	assertFiles(t, "a.txt", []serverapi.DiffFile{f}, "a.txt modified +1 -1 -b +c")
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func TestDiffUncommittedIsNilOutsideAGitRepository(t *testing.T) {
	if got := uncommittedDiff(t.Context(), t.TempDir()); got != nil {
		t.Errorf("uncommitted = %+v, want nil", got)
	}
}

func TestDiffUncommittedListsEveryKindOfChange(t *testing.T) {
	ws := t.TempDir()
	gitInit(t, ws)
	if err := os.Mkdir(filepath.Join(ws, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	setFiles(t, ws, map[string]string{"edited.txt": "old\n", "removed.txt": "r\n", "same.txt": "s\n", "folder/inner.txt": "i\n"})
	git(t, ws, "add", ".")
	git(t, ws, "commit", "-qm", "files")
	if err := os.RemoveAll(filepath.Join(ws, "folder")); err != nil {
		t.Fatal(err)
	}
	setFiles(t, ws, map[string]string{"edited.txt": "new\n", "removed.txt": "", "staged.txt": "st\n", "untracked file.txt": "u\n", "folder": "f\n"})
	git(t, ws, "add", "staged.txt")
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}

	got := uncommittedDiff(t.Context(), filepath.Join(ws, "sub"))
	if got == nil || got.Error != "" {
		t.Fatalf("uncommitted = %+v", got)
	}
	assertFiles(t, "uncommitted", got.Files,
		"edited.txt modified +1 -1 -old +new",
		"folder added +1 -0 +f",
		"folder/inner.txt deleted +0 -1 -i",
		"removed.txt deleted +0 -1 -r",
		"staged.txt added +1 -0 +st",
		"untracked file.txt added +1 -0 +u",
	)
}

func TestDiffUncommittedInARepositoryWithNoCommits(t *testing.T) {
	ws := t.TempDir()
	git(t, ws, "init", "-q")
	setFiles(t, ws, map[string]string{"first.txt": "f\n"})
	git(t, ws, "add", "first.txt")

	got := uncommittedDiff(t.Context(), ws)
	if got == nil || got.Error != "" {
		t.Fatalf("uncommitted = %+v", got)
	}
	assertFiles(t, "uncommitted", got.Files, "first.txt added +1 -0 +f")
}

func TestDiffRootGitlinkUpdate(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	gitInit(t, ws)
	// The worktree only has the uninitialized directory. The root index owns both gitlink values.
	if err := os.Mkdir(filepath.Join(ws, "dependency"), 0o700); err != nil {
		t.Fatal(err)
	}
	n := len(runGit(t, ws, "rev-parse", "HEAD"))
	old, next := strings.Repeat("1", n), strings.Repeat("2", n)
	git(t, ws, "update-index", "--add", "--cacheinfo", "160000,"+old+",dependency")
	git(t, ws, "commit", "-qm", "record dependency")
	git(t, ws, "update-index", "--cacheinfo", "160000,"+next+",dependency")

	got := uncommittedDiff(t.Context(), ws)
	if got == nil || got.Error != "" {
		t.Fatalf("uncommitted = %+v", got)
	}
	assertFiles(t, "gitlink", got.Files, "dependency modified +1 -1 -Subproject commit "+old+" +Subproject commit "+next)
}

func TestDiffTrackedFolderReplacedByALink(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	gitInit(t, ws)
	writeTestFile(t, filepath.Join(ws, "vendor", "lib.txt"), "tracked\n")
	git(t, ws, "add", "vendor")
	git(t, ws, "commit", "-qm", "vendor")
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "lib.txt"), "outside\n")
	if err := os.RemoveAll(filepath.Join(ws, "vendor")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "vendor")); err != nil {
		t.Fatal(err)
	}
	got := uncommittedDiff(t.Context(), ws)
	if got == nil || got.Error != "" {
		t.Fatalf("uncommitted = %+v", got)
	}
	assertFiles(t, "uncommitted", got.Files, "vendor/lib.txt deleted +0 -1 -tracked")
}

func TestDiffUnavailableCommittedBlob(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	gitInit(t, ws)
	setFiles(t, ws, map[string]string{"notes": "before\n"})
	git(t, ws, "add", "notes")
	git(t, ws, "commit", "-qm", "notes")
	oid := runGit(t, ws, "rev-parse", "HEAD:notes")
	git(t, ws, "rm", "-q", "notes")
	if err := os.Remove(filepath.Join(ws, ".git", "objects", oid[:2], oid[2:])); err != nil {
		t.Fatal(err)
	}
	setFiles(t, ws, map[string]string{"notes": "after\n"})
	got := uncommittedDiff(t.Context(), ws)
	if got == nil || !strings.Contains(got.Error, `committed blob unavailable for "notes"`) || len(got.Files) != 0 {
		t.Fatalf("uncommitted = %+v, want an unavailable blob rather than an added file", got)
	}
}

// A client without the panel, such as the web app, gets the files the panel lists.
func TestDiffCommandListsTheChangedFiles(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	gitInit(t, ws)
	a := NewAgent(AgentConfig{Model: "glm-4.6", Workspace: ws, SessionId: NewSessionId(), Mode: permissions.ModeAcceptEdits})
	runDiffTurn(t, a.checkpoints, ws, "add a", map[string]string{"a.txt": "a\n"})

	out, err := a.HandleSlashCommand(t.Context(), "diff", "")
	if err != nil {
		t.Fatal(err)
	}
	want := "This session's changes:\n  a.txt  new +1\n\nUncommitted changes:\n  a.txt  new +1"
	if out != want {
		t.Errorf("/diff = %q, want %q", out, want)
	}
}
