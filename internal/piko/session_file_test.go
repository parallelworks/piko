package piko

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

const (
	notLinkedDetail  = "only files in the session's workspace, or that its replies link to"
	deniedDetail     = "the session does not allow previewing this file"
	privateKeyDetail = "private keys cannot be previewed"
)

type sessionFileFixture struct {
	t         *testing.T
	handler   http.Handler
	id        string
	agent     *Agent
	home      string
	workspace string
}

// newSessionFileFixture starts a session in the folder at workspace under a home of its own, or in that home for "".
func newSessionFileFixture(t *testing.T, workspace string) *sessionFileFixture {
	t.Helper()
	s := newRoutesTestServer(t)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	home = fspath.Canonicalize(home)
	workspace = filepath.Join(home, workspace)
	require.NoError(t, os.MkdirAll(workspace, 0o755))
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: workspace, Model: "o:p/m", RemoteControl: new(true)}, false, false)
	require.NoError(t, err)
	return &sessionFileFixture{t: t, handler: s.handler(), id: id, agent: ls.agent, home: home, workspace: workspace}
}

func (f *sessionFileFixture) reply(text string) {
	f.agent.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: text})
}

func (f *sessionFileFixture) link(path string) {
	f.reply("[file](<" + filepath.ToSlash(path) + ">)")
}

func (f *sessionFileFixture) get(path string, header ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequestWithContext(f.t.Context(), http.MethodGet, "/v1/sessions/"+f.id+"/file?"+url.Values{"path": {path}}.Encode(), nil)
	req.Header.Set(serverapi.UserHeader, "alice")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, req)
	return out
}

func (f *sessionFileFixture) serves(path, content string) {
	f.t.Helper()
	out := f.get(path)
	require.Equal(f.t, http.StatusOK, out.Code, "%s: %s", path, out.Body.String())
	require.Equal(f.t, content, out.Body.String())
}

func (f *sessionFileFixture) refuses(path string, status int, detail string) {
	f.t.Helper()
	out := f.get(path)
	require.Equal(f.t, status, out.Code, "%s: %s", path, out.Body.String())
	require.Contains(f.t, out.Body.String(), detail, path)
}

func TestSessionFileServesWorkspaceBytes(t *testing.T) {
	f := newSessionFileFixture(t, "project")
	sheet := "PK\x03\x04\x00\xff spreadsheet"
	testhome.WriteFile(t, filepath.Join(f.workspace, "out", "Plan 100%.xlsx"), sheet)
	testhome.WriteFile(t, filepath.Join(f.workspace, "large.log"), strings.Repeat("x", maxWorkspacePreviewBytes*2))

	f.serves("out/Plan 100%.xlsx", sheet)
	header := f.get("out/Plan 100%.xlsx").Header()
	require.Equal(t, "application/octet-stream", header.Get("Content-Type"))
	require.Equal(t, "nosniff", header.Get("X-Content-Type-Options"))
	require.Equal(t, "no-store", header.Get("Cache-Control"))

	// Its absolute path names the same file, with no reply linking to it.
	f.serves(filepath.Join(f.workspace, "out", "Plan 100%.xlsx"), sheet)
	require.Equal(t, maxWorkspacePreviewBytes*2, f.get("large.log").Body.Len())

	// The tunnel's compression must not touch a range, which counts the file's own bytes.
	part := f.get("large.log", "Range", "bytes=5-9", "Accept-Encoding", "gzip")
	require.Equal(t, http.StatusPartialContent, part.Code)
	require.Equal(t, "xxxxx", part.Body.String())
	require.Empty(t, part.Header().Get("Content-Encoding"))
	require.Equal(t, "bytes 5-9/524288", part.Header().Get("Content-Range"))
}

