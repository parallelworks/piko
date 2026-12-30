package piko

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/notebookdoc"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// workspaceNotebookPrefix names a notebook by its path in the user's workspace,
// reached through the platform so piko can pair with it from any machine.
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
func openNotebookFile(ctx context.Context, tool string, rawArgs json.RawMessage, arg, workspace string, access *workspaceAccess, client func() *parallelworks.Client, pairing *serverapi.NotebookPairing, kind pathguard.Access) (notebookFile, string, error) {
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
	resolved, err := fspath.ResolveSandboxed(workspace, path)
	if deny := access.denyPath(workspace, kind, path, resolved); deny != "" {
		return notebookFile{}, deny, nil
	}
	if kind == pathguard.Write && arg == "" {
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
	if kind == pathguard.Write {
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

func (f notebookFile) read(ctx context.Context) (*notebookdoc.Document, error) {
	var data []byte
	var err error
	if f.remote != "" {
		data, err = f.client.GetRaw(ctx, f.remote)
		if err == nil && !json.Valid(data) && strings.HasPrefix(strings.TrimSpace(string(data)), "<") {
			return nil, fmt.Errorf("the platform did not accept this session's sign-in when reading %s; run /auth and try again", f.path)
		}
	} else {
		data, err = regularfile.ReadFile(ctx, f.local)
	}
	if err != nil {
		return nil, err
	}
	return decodeNotebook(f.path, data)
}

// Keep the JSON target type in the tool: its name appears in type errors.
type notebookDoc map[string]any

func decodeNotebook(path string, data []byte) (*notebookdoc.Document, error) {
	var fields notebookDoc
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("%s is not a notebook: %w", path, err)
	}
	return notebookdoc.FromFields(fields), nil
}

func (f notebookFile) write(ctx context.Context, doc *notebookdoc.Document) error {
	data, err := doc.Encode()
	if err != nil {
		return err
	}
	if f.remote != "" {
		_, err = f.client.PutRaw(ctx, f.remote, data)
		return err
	}
	return atomicfile.Replace(f.local, data)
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
	file, deny, err := openNotebookFile(ctx, t.Name(), rawArgs, args.NotebookPath, t.workspace, t.access, t.client, t.pairing, pathguard.Read)
	if err != nil || deny != "" {
		return deny, err
	}
	doc, err := file.read(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d cells\n", file.path, len(doc.Cells))
	for i, c := range doc.Cells {
		kind, _ := c["cell_type"].(string)
		count := ""
		if n, ok := c["execution_count"].(float64); ok {
			count = fmt.Sprintf(" [%d]", int(n))
		}
		fmt.Fprintf(&b, "\n--- cell %s (%s)%s ---\n%s\n", c.ID(i), kind, count, notebookdoc.Text(c["source"]))
		if outputs, ok := c["outputs"].([]any); ok && len(outputs) > 0 {
			b.WriteString("--- outputs ---\n")
			for _, o := range outputs {
				if out, ok := o.(map[string]any); ok {
					b.WriteString(notebookdoc.OutputText(out))
				}
			}
		}
	}
	return b.String(), nil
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
	file, deny, err := openNotebookFile(ctx, t.Name(), rawArgs, args.NotebookPath, t.workspace, t.access, t.client, t.pairing, pathguard.Write)
	if err != nil || deny != "" {
		return deny, err
	}
	doc, err := file.read(ctx)
	if err != nil {
		return "", err
	}
	result, err := doc.Apply(notebookdoc.Edit{
		Mode: args.EditMode, CellID: args.CellID, CellType: args.CellType, NewSource: args.NewSource,
	})
	if errors.Is(err, notebookdoc.ErrCellNotFound) {
		return fmt.Sprintf("Error: no cell with id %q. Use NotebookRead to list cell ids.", args.CellID), nil
	}
	if err != nil {
		return fmt.Sprintf("Error: %v.", err), nil
	}
	if err := file.write(ctx, doc); err != nil {
		return "", err
	}
	note := ""
	if result.IDsAssigned {
		note = " Cell ids were assigned; use NotebookRead before the next edit."
	}
	switch args.EditMode {
	case "delete":
		return fmt.Sprintf("Deleted cell %s from %s.%s", result.CellID, file.path, note), nil
	case "insert":
		return fmt.Sprintf("Inserted cell %s in %s.%s", result.CellID, file.path, note), nil
	default:
		return fmt.Sprintf("Replaced cell %s in %s.", result.CellID, file.path), nil
	}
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
	session := textutil.RandomHex(8)
	wsURL := fmt.Sprintf("wss://%s%sapi/kernels/%s/channels?session_id=%s", t.client().PlatformHost(), base, jupyterKernel, session)
	//nolint:bodyclose // the websocket library owns the handshake response body
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return "", fmt.Errorf("connect to kernel: %w", err)
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(64 << 20)

	msgID := textutil.RandomHex(8)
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
			out.WriteString(notebookdoc.Text(msg.Content["text"]))
		case "execute_result", "display_data":
			out.WriteString(notebookdoc.OutputText(msg.Content))
		case "error":
			out.WriteString(notebookdoc.ErrorText(msg.Content))
		case "status":
			if msg.Content["execution_state"] == "idle" {
				return out.String(), nil
			}
		}
	}
}
