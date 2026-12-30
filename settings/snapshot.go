package settings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/regularfile"
)

// StaleError is why a settings file that is there couldn't be read. It comes with what this process last read from the file. A caller that applies settings uses that, as going on without the file would drop its deny rules. One that writes the file must not.
type StaleError struct {
	Err error
	// Uncovered says that the approval covers something else than this content, so of it only what takes access away applies.
	Uncovered bool
	// StandsIn says that this is the content of the file that stands in for the one that can't be read, which wasn't there when piko last looked.
	StandsIn bool
}

func (e *StaleError) Error() string { return e.Err.Error() }

func (e *StaleError) Unwrap() error { return e.Err }

// UserFile is a settings file of the user's own as it was read. Err is a StaleError when Data is what was last read from it.
type UserFile struct {
	Source string
	Data   []byte
	Err    error
}

// Snapshot is the settings files for a workspace, all read at one moment: the user's own, and every file the approval of the workspace covers. The approval is checked against the very bytes that apply, so an edit made meanwhile changes neither.
type Snapshot struct {
	// User is code.json, or what stands in for it.
	User UserFile
	// AgentsDir is the user's settings file that other tools share.
	AgentsDir UserFile

	workspace string
	local     string // where the workspace's settings.local.json is
	localErr  error  // why that is only where it was last found, or a guess
	code      CodeSettings
	codeErr   error
	settings  map[string]readResult
	files     map[string]coveredFile
	paths     []string // of files, in the order the digest takes them
	unread    []error
	digest    string // "" when nobody can have approved the files
	// declined says that the user declined some files since these could all be read. It may be what these hold now, so nothing in them is approved.
	declined bool
	tooLarge map[string]bool
}

type readResult struct {
	data []byte
	err  error
}

// coveredFile is what the approval covers of a file.
type coveredFile struct {
	// sum is of what the digest holds of the file. It is zero, which no file has, when that isn't known.
	sum [sha256.Size]byte
	// linked says that this is where a link leads, whatever the file there holds.
	linked bool
}

// lastFile is what this process last read or wrote of a file.
type lastFile struct {
	coveredFile
	version os.FileInfo
	// data is nil for a command, an agent or a skill, as a repository can hold any amount of those.
	data    []byte
	refused error
}

// lastWhole is the last snapshot of a workspace that had every file.
type lastWhole struct {
	digest string
	files  map[string]coveredFile
	// answers are all the user had given by then, for any workspace.
	answers map[string]bool
}

var (
	lastFiles  sync.Map // of a path's lastFile
	lastWholes sync.Map // of a workspace's lastWhole
	// waitedOut has the paths that were waited for as long as piko waits, and not read since.
	waitedOut sync.Map
)

func last[T any](of *sync.Map, key string) (value T, ok bool) {
	v, _ := of.Load(filepath.Clean(key))
	value, ok = v.(T)
	return value, ok
}

func remember(path string, c content) {
	waitedOut.Delete(filepath.Clean(path))
	lastFiles.Store(filepath.Clean(path), lastFile{coveredFile: c.covered(), version: c.version, data: c.data, refused: c.refused})
}

// rememberWritten has data, which piko wrote to path, count as read from it.
func rememberWritten(path string, data []byte) {
	version, _ := os.Lstat(path)
	remember(path, content{head: sizeHead(len(data)), data: data, version: version})
}

func forget(path string) { lastFiles.Delete(filepath.Clean(path)) }

// ReadSnapshot reads the settings files for a workspace. It waits for the files another program holds until ctx is done, and for a minute at most in all.
func ReadSnapshot(ctx context.Context, workspace string) *Snapshot {
	return settle(ctx, true, func(p *pass) *Snapshot { return p.snapshot(workspace) })
}

// RecentSnapshot is ReadSnapshot for a caller that can't afford to wait: a held file is as this process last read it, and only one it never read is waited for, once.
func RecentSnapshot(ctx context.Context, workspace string) *Snapshot {
	return settle(ctx, false, func(p *pass) *Snapshot { return p.snapshot(workspace) })
}