func TestSessionFileHoldsWorkspaceFilesToThePreviewRules(t *testing.T) {
	f := newSessionFileFixture(t, "project")
	for name, content := range map[string]string{
		".env": "TOKEN=x", ".git/config": "[remote]", "keys/id_ed25519": "x", "app/release.keystore": "x", "private.bin": "x",
	} {
		testhome.WriteFile(t, filepath.Join(f.workspace, filepath.FromSlash(name)), content)
	}
	f.agent.engine.SetRules([]permissions.Rule{denyRule("ReadFile(private.bin)")})
	for _, name := range []string{".env", ".git/config", "keys/id_ed25519", "app/release.keystore", "private.bin"} {
		f.refuses(name, http.StatusForbidden, deniedDetail)
		// A link gives a workspace file no more reach than it has by itself.
		absolute := filepath.Join(f.workspace, filepath.FromSlash(name))
		f.link(absolute)
		f.refuses(absolute, http.StatusForbidden, deniedDetail)
	}
	f.refuses("missing.xlsx", http.StatusNotFound, "")
	f.refuses("keys", http.StatusNotFound, "")
	f.refuses("../outside.xlsx", http.StatusUnprocessableEntity, "")
}

func TestSessionFileFindsPrivateKeys(t *testing.T) {
	f := newSessionFileFixture(t, "project")
	pem := "-----BEGIN OPENSSH PRIVATE KEY-----\n"
	utf16 := "\xff\xfe" + strings.Join(strings.Split(pem, ""), "\x00") + "\x00"
	for name, content := range map[string]string{
		"start.txt": pem,
		// Past what a preview reads, and after a line longer than the scan's buffer.
		"end.log":       strings.Repeat("a line of a log\n", maxWorkspacePreviewBytes/8) + strings.Repeat("x", 200<<10) + "\n" + pem,
		"utf16.txt":     utf16,
		"utf16-end.txt": "\xff\xfe" + strings.Repeat("a\x00\n\x00", maxWorkspacePreviewBytes) + utf16[2:],
		"mark.txt":      "\ufeff" + pem,
		"zero.log":      "\x00\n" + strings.Repeat("a line of a log\n", maxWorkspacePreviewBytes/8) + pem,
		// Opens as a bitmap does.
		"notes.txt":  "BMC host key:\n" + pem,
		"store.data": "\xfe\xed\xfe\xed\x00\x00\x00\x02",
	} {
		testhome.WriteFile(t, filepath.Join(f.workspace, name), content)
		f.refuses(name, http.StatusForbidden, privateKeyDetail)
	}
	mention := strings.Repeat("x", 64<<10) + strings.TrimSpace(pem) + "\n"
	testhome.WriteFile(t, filepath.Join(f.workspace, "mention.txt"), mention)
	f.serves("mention.txt", mention)
}

func TestSessionFileOpensOnlyLinkedFilesElsewhere(t *testing.T) {
	f := newSessionFileFixture(t, "project")
	sheet := filepath.Join(f.home, "Downloads", "Mac Purchase Plan.xlsx")
	testhome.WriteFile(t, sheet, "sheet")
	other := filepath.Join(f.home, "Downloads", "other.xlsx")
	testhome.WriteFile(t, other, "other")

	f.refuses(sheet, http.StatusForbidden, notLinkedDetail)
	// Whether an unlinked file exists stays unsaid.
	require.Equal(t, f.get(sheet).Body.String(), f.get(filepath.Join(f.home, "Downloads", "missing.xlsx")).Body.String())

	// Naming the file, or a link in what the person or a tool wrote, isn't a reply linking to it.
	link := "[Open](" + strings.ReplaceAll(filepath.ToSlash(sheet), " ", "%20") + ")"
	f.reply("Saved to `" + sheet + "`, as in `" + link + "`.")
	f.agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: link})
	f.agent.appendMessage(parallelworks.ChatMessage{Role: "tool", Content: link})
	f.refuses(sheet, http.StatusForbidden, notLinkedDetail)

	f.reply("Done. " + link + " is in your Downloads folder.")
	f.serves(sheet, "sheet")
	f.serves("~/Downloads/Mac Purchase Plan.xlsx", "sheet")
	f.refuses(other, http.StatusForbidden, notLinkedDetail)

	require.NoError(t, os.Remove(sheet))
	f.refuses(sheet, http.StatusNotFound, "")

	f.agent.SetRemoteControl(false)
	require.Equal(t, http.StatusForbidden, f.get("anything").Code)
}

