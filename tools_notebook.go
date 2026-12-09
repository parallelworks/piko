package code

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// notebookDoc keeps every field of the .ipynb it was read from, so a cell edit
// writes back only what it changed.
type notebookDoc map[string]any

// workspaceNotebookPrefix names a notebook by its path in the user's workspace,
// reached through the platform so pw code can pair with it from any machine.
const workspaceNotebookPrefix = "workspace:"

// notebookFile is where a notebook tool reads and writes: a local file, or the
// paired workspace notebook through the workspace files API.
type notebookFile struct {
	path   string // as the model and tool results name it
	local  string
	remote string
	client *parallelworks.Client
}

// openNotebookFile resolves a notebook tool's path. A non-empty deny is the
// tool's answer instead of a file.
func openNotebookFile(ctx context.Context, tool string, rawArgs json.RawMessage, arg, workspace string, access *workspaceAccess, client func() *parallelworks.Client, pairing *serverapi.NotebookPairing, kind accessKind) (notebookFile, string, error) {
	path, err := notebookPath(arg, pairing)
	if err != nil {
		return notebookFile{}, "", err
	}
	if rel, ok := strings.CutPrefix(path, workspaceNotebookPrefix); ok {
		// Only the notebook the user paired: nothing else in the workspace is reachable this way.
		if pairing == nil || path != pairing.Path || client == nil || client() == nil {
			return notebookFile{}, fmt.Sprintf("Error: %s is not the paired notebook; only the paired workspace notebook can be opened.", path), nil
		}
		return notebookFile{path: path, remote: workspaceFileURL(rel), client: client()}, "", nil
	}
	resolved, err := ResolveSandboxedPath(workspace, path)
	if deny := access.denyPath(workspace, kind, path, resolved); deny != "" {
		return notebookFile{}, deny, nil
	}
	if kind == accessWrite && arg == "" {
		withPath, err := pairedNotebookInput(rawArgs, path)
		if err != nil {
			return notebookFile{}, "", err
		}
		rawArgs = withPath
	}
	deny, escaped, err := access.askPath(ctx, tool, rawArgs, workspace, kind, path, resolved, err)
	if deny != "" || err != nil {
		return notebookFile{}, deny, err
	}
	if kind == accessWrite {
		if deny, err := access.authorizeFileWrite(ctx, tool, rawArgs, workspace, resolved, escaped); deny != "" || err != nil {
			return notebookFile{}, deny, err
		}
	} else if escaped != nil {
		if deny, err := access.authorize(ctx, tool, rawArgs, resolved, kind); deny != "" || err != nil {
			return notebookFile{}, deny, err
		}
	}
	return notebookFile{path: path, local: resolved}, "", nil
}

// A PreToolUse hook can ask for confirmation before the notebook tool runs.
func notebookApprovalInput(tool ToolImpl, raw json.RawMessage) json.RawMessage {
	t, ok := tool.(*NotebookEditTool)
	if !ok || t.pairing == nil || t.pairing.Path == "" || strings.HasPrefix(t.pairing.Path, workspaceNotebookPrefix) {
		return raw
	}
	args, err := parseNotebookEditArgs(raw)
	if err != nil || args.NotebookPath != "" {
		return raw
	}
	withPath, err := pairedNotebookInput(raw, t.pairing.Path)
	if err != nil {
		return raw
	}
	return withPath
}

// Approval hooks and the reviewer see tool inputs, not the session's notebook pairing.
func pairedNotebookInput(raw json.RawMessage, path string) (json.RawMessage, error) {
	args, err := parseArgs[map[string]json.RawMessage](raw)
	if err != nil {
		return nil, err
	}
	if args == nil {
		args = make(map[string]json.RawMessage)
	}
	for key := range args {
		if strings.EqualFold(key, "notebook_path") {
			delete(args, key)
		}
	}
	args["notebook_path"], err = json.Marshal(path)
	if err != nil {
		return nil, err
	}
	return json.Marshal(args)
}

func workspaceFileURL(rel string) string {
	segments := strings.Split(rel, "/")
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}
	return "/me/3004/api/files/~/" + strings.Join(segments, "/")
}