// errHeld is why a file isn't read while another program has a lease on it, as a file server takes for a client.
var errHeld = errors.New("another program is holding it")

// pass reads files without waiting, so that all it reads is of one moment, and notes the held ones to wait for.
type pass struct {
	// fresh also waits for a file that was read before.
	fresh bool
	held  []string
}

// settle returns what read does once no file it waits for is held, or ctx is done. It reads everything again after each wait, as any of the files may have changed meanwhile.
func settle[T any](caller context.Context, fresh bool, read func(p *pass) T) T {
	ctx, cancel := context.WithTimeout(caller, time.Minute)
	defer cancel()
	for {
		p := &pass{fresh: fresh}
		got := read(p)
		if len(p.held) == 0 {
			return got
		}
		if ctx.Err() != nil {
			if caller.Err() == nil {
				for _, path := range p.held {
					waitedOut.Store(filepath.Clean(path), true)
				}
			}
			return got
		}
		if f, err := openFile(ctx, p.held[0]); err == nil {
			f.Close()
		}
	}
}

// noteHeld has the file that err says is held waited for, unless what was last read of it will do.
func (p *pass) noteHeld(err error, known bool) {
	file, ok := errors.AsType[*fs.PathError](err)
	if !ok || !errors.Is(err, errHeld) {
		return
	}
	if _, waited := waitedOut.Load(filepath.Clean(file.Path)); p.fresh || !known && !waited {
		p.held = append(p.held, file.Path)
	}
}

// openFile opens path once no other program holds it. With regularfile.NoWait it fails with errHeld instead of waiting.
func openFile(ctx context.Context, path string) (*os.File, error) {
	f, err := regularfile.OpenUnchecked(ctx, func(flag int) (*os.File, error) { return os.OpenFile(path, flag, 0) })
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
		return nil, &fs.PathError{Op: "open", Path: path, Err: errHeld}
	}
	return f, err
}

func readRegular(path string) ([]byte, error) {
	f, err := openFile(regularfile.NoWait, path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// isMissing tells a file that isn't there, or whose folder is a file, from one that can't be read.
func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// cantTell tells an error that leaves open what is at a path from one that answers it, as a link that leads nowhere does.
func cantTell(err error) bool {
	_, ok := errors.AsType[*fs.PathError](err)
	return ok && !isMissing(err) && !errors.Is(err, syscall.ELOOP)
}

// userFile reads a settings file of the user's own. What isn't a regular file is read as ever, though that can wait.
func (p *pass) userFile(path string) ([]byte, error) {
	read := os.ReadFile
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		read = readRegular
	}
	data, err := read(path)
	switch {
	case err == nil:
		rememberWritten(path, data)
		return data, nil
	case isMissing(err):
		forget(path)
		return nil, err
	}
	was, known := last[lastFile](&lastFiles, path)
	p.noteHeld(err, known)
	if known {
		return was.data, &StaleError{Err: err}
	}
	return nil, err
}

// content is what one file of a workspace holds.
type content struct {
	// head is what the digest holds of the file ahead of data, or in place of it.
	head    string
	data    []byte
	linked  bool
	refused error // why nothing in the file applies
	version os.FileInfo
}

func (c content) covered() coveredFile {
	h := sha256.New()
	c.writeTo(h, "")
	return coveredFile{[sha256.Size]byte(h.Sum(nil)), c.linked}
}

func (c content) writeTo(w io.Writer, key string) {
	fmt.Fprintf(w, "%s\x00%s", key, c.head)
	_, _ = w.Write(c.data)
}

func sizeHead(size int) string { return fmt.Sprintf("%d\x00", size) }

var errChanged = errors.New("it changed while being read")

// readContent reads a file of a workspace, which must lie within boundary. An err is one that can't be read, or isn't there.
func readContent(path, boundary string) (content, error) {
	for tries := 1; ; tries++ {
		c, err := tryContent(path, boundary)
		if !errors.Is(err, errChanged) || tries == 3 {
			return c, err
		}
	}
}

func tryContent(path, boundary string) (content, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return content{}, err
	}
	notRegular := fmt.Errorf("%s is not a regular file", path)
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		return content{head: "symlink\x00" + target + "\x00", linked: true, refused: notRegular, version: info}, err
	}
	if !info.Mode().IsRegular() {
		return content{head: fmt.Sprintf("mode\x00%d\x00", info.Mode()), refused: notRegular, version: info}, nil
	}
	// A folder that is a link leaves the file itself regular.
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return content{}, err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil || !settingsPathWithin(boundary, resolved) {
		return content{head: "outside-boundary\x00", linked: true, refused: fmt.Errorf("%s resolves to %s, outside %s", path, resolved, boundary), version: info}, nil
	}
	resolvedInfo, err := os.Stat(resolved)
	if err != nil {
		return content{}, err
	}
	if !resolvedInfo.Mode().IsRegular() {
		return content{head: "not-regular\x00", refused: notRegular, version: info}, nil
	}
	limit, tooLarge := int64(MaxCoveredFileBytes), "oversized"
	if isWorkspaceSkillDefinition(path) {
		limit, tooLarge = maxWorkspaceSkillFileBytes, "oversized-skill"
	}
	oversized := func(size int64) (content, error) {
		return content{head: fmt.Sprintf("%d\x00%s\x00", size, tooLarge), refused: &TooLargeError{path, limit}, version: info}, nil
	}
	if resolvedInfo.Size() > limit {
		return oversized(resolvedInfo.Size())
	}
	// Opened so that a pipe swapped in after the stat cannot hang the read; SameFile rejects the swap.
	f, err := openFile(regularfile.NoWait, resolved)
	if err != nil {
		return content{}, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return content{}, err
	}
	if opened.Size() > limit {
		return oversized(opened.Size())
	}
	data, err := readWhole(f, opened.Size())
	if err != nil {
		return content{}, &fs.PathError{Op: "read", Path: path, Err: err}
	}
	after, err := f.Stat()
	switch {
	case err != nil:
		return content{}, err
	case !os.SameFile(resolvedInfo, opened) || !sameVersion(opened, after):
		return content{}, &fs.PathError{Op: "read", Path: path, Err: errChanged}
	}
	return content{head: sizeHead(len(data)), data: data, version: after}, nil
}