func TestSessionFileRefusesLinkedPrivateFiles(t *testing.T) {
	f := newSessionFileFixture(t, "project")
	f.agent.engine.SetRules([]permissions.Rule{denyRule("ReadFile(~/Documents/private/**)"), askRule("ReadFile(~/Documents/ask.txt)")})
	refused := []string{
		".ssh/config", ".aws/credentials", ".config/gh/hosts.yml", ".local/state/pw/session.jsonl", "repo/.git/config",
		"google/gcloud/credentials.db", "keys/server.pem", "keys/id_rsa", "Documents/private/a.txt", "Documents/ask.txt",
	}
	if runtime.GOOS == "darwin" {
		refused = append(refused, "Library/Keychains/login.keychain-db")
	}
	for _, name := range refused {
		path := filepath.Join(f.home, filepath.FromSlash(name))
		testhome.WriteFile(t, path, "secret")
		f.refuses(path, http.StatusForbidden, notLinkedDetail)
		f.link(path)
		f.refuses(path, http.StatusForbidden, deniedDetail)
	}
	key := filepath.Join(f.home, "Documents", "notes.txt")
	testhome.WriteFile(t, key, "-----BEGIN RSA PRIVATE KEY-----\n")
	f.link(key)
	f.refuses(key, http.StatusForbidden, privateKeyDetail)

	// A link to an innocent name must not carry a file the rules hide.
	alias := filepath.Join(f.home, "Documents", "alias.txt")
	if err := os.Symlink(filepath.Join(f.home, ".ssh", "config"), alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	f.link(alias)
	f.refuses(alias, http.StatusForbidden, deniedDetail)
}

// A session started in the home folder has every file of the person's in its workspace.
func TestSessionFileKeepsSystemFoldersOutOfAHomeWorkspace(t *testing.T) {
	private := map[string]string{"darwin": "Library/Keychains/login.keychain-db", "linux": "snap/browser/common/logins.db", "windows": "AppData/Local/logins.db"}[runtime.GOOS]
	if private == "" {
		t.Skip("no private folder is known for this system")
	}
	f := newSessionFileFixture(t, "")
	testhome.WriteFile(t, filepath.Join(f.home, filepath.FromSlash(private)), "secret")
	testhome.WriteFile(t, filepath.Join(f.home, "Downloads", "plan.xlsx"), "sheet")
	f.refuses(private, http.StatusForbidden, deniedDetail)
	f.refuses(filepath.Join(f.home, filepath.FromSlash(private)), http.StatusForbidden, deniedDetail)
	f.serves("Downloads/plan.xlsx", "sheet")

	// One started inside such a folder was given it.
	in := newSessionFileFixture(t, filepath.Dir(filepath.FromSlash(private)))
	testhome.WriteFile(t, filepath.Join(in.workspace, "notes.txt"), "notes")
	in.serves("notes.txt", "notes")
}

func TestSessionFileReadsOtherSpellingsOfAPathAsOne(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS has firmlinks")
	}
	f := newSessionFileFixture(t, "project")
	const dataVolume = "/System/Volumes/Data"
	keychain := filepath.Join(f.home, "Library", "Keychains", "login.keychain-db")
	store := filepath.Join(f.home, "Documents", "release.jks")
	env := filepath.Join(f.workspace, ".env")
	source := filepath.Join(f.workspace, "main.go")
	for _, path := range []string{keychain, store, env, source, filepath.Join(f.workspace, "keys", "release.jks")} {
		testhome.WriteFile(t, path, "content")
	}
	if _, err := os.Stat(strings.ToUpper(keychain)); err != nil {
		t.Skipf("the filesystem is case-sensitive: %v", err)
	}
	for _, spell := range []func(string) string{
		strings.ToUpper,
		func(p string) string { return dataVolume + p },
		func(p string) string { return strings.ToLower(dataVolume) + p },
		// ſ is another case of s, in two bytes.
		func(p string) string { return "/Syſtem/Volumes/Data" + p },
		func(p string) string { return strings.ReplaceAll(p, "s", "ſ") },
	} {
		for _, secret := range []string{keychain, store, env} {
			f.link(spell(secret))
			f.refuses(spell(secret), http.StatusForbidden, deniedDetail)
		}
		f.link(spell(source))
		f.serves(spell(source), "content")
	}
	f.refuses("keys/release.jkſ", http.StatusForbidden, deniedDetail)
	f.serves("MAIN.go", "content")
}