func (f notebookFile) read(ctx context.Context) (notebookDoc, []map[string]any, error) {
	var data []byte
	var err error
	if f.remote != "" {
		data, err = f.client.GetRaw(ctx, f.remote)
		if err == nil && !json.Valid(data) && strings.HasPrefix(strings.TrimSpace(string(data)), "<") {
			return nil, nil, fmt.Errorf("the platform did not accept this session's sign-in when reading %s; run /auth and try again", f.path)
		}
	} else {
		data, err = os.ReadFile(f.local)
	}
	if err != nil {
		return nil, nil, err
	}
	return decodeNotebook(f.path, data)
}

func (f notebookFile) write(ctx context.Context, nb notebookDoc, cells []map[string]any) error {
	data, err := encodeNotebook(nb, cells)
	if err != nil {
		return err
	}
	if f.remote != "" {
		_, err = f.client.PutRaw(ctx, f.remote, data)
		return err
	}
	return atomicWrite(f.local, data)
}

func decodeNotebook(path string, data []byte) (notebookDoc, []map[string]any, error) {
	var nb notebookDoc
	if err := json.Unmarshal(data, &nb); err != nil {
		return nil, nil, fmt.Errorf("%s is not a notebook: %w", path, err)
	}
	raw, _ := nb["cells"].([]any)
	cells := make([]map[string]any, 0, len(raw))
	for _, c := range raw {
		if cell, ok := c.(map[string]any); ok {
			cells = append(cells, cell)
		}
	}
	return nb, cells, nil
}

func encodeNotebook(nb notebookDoc, cells []map[string]any) ([]byte, error) {
	out := make([]any, len(cells))
	for i, c := range cells {
		out[i] = c
	}
	nb["cells"] = out
	data, err := json.MarshalIndent(nb, "", " ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// nbText joins nbformat's "multiline string", which may be a string or a list of lines.
func nbText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var b strings.Builder
		for _, line := range t {
			if s, ok := line.(string); ok {
				b.WriteString(s)
			}
		}
		return b.String()
	}
	return ""
}

func newCellID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func cellID(cell map[string]any, index int) string {
	if id, ok := cell["id"].(string); ok && id != "" {
		return id
	}
	return fmt.Sprintf("cell-%d", index)
}

func findCell(cells []map[string]any, id string) int {
	for i, c := range cells {
		if cellID(c, i) == id {
			return i
		}
	}
	return -1
}

func pairedNotebookNote(p *serverapi.NotebookPairing) string {
	if p == nil || p.Path == "" {
		return ""
	}
	return fmt.Sprintf(" This session is paired with the notebook %s; notebook_path defaults to it.", p.Path)
}

// NotebookReadTool lists a notebook's cells with their ids, sources and text outputs.
type NotebookReadTool struct {
	workspace string
	access    *workspaceAccess
	client    func() *parallelworks.Client
	pairing   *serverapi.NotebookPairing
}

type notebookPathArgs struct {
	NotebookPath string `json:"notebook_path,omitempty"`
}

func (t *NotebookReadTool) Name() string { return "NotebookRead" }

func (t *NotebookReadTool) ConcurrencySafe() bool { return true }

func (t *NotebookReadTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Read notebook", Arg: "notebook_path"}
}

func (t *NotebookReadTool) Description() string {
	return "Read a Jupyter notebook (.ipynb): every cell's id, type, execution count, source and text outputs. Use the cell ids with NotebookEdit." + pairedNotebookNote(t.pairing)
}

func (t *NotebookReadTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"notebook_path": map[string]any{"type": "string", "description": "Notebook path (absolute or relative to workspace)"},
		},
	}
}

func notebookPath(arg string, p *serverapi.NotebookPairing) (string, error) {
	if arg != "" {
		return arg, nil
	}
	if p != nil && p.Path != "" {
		return p.Path, nil
	}
	return "", errors.New("notebook_path is required")
}

