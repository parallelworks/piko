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

// answeredMethod is a notification of an answer, which output adds ahead of the answer itself. The connection handles notifications in the order they came, but wakes whoever waits for an answer on a goroutine of its own, which can run after the updates that follow it.
const answeredMethod = "_piko/answered"

// notice is what answeredMethod says of an answer: the ID of the request it's for, and Error when agy refused or failed that.
type notice struct {
	ID    json.RawMessage   `json:"id"`
	Error *acp.RequestError `json:"error,omitempty"`
}

// messageLimit is the longest message the connection reads.
const messageLimit = 10 << 20

// output is what agy writes, with an answeredMethod notification ahead of each answer.
type output struct {
	lines  *bufio.Scanner
	unread []byte
}

func newOutput(out io.Reader) *output {
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, messageLimit)
	return &output{lines: lines}
}

func (o *output) Read(b []byte) (int, error) {
	if len(o.unread) == 0 {
		if !o.lines.Scan() {
			return 0, cmp.Or(o.lines.Err(), io.EOF)
		}
		line := o.lines.Bytes()
		o.unread = slices.Concat(answerNotice(line), line, []byte("\n"))
	}
	n := copy(b, o.unread)
	o.unread = o.unread[n:]
	return n, nil
}

// answerNotice is the line that goes ahead of line, nil unless line is an answer.
func answerNotice(line []byte) []byte {
	var message struct {
		notice
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &message) != nil || message.ID == nil || message.Method != "" {
		return nil
	}
	ahead, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": answeredMethod, "params": message.notice})
	if err != nil {
		return nil
	}
	return append(ahead, '\n')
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