func TestSessionFileFollowsLinkedFoldersInTheWorkspace(t *testing.T) {
	f := newSessionFileFixture(t, ".agents/worktrees/project")
	plan := filepath.Join(f.home, "Drive", "plan.xlsx")
	testhome.WriteFile(t, plan, "sheet")
	testhome.WriteFile(t, filepath.Join(f.home, ".ssh", "config"), "secret")
	testhome.WriteFile(t, filepath.Join(f.workspace, "real", "a.txt"), "a")
	for name, target := range map[string]string{"data": filepath.Dir(plan), "ssh": filepath.Join(f.home, ".ssh"), "alias": "real"} {
		if err := os.Symlink(target, filepath.Join(f.workspace, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	linked := filepath.Join(f.workspace, "data", "plan.xlsx")
	f.refuses(linked, http.StatusNotFound, "")
	f.link(linked)
	f.serves(linked, "sheet")

	alias := filepath.Join(f.workspace, "alias", "a.txt")
	f.link(alias)
	f.serves(alias, "a")

	secret := filepath.Join(f.workspace, "ssh", "config")
	f.link(secret)
	f.refuses(secret, http.StatusForbidden, deniedDetail)
}

// A worktree session's links to the checkout it left stay closed, by any spelling, and never read the worktree's copy instead.
func TestSessionFileKeepsToTheWorktree(t *testing.T) {
	f := newSessionFileFixture(t, "project")
	testhome.Git(t, f.workspace, "init")
	testhome.CommitEmpty(t, f.workspace, "initial commit")
	worktree := filepath.Join(f.home, "trees", "one")
	testhome.Git(t, f.workspace, "worktree", "add", "--detach", worktree)
	left := filepath.Join(f.workspace, "README.md")
	testhome.WriteFile(t, left, "main checkout")
	testhome.WriteFile(t, filepath.Join(worktree, "README.md"), "worktree")
	f.serves(left, "main checkout")

	// A request waiting out the switch is judged by where the session is after it.
	t.Cleanup(func() { f.agent.worktree.Store(nil) })
	f.agent.worktreeMu.Lock()
	waited := make(chan *httptest.ResponseRecorder, 1)
	go func() { waited <- f.get(left) }()
	f.agent.worktree.Store(&activeWorktree{Dir: worktree, Root: worktree, mains: []string{f.workspace}})
	f.agent.worktreeMu.Unlock()
	out := <-waited
	require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
	require.Contains(t, out.Body.String(), notLinkedDetail)

	f.serves(filepath.Join(worktree, "README.md"), "worktree")
	f.refuses(left, http.StatusForbidden, notLinkedDetail)
	spellings := []string{left}
	if odd := strings.Replace(left, "project", "PROJECT", 1); runtime.GOOS == "darwin" {
		spellings = append(spellings, odd, "/System/Volumes/Data"+left)
	}
	for _, path := range spellings {
		f.link(path)
		f.refuses(path, http.StatusForbidden, deniedDetail)
	}
}

func TestSessionFileFindsLinksCompactionTookOut(t *testing.T) {
	home := setTestHome(t)
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"compact summary\"}}]}\n\n" +
			"data: [DONE]\n\n"
	}))
	defer srv.Close()
	a := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "model", Workspace: t.TempDir(), SessionId: NewSessionId()})
	a.SetModelCatalog([]parallelworks.ModelEntry{{ID: "model"}})
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "Write the report."})
	a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "[Report](~/reports/q4.pdf)"})
	for _, m := range compactTestMessages(strings.Repeat("old context ", 100), 8) {
		if m.Role != "system" {
			a.appendMessage(m)
		}
	}
	a.usage.AddUsage("model", &parallelworks.Usage{PromptTokens: 120_000})
	a.compactAndSave(t.Context(), turnEmitter{})
	report := filepath.Join(home, "reports", "q4.pdf")
	require.True(t, a.Compacted())
	require.False(t, repliesLinkTo(a.snapshotTranscript(), report), "the link must have left the live conversation")

	linked, err := a.repliesLinkTo(report)
	require.NoError(t, err)
	require.True(t, linked)
	linked, err = a.repliesLinkTo(filepath.Join(home, "reports", "q3.pdf"))
	require.NoError(t, err)
	require.False(t, linked)
}