func (t *NotebookReadTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[notebookPathArgs](rawArgs)
	if err != nil {
		return "", err
	}
	file, deny, err := openNotebookFile(ctx, t.Name(), rawArgs, args.NotebookPath, t.workspace, t.access, t.client, t.pairing, accessRead)
	if err != nil || deny != "" {
		return deny, err
	}
	_, cells, err := file.read(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d cells\n", file.path, len(cells))
	for i, c := range cells {
		kind, _ := c["cell_type"].(string)
		count := ""
		if n, ok := c["execution_count"].(float64); ok {
			count = fmt.Sprintf(" [%d]", int(n))
		}
		fmt.Fprintf(&b, "\n--- cell %s (%s)%s ---\n%s\n", cellID(c, i), kind, count, nbText(c["source"]))
		if outputs, ok := c["outputs"].([]any); ok && len(outputs) > 0 {
			b.WriteString("--- outputs ---\n")
			for _, o := range outputs {
				if out, ok := o.(map[string]any); ok {
					b.WriteString(outputText(out))
				}
			}
		}
	}
	return b.String(), nil
}

// outputText renders one nbformat output (or iopub content of the same shape) as text.
func outputText(out map[string]any) string {
	switch out["output_type"] {
	case "stream":
		return nbText(out["text"])
	case "error":
		return errorText(out)
	default:
		data, _ := out["data"].(map[string]any)
		if text := nbText(data["text/plain"]); text != "" {
			return strings.TrimRight(text, "\n") + "\n"
		}
		for mime := range data {
			return fmt.Sprintf("[%s output]\n", mime)
		}
	}
	return ""
}

var ansiCodes = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func errorText(out map[string]any) string {
	var lines []string
	if tb, ok := out["traceback"].([]any); ok {
		for _, l := range tb {
			if s, ok := l.(string); ok {
				lines = append(lines, ansiCodes.ReplaceAllString(s, ""))
			}
		}
	}
	if len(lines) == 0 {
		lines = append(lines, fmt.Sprintf("%v: %v", out["ename"], out["evalue"]))
	}
	return strings.Join(lines, "\n") + "\n"
}

// NotebookEditTool replaces, inserts or deletes one cell of a notebook.
type NotebookEditTool struct {
	workspace string
	access    *workspaceAccess
	client    func() *parallelworks.Client
	pairing   *serverapi.NotebookPairing
}

type notebookEditArgs struct {
	NotebookPath string `json:"notebook_path,omitempty"`
	CellID       string `json:"cell_id,omitempty"`
	NewSource    string `json:"new_source"`
	CellType     string `json:"cell_type,omitempty"`
	EditMode     string `json:"edit_mode,omitempty"`
}

func (t *NotebookEditTool) Name() string { return "NotebookEdit" }

func (t *NotebookEditTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Update notebook", Arg: "notebook_path"}
}

func (t *NotebookEditTool) Description() string {
	return "Edit one cell of a Jupyter notebook (.ipynb). edit_mode replace (default) swaps the source of cell_id; insert adds a new cell after cell_id (at the top when cell_id is empty) and needs cell_type; delete removes cell_id. Editing a code cell clears its outputs. Get cell ids from NotebookRead." + pairedNotebookNote(t.pairing)
}

func (t *NotebookEditTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"notebook_path": map[string]any{"type": "string", "description": "Notebook path (absolute or relative to workspace)"},
			"cell_id":       map[string]any{"type": "string", "description": "Id of the cell to edit, or to insert after"},
			"new_source":    map[string]any{"type": "string", "description": "The cell's new source (ignored for delete)"},
			"cell_type":     map[string]any{"type": "string", "enum": []string{"code", "markdown"}, "description": "Type of the cell; required for insert"},
			"edit_mode":     map[string]any{"type": "string", "enum": []string{"replace", "insert", "delete"}, "description": "replace (default), insert or delete"},
		},
		"required": []string{"new_source"},
	}
}

// Approval re-encodes the arguments, so a field's meaning must not depend on member order.
func parseNotebookEditArgs(raw json.RawMessage) (notebookEditArgs, error) {
	var args notebookEditArgs
	if err := jsonv2.Unmarshal(raw, &args, json.DefaultOptionsV1(), jsontext.AllowDuplicateNames(false)); err != nil {
		return args, fmt.Errorf("parse arguments: %w", err)
	}
	return args, nil
}

