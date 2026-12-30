package antigravity

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"slices"

	acp "github.com/coder/acp-go-sdk"
)

// answeredMethod is a notification of the answer to a prompt, which output adds ahead of the answer itself. The connection handles notifications in the order they came, but wakes whoever waits for an answer on a goroutine of its own, which can run after the updates that follow it.
const answeredMethod = "_piko/answered"

// endedMethod is a notification that agy's output ended, which output adds after the last of it. The connection gives up on every answer as it closes, even one it read before.
const endedMethod = "_piko/ended"

// notice is the answer an answeredMethod tells of, by the ID of the request it's for: Result, or Error when agy refused or failed that.
type notice struct {
	ID     json.RawMessage   `json:"id"`
	Result json.RawMessage   `json:"result,omitempty"`
	Error  *acp.RequestError `json:"error,omitempty"`
}

// messageLimit is the longest message the connection reads.
const messageLimit = 10 << 20

// output is what agy writes, with an answeredMethod notification ahead of each answer to a prompt and an endedMethod one at the end.
type output struct {
	lines *bufio.Scanner
	// prompt reports whether a request's ID is a prompt's.
	prompt func(id string) bool
	unread []byte
	ended  bool
}

func newOutput(out io.Reader, prompt func(id string) bool) *output {
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, messageLimit)
	return &output{lines: lines, prompt: prompt}
}

func (o *output) Read(b []byte) (int, error) {
	if len(o.unread) == 0 {
		switch {
		case o.ended:
			return 0, cmp.Or(o.lines.Err(), io.EOF)
		case o.lines.Scan():
			line := o.lines.Bytes()
			o.unread = slices.Concat(o.notice(line), line, []byte("\n"))
		default:
			o.ended = true
			o.unread = notification(endedMethod, struct{}{})
		}
	}
	n := copy(b, o.unread)
	o.unread = o.unread[n:]
	return n, nil
}

// notice is the line that goes ahead of line, nil unless line answers a prompt.
func (o *output) notice(line []byte) []byte {
	var message struct {
		notice
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &message) != nil || message.Method != "" || !o.prompt(string(message.ID)) {
		return nil
	}
	return notification(answeredMethod, message.notice)
}

func notification(method string, params any) []byte {
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return nil
	}
	return append(line, '\n')
}

// promptID is the ID of the prompt request b holds, "" when it's another message. It reads no further than it has to, as a prompt can hold many megabytes of images.
func promptID(b []byte) string {
	decoder := json.NewDecoder(bytes.NewReader(b))
	if _, err := decoder.Token(); err != nil {
		return ""
	}
	var id json.RawMessage
	var method string
	for decoder.More() && (id == nil || method == "") {
		key, err := decoder.Token()
		if err != nil {
			return ""
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return ""
		}
		switch key {
		case "id":
			id = value
		case "method":
			_ = json.Unmarshal(value, &method)
		}
	}
	if method != acp.AgentMethodSessionPrompt {
		return ""
	}
	return string(id)
}