func TestMarkdownLinksTo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the paths are Unix ones")
	}
	home := setTestHome(t)
	for _, tc := range []struct {
		markdown, path string
		want           bool
	}{
		{"[a](/srv/a.txt)", "/srv/a.txt", true},
		{"[a](</srv/a b.txt>)", "/srv/a b.txt", true},
		{"[a](/srv/a%20b.txt \"title\")", "/srv/a b.txt", true},
		{"[a](file:///srv/a.txt)", "/srv/a.txt", true},
		{"[a](file://localhost/srv/a.txt)", "/srv/a.txt", true},
		{"[a](file://elsewhere/srv/a.txt)", "/srv/a.txt", false},
		{"[a](https://example.com/srv/a.txt)", "/srv/a.txt", false},
		{"[a](/srv/main.go:42)", "/srv/main.go", true},
		{"[a](/srv/main.go#L42-L49)", "/srv/main.go", true},
		{"[a](</srv/Report #3.xlsx>)", "/srv/Report #3.xlsx", true},
		{"[a](/srv/Report%20%233.xlsx)", "/srv/Report #3.xlsx", true},
		{"[a](/srv/C#/Program.cs#L10)", "/srv/C#/Program.cs", true},
		{`[a](/srv/Q4\_plan%20\(1\).xlsx)`, "/srv/Q4_plan (1).xlsx", true},
		{"[a](/srv/R&amp;D.xlsx)", "/srv/R&D.xlsx", true},
		{"[a][ref]\n\n[ref]: /srv/a.txt", "/srv/a.txt", true},
		{"[a](/srv/x/../a.txt)", "/srv/a.txt", true},
		{"[a](~/a.txt)", filepath.Join(home, "a.txt"), true},
		{"[a](a.txt)", "/srv/a.txt", false},
		{"    [a](/srv/a.txt)", "/srv/a.txt", false},
		{"```\n[a](/srv/a.txt)\n```", "/srv/a.txt", false},
		{"/srv/a.txt", "/srv/a.txt", false},
	} {
		require.Equal(t, tc.want, markdownLinksTo(tc.markdown, tc.path), tc.markdown)
	}
}

func TestPrivateSystemPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the paths are Unix ones")
	}
	const home = "/home/alice"
	for _, tc := range []struct {
		goos, home, path string
		want             bool
	}{
		{"linux", home, "/proc/self/environ", true},
		{"linux", home, "/run/secrets/token", true},
		{"linux", home, "/var/run/secrets/token", true},
		{"linux", "/", "/run/secrets/token", true},
		{"linux", home, "/run/media/alice/usb/plan.xlsx", false},
		{"linux", home, "/running/notes.txt", false},
		{"linux", home, home + "/Library/book.txt", false},
		{"linux", home, home + "/snap/browser/common/logins.db", true},
		{"darwin", home, home + "/library/Cookies/Cookies.binarycookies", true},
		{"darwin", home, "/HOME/alice/Library/Cookies/Cookies.binarycookies", true},
		{"darwin", home, home + "/Library/Mobile Documents/plan.xlsx", false},
		{"darwin", home, home + "/Library/CloudStorage/plan.xlsx", false},
		{"darwin", home, "/Library/Keychains/System.keychain", true},
		{"darwin", home, "/private/var/run/secret", true},
		{"windows", home, home + "/AppData/Local/Login Data", true},
		{"windows", home, home + "/Downloads/plan.xlsx", false},
	} {
		require.Equal(t, tc.want, privateSystemPath(tc.goos, tc.home, tc.path), "%s %s", tc.goos, tc.path)
	}
}

func TestLocalFilePathOnWindowsTakesOnlyDrives(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows has volumes")
	}
	for name, want := range map[string]bool{
		`C:\Users\me\plan.xlsx`: true, "C:/Users/me/plan.xlsx": true, `\\host\share\x`: false, "//host/share/x": false,
		`\\?\C:\x`: false, `\??\C:\x`: false, `\??\UNC\host\share\x`: false, `out\plan.xlsx`: false,
	} {
		_, ok := localFilePath(name)
		require.Equal(t, want, ok, name)
	}
}