func (t *NotebookEditTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseNotebookEditArgs(rawArgs)
	if err != nil {
		return "", err
	}
	file, deny, err := openNotebookFile(ctx, t.Name(), rawArgs, args.NotebookPath, t.workspace, t.access, t.client, t.pairing, accessWrite)
	if err != nil || deny != "" {
		return deny, err
	}
	nb, cells, err := file.read(ctx)
	if err != nil {
		return "", err
	}
	mode := args.EditMode
	if mode == "" {
		mode = "replace"
	}
	index := -1
	if args.CellID != "" {
		if index = findCell(cells, args.CellID); index < 0 {
			return fmt.Sprintf("Error: no cell with id %q. Use NotebookRead to list cell ids.", args.CellID), nil
		}
	}

	switch mode {
	case "replace":
		if index < 0 {
			return "Error: cell_id is required to replace a cell.", nil
		}
		cell := cells[index]
		if args.CellType != "" && args.CellType != cell["cell_type"] {
			cell["cell_type"] = args.CellType
		}
		cell["source"] = args.NewSource
		resetCellRun(cell)
	case "insert":
		if args.CellType != "code" && args.CellType != "markdown" {
			return "Error: cell_type (code or markdown) is required to insert a cell.", nil
		}
		cell := map[string]any{"cell_type": args.CellType, "id": newCellID(), "metadata": map[string]any{}, "source": args.NewSource}
		resetCellRun(cell)
		at := index + 1
		cells = append(cells[:at], append([]map[string]any{cell}, cells[at:]...)...)
		index = at
	case "delete":
		if index < 0 {
			return "Error: cell_id is required to delete a cell.", nil
		}
		cells = append(cells[:index], cells[index+1:]...)
	default:
		return fmt.Sprintf("Error: unknown edit_mode %q; use replace, insert or delete.", mode), nil
	}

	// Positional ids shift once a cell is inserted or deleted, so pin real ones.
	note := ""
	if mode != "replace" && stampCellIDs(nb, cells) {
		note = " Cell ids were assigned; use NotebookRead before the next edit."
	}
	if err := file.write(ctx, nb, cells); err != nil {
		return "", err
	}
	if mode == "delete" {
		return fmt.Sprintf("Deleted cell %s from %s.%s", args.CellID, file.path, note), nil
	}
	return fmt.Sprintf("%s cell %s in %s.%s", map[string]string{"replace": "Replaced", "insert": "Inserted"}[mode], cellID(cells[index], index), file.path, note), nil
}

// stampCellIDs gives every cell without an id one, moving the notebook to nbformat 4.5, the first version with cell ids.
func stampCellIDs(nb notebookDoc, cells []map[string]any) bool {
	stamped := false
	for _, c := range cells {
		if id, _ := c["id"].(string); id == "" {
			c["id"] = newCellID()
			stamped = true
		}
	}
	if minor, _ := nb["nbformat_minor"].(float64); stamped && minor < 5 {
		nb["nbformat_minor"] = 5
	}
	return stamped
}

// resetCellRun gives a code cell empty outputs and no execution count, as a freshly edited cell has; markdown cells carry neither.
func resetCellRun(cell map[string]any) {
	if cell["cell_type"] == "code" {
		cell["outputs"] = []any{}
		cell["execution_count"] = nil
		return
	}
	delete(cell, "outputs")
	delete(cell, "execution_count")
}

// NotebookRunTool runs code in the paired notebook's kernel, so it sees the same variables as the notebook.
type NotebookRunTool struct {
	client  func() *parallelworks.Client
	pairing *serverapi.NotebookPairing
}