// readWhole reads r, which must hold just size bytes.
func readWhole(r io.Reader, size int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, size+1))
	if err == nil && int64(len(data)) != size {
		err = errChanged
	}
	return data, err
}

func sameVersion(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// seemsUnchanged reports whether path is still at version, as far as it can be looked at.
func seemsUnchanged(path string, version os.FileInfo) bool {
	now, err := os.Lstat(path)
	return err != nil || version != nil && sameVersion(version, now)
}

func (p *pass) snapshot(workspace string) *Snapshot {
	s := &Snapshot{workspace: workspace, settings: map[string]readResult{}, files: map[string]coveredFile{}, tooLarge: map[string]bool{}}
	s.User = p.code()
	s.code, s.codeErr = decodeUserFile(s.User)
	if path, err := configdirs.UserSettings(); err == nil {
		data, err := p.userFile(path)
		s.AgentsDir = UserFile{path, data, err}
	}

	root, err := p.localSettingsRoot(workspace)
	s.local, s.localErr = filepath.Join(root, ".agents", localSettingsFileName), err
	boundary := workspaceTrustBoundary(workspace)
	h := sha256.New()
	mcp, project, local := s.SettingsPaths()
	for _, path := range []string{mcp, project, local} {
		within := boundary
		if path == local {
			within = localSettingsBoundary(local)
		}
		s.settings[path] = s.takeSettings(p, h, path, within)
	}
	whole, _ := last[lastWhole](&lastWholes, workspace)
	definitions, unlisted := workspaceDefinitions(workspace, whole.files)
	s.unread = append(s.unread, unlisted...)
	for _, path := range definitions {
		s.takeDefinition(p, h, path, boundary)
	}
	switch {
	case len(s.unread) == 0:
		s.digest = hex.EncodeToString(h.Sum(nil))
		lastWholes.Store(filepath.Clean(workspace), lastWhole{s.digest, s.files, s.code.WorkspaceSettingsTrust})
	case whole.digest != "" && declinedSince(whole.answers, s.code.WorkspaceSettingsTrust):
		s.declined = true
	case maps.Equal(s.files, whole.files):
		// Every file is, or was last read, just as that digest has it.
		s.digest = whole.digest
	}
	return s
}

func declinedSince(before, now map[string]bool) bool {
	for digest, allow := range now {
		if was, answered := before[digest]; !allow && (was || !answered) {
			return true
		}
	}
	return false
}

// takeSettings reads a settings file into the snapshot and the digest h.
func (s *Snapshot) takeSettings(p *pass, h hash.Hash, path, boundary string) readResult {
	c, err := readContent(path, boundary)
	if err != nil && !cantTell(err) {
		forget(path)
		return readResult{err: err}
	}
	was, known := last[lastFile](&lastFiles, path)
	if err != nil {
		s.coverUnread(p, path, was, known, err)
		switch {
		case !known:
			return readResult{err: err}
		case was.refused != nil:
			return readResult{err: was.refused}
		}
		return readResult{was.data, &StaleError{Err: err}}
	}
	if !c.version.Mode().IsRegular() {
		// A link, or no file at all, is no part of what the user is asked about, as it never applies.
		forget(path)
		return readResult{err: c.refused}
	}
	s.take(h, path, c)
	if s.tooLarge[path] && known && was.refused == nil {
		return readResult{was.data, &StaleError{Err: c.refused, Uncovered: true}}
	}
	remember(path, c)
	return readResult{c.data, c.refused}
}

// takeDefinition reads a command, an agent or a skill into the digest h.
func (s *Snapshot) takeDefinition(p *pass, h hash.Hash, path, boundary string) {
	c, err := readContent(path, boundary)
	if err != nil && !cantTell(err) {
		forget(path)
		return
	}
	if err != nil {
		was, known := last[lastFile](&lastFiles, path)
		s.coverUnread(p, path, was, known, err)
		return
	}
	s.take(h, path, c)
	waitedOut.Delete(filepath.Clean(path))
	lastFiles.Store(filepath.Clean(path), lastFile{coveredFile: c.covered(), version: c.version})
}

func (s *Snapshot) take(h hash.Hash, path string, c content) {
	c.writeTo(h, s.key(path))
	s.cover(path, c.covered())
	_, s.tooLarge[path] = errors.AsType[*TooLargeError](c.refused)
}

func (s *Snapshot) cover(path string, f coveredFile) {
	s.files[path] = f
	s.paths = append(s.paths, path)
}

// coverUnread takes a file that can't be read as it was last read, unless it seems to have changed since.
func (s *Snapshot) coverUnread(p *pass, path string, was lastFile, known bool, err error) {
	s.unread = append(s.unread, err)
	p.noteHeld(err, known)
	_, statErr := os.Lstat(path)
	switch {
	case known && seemsUnchanged(path, was.version):
		s.cover(path, was.coveredFile)
	case known || statErr == nil:
		s.cover(path, coveredFile{})
	}
}

// key names a file in the digest by its place in the workspace. It isn't the bare name, or a repository could `git mv` a slash command into the agents folder, making it an agent the model can start, with no new question. It isn't the full path either, so an approval carries to a worktree of the same repository.
func (s *Snapshot) key(path string) string {
	if path == s.local {
		return ".agents/" + localSettingsFileName
	}
	if rel, err := filepath.Rel(s.workspace, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

// Workspace is the folder whose settings files these are.
func (s *Snapshot) Workspace() string { return s.workspace }

// Paths are the files the approval covers, the settings files first.
func (s *Snapshot) Paths() []string { return s.paths }

// TooLarge reports whether nothing in the file at path applies because of its size.
func (s *Snapshot) TooLarge(path string) bool { return s.tooLarge[path] }

// Code is the user's own settings.
func (s *Snapshot) Code() CodeSettings { return s.code }

// SettingsPaths are where the workspace's settings files are, whether or not they exist: .mcp.json, settings.json and settings.local.json.
func (s *Snapshot) SettingsPaths() (mcp, project, local string) {
	return filepath.Join(s.workspace, ".mcp.json"), filepath.Join(s.workspace, ".agents", "settings.json"), s.local
}

// LocalUnsure is why settings.local.json may be somewhere else than SettingsPaths says: the .git that tells can't be read.
func (s *Snapshot) LocalUnsure() error { return s.localErr }

// Settings is the content of one of the SettingsPaths. For a file that can't be read, that is what this process last read from it, with a StaleError.
func (s *Snapshot) Settings(path string) ([]byte, error) {
	f := s.settings[path]
	return f.data, f.err
}

// Approved reports whether the user approved exactly these files.
func (s *Snapshot) Approved() bool { return s.approvedBy(s.code) }

func (s *Snapshot) approvedBy(c CodeSettings) bool {
	return len(s.files) > 0 && c.WorkspaceSettingsTrust[s.digest]
}

// Unapproved reports whether there are files the user would have to approve.
func (s *Snapshot) Unapproved() bool { return len(s.files) > 0 && !s.Approved() }

// Decided reports whether the user already answered for exactly these files, either way, or there are none to ask about.
func (s *Snapshot) Decided() bool { return s.decidedBy(s.code) }

func (s *Snapshot) decidedBy(c CodeSettings) bool {
	_, ok := c.WorkspaceSettingsTrust[s.digest]
	return ok || s.declined || len(s.files) == 0
}

// Unread are the reasons why the snapshot can't tell what the user decided, or be decided on: files that are there, or may be, can't be read.
func (s *Snapshot) Unread() error {
	if cantTell(s.codeErr) {
		return errors.Join(append([]error{s.codeErr}, s.unread...)...)
	}
	return errors.Join(s.unread...)
}

// SaveAnswer records whether these files may apply. It fails when not all of them could be read, as nobody has seen what they hold.
func (s *Snapshot) SaveAnswer(allow bool) error {
	if len(s.unread) > 0 || len(s.files) == 0 {
		return errors.Join(s.unread...)
	}
	return updateCodeIf(s.answer(allow))
}

func (s *Snapshot) answer(allow bool) func(*CodeSettings) bool {
	return func(c *CodeSettings) bool {
		if c.WorkspaceSettingsTrust == nil {
			c.WorkspaceSettingsTrust = map[string]bool{}
		}
		c.WorkspaceSettingsTrust[s.digest] = allow
		return true
	}
}

// Covers reports whether these files hold data as the command, agent or skill at path. Of one that is reached through a link, they hold only where that leads.
func (s *Snapshot) Covers(path string, data []byte) bool {
	f, ok := s.files[path]
	return ok && (f.linked || f == content{head: sizeHead(len(data)), data: data}.covered())
}

// Definitions are the commands, agents and skills in a workspace's own files. The zero value has none.
type Definitions struct {
	Workspace string
	// checked is what each must still be to apply; nil for ones that apply as they are found.
	checked *Snapshot
}

// DefinitionsIn are the definitions in workspace as they are found, for a session that reads again what the user approved before.
func DefinitionsIn(workspace string) Definitions { return Definitions{Workspace: workspace} }

// Definitions are the approved definitions of these files, none of one that has changed since, and none at all unless the user approved the files.
func (s *Snapshot) Definitions() Definitions {
	if !s.Approved() {
		return Definitions{}
	}
	return Definitions{s.workspace, s}
}

// Hold reports whether data, read from the command, agent or skill at path, is one of the definitions.
func (d Definitions) Hold(path string, data []byte) bool {
	return d.checked == nil || d.checked.Covers(path, data)
}

// TooLargeError is why piko applies nothing of a file.
type TooLargeError struct {
	Path  string
	Limit int64
}

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("%s is larger than the %d bytes pw reads from it", e.Path, e.Limit)
}

// ReadDefinition reads the command or agent at path, up to the size an approval covers.
func ReadDefinition(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxCoveredFileBytes+1))
	if err == nil && len(data) > MaxCoveredFileBytes {
		return nil, &TooLargeError{path, MaxCoveredFileBytes}
	}
	return data, err
}