type notebookRunArgs struct {
	Code           string `json:"code"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

const (
	notebookRunDefaultTimeout = 120 * time.Second
	notebookRunMaxTimeout     = 600 * time.Second
)

func (t *NotebookRunTool) Name() string { return "NotebookRun" }

func (t *NotebookRunTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Run in kernel", Arg: "code"}
}

func (t *NotebookRunTool) ConfirmPreview(rawArgs json.RawMessage) string {
	args, err := parseArgs[notebookRunArgs](rawArgs)
	if err != nil {
		return t.Name() + " " + string(rawArgs)
	}
	return args.Code
}

func (t *NotebookRunTool) Description() string {
	return fmt.Sprintf("Run Python code in the kernel of the paired notebook (platform kernel %s) and return its output. The code shares the notebook's variables and imports, so use it to inspect data the notebook loaded or to try code before writing it into a cell. input() is not available.", t.pairing.Kernel)
}

func (t *NotebookRunTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"code":            map[string]any{"type": "string", "description": "Python code to run"},
			"timeout_seconds": map[string]any{"type": "integer", "description": "Stop waiting after this many seconds and interrupt the kernel (default 120, max 600)"},
		},
		"required": []string{"code"},
	}
}

func (t *NotebookRunTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[notebookRunArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(args.Code) == "" {
		return "", errors.New("code is required")
	}
	timeout := notebookRunDefaultTimeout
	if args.TimeoutSeconds > 0 {
		timeout = min(time.Duration(args.TimeoutSeconds)*time.Second, notebookRunMaxTimeout)
	}

	base := "/me/kernel/" + t.pairing.Kernel + "/"
	jupyterKernel, err := t.jupyterKernel(ctx, base)
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return fmt.Sprintf("Error: could not reach the notebook's kernel %s: %v. Check that it is running on the Notebooks page.", t.pairing.Kernel, err), nil
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	output, err := t.execute(runCtx, base, jupyterKernel, args.Code)
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		// Leave the kernel usable for the notebook: stop the code that outlived the timeout.
		_, _ = t.client().PostRaw(ctx, base+"api/kernels/"+jupyterKernel+"/interrupt", []byte("{}"))
		return output + fmt.Sprintf("\n[stopped after %s; the kernel was interrupted]", timeout), nil
	}
	if err != nil {
		return "", err
	}
	if output == "" {
		return "(no output)", nil
	}
	return output, nil
}

// jupyterKernel returns the kernel the notebook page uses: the server's first running one, started if there is none.
func (t *NotebookRunTool) jupyterKernel(ctx context.Context, base string) (string, error) {
	body, err := t.client().GetRaw(ctx, base+"api/kernels")
	if err != nil {
		return "", err
	}
	var running []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &running); err != nil {
		return "", fmt.Errorf("unexpected kernel list: %w", err)
	}
	if len(running) > 0 {
		return running[0].ID, nil
	}
	body, err = t.client().PostRaw(ctx, base+"api/kernels", []byte(`{"name":"python3"}`))
	if err != nil {
		return "", err
	}
	var started struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &started); err != nil || started.ID == "" {
		return "", errors.New("the kernel did not start")
	}
	return started.ID, nil
}

type jupyterMessage struct {
	Header       map[string]any `json:"header"`
	ParentHeader map[string]any `json:"parent_header"`
	Metadata     map[string]any `json:"metadata"`
	Content      map[string]any `json:"content"`
	Channel      string         `json:"channel"`
}

func (t *NotebookRunTool) execute(ctx context.Context, base, jupyterKernel, code string) (string, error) {
	header, err := t.client().AuthHeader()
	if err != nil {
		return "", err
	}
	session := newCellID() + newCellID()
	wsURL := fmt.Sprintf("wss://%s%sapi/kernels/%s/channels?session_id=%s", t.client().PlatformHost(), base, jupyterKernel, session)
	//nolint:bodyclose // the websocket library owns the handshake response body
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return "", fmt.Errorf("connect to kernel: %w", err)
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(64 << 20)

	msgID := newCellID() + newCellID()
	request := jupyterMessage{
		Header: map[string]any{
			"msg_id": msgID, "msg_type": "execute_request", "session": session,
			"username": "pw-code", "version": "5.3", "date": time.Now().UTC().Format(time.RFC3339),
		},
		ParentHeader: map[string]any{},
		Metadata:     map[string]any{},
		Content: map[string]any{
			"code": code, "silent": false, "store_history": true,
			"user_expressions": map[string]any{}, "allow_stdin": false, "stop_on_error": true,
		},
		Channel: "shell",
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	if err := conn.Write(ctx, websocket.MessageText, payload); err != nil {
		return "", fmt.Errorf("send to kernel: %w", err)
	}

	var out strings.Builder
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return out.String(), err
		}
		var msg jupyterMessage
		if json.Unmarshal(data, &msg) != nil || msg.ParentHeader["msg_id"] != msgID || msg.Channel != "iopub" {
			continue
		}
		switch msg.Header["msg_type"] {
		case "stream":
			out.WriteString(nbText(msg.Content["text"]))
		case "execute_result", "display_data":
			out.WriteString(outputText(msg.Content))
		case "error":
			out.WriteString(errorText(msg.Content))
		case "status":
			if msg.Content["execution_state"] == "idle" {
				return out.String(), nil
			}
		}
	}
}
