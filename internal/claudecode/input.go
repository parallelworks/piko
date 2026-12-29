package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
	"time"
)

// UserMessage is a user turn PW hands Claude Code; Claude Code echoes its UUID when the model receives it.
type UserMessage struct {
	UUID    string
	Content any
}

// userFrame encodes a message for Claude Code's stdin. Claude Code adds the files and folders an @path in it names, without piko's rules for reading them, unless client_composed says to send the text as written. Only text with an @ takes it, since it also leaves out what Claude Code adds of its own: a sentence on the word ultrathink and the token count.
func userFrame(sessionID string, message UserMessage, fromPerson bool) ([]byte, error) {
	frame := map[string]any{"type": "user", "session_id": sessionID, "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": message.Content}}
	if message.UUID != "" {
		frame["uuid"] = message.UUID
	}
	data, err := json.Marshal(frame)
	if err != nil || !bytes.Contains(data, []byte("@")) {
		return data, err
	}
	frame["client_composed"] = true
	if fromPerson {
		// Mid-turn, client_composed alone turns the message into a system note.
		frame["origin"] = map[string]string{"kind": "human"}
	}
	return json.Marshal(frame)
}

var errInputClosed = errors.New("Claude Code no longer reads input")

// inputReadTimeout bounds a boundary's wait for Claude Code to read what it was handed, which it does within milliseconds.
const inputReadTimeout = 30 * time.Second

// liveInput keeps Claude Code's stdin open through a run, so a tool batch boundary can hand it messages instead of restarting it.
type liveInput struct {
	sessionID string
	writer    *io.PipeWriter
	mu        sync.Mutex
	closed    bool
	seq       int
	barriers  map[string]chan error
	untaken   map[string]bool
}

func newLiveInput(sessionID string, initial []byte) (*liveInput, io.Reader) {
	reader, writer := io.Pipe()
	in := &liveInput{sessionID: sessionID, writer: writer, barriers: map[string]chan error{}, untaken: map[string]bool{}}
	return in, io.MultiReader(bytes.NewReader(initial), reader)
}

// Send hands over messages a person wrote and returns once Claude Code has read them, so the request after the boundary carries them. Claude Code adds files to one it answers in a prompt of its own, and piko ends the run before that. They are marked all the same, so that it doesn't rest on timing or on Claude Code's version.
func (in *liveInput) Send(ctx context.Context, messages []UserMessage) error {
	in.mu.Lock()
	if in.closed {
		in.mu.Unlock()
		return errInputClosed
	}
	in.seq++
	id := "pw-input-" + strconv.Itoa(in.seq)
	in.mu.Unlock()
	var frames bytes.Buffer
	for _, message := range messages {
		frame, err := userFrame(in.sessionID, message, true)
		if err != nil {
			return err
		}
		frames.Write(append(frame, '\n'))
	}
	// Claude Code reads stdin in order, so its answer to any control request proves it holds the messages before it.
	if err := json.NewEncoder(&frames).Encode(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": "mcp_status"}}); err != nil {
		return err
	}
	read := make(chan error, 1)
	in.mu.Lock()
	if in.closed {
		in.mu.Unlock()
		return errInputClosed
	}
	in.barriers[id] = read
	for _, message := range messages {
		in.untaken[message.UUID] = true
	}
	in.mu.Unlock()
	go func() {
		if _, err := in.writer.Write(frames.Bytes()); err != nil {
			in.release(id, err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, inputReadTimeout)
	defer cancel()
	select {
	case err := <-read:
		return err
	case <-ctx.Done():
		in.release(id, ctx.Err())
		return ctx.Err()
	}
}

func (in *liveInput) acknowledge(id string) {
	in.release(id, nil)
}

// take records that the model received a message, which Claude Code shows by echoing its UUID.
func (in *liveInput) take(id string) {
	if in == nil {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	delete(in.untaken, id)
}

// holding reports whether Claude Code holds a message the model never received; it answers one in a turn of its own once its input ends.
func (in *liveInput) holding() bool {
	if in == nil {
		return false
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return len(in.untaken) > 0
}

func (in *liveInput) release(id string, err error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if read, found := in.barriers[id]; found {
		delete(in.barriers, id)
		read <- err
	}
}

// close ends Claude Code's input, which lets it exit once it has answered everything already sent.
func (in *liveInput) close() {
	if in == nil {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.closed {
		return
	}
	in.closed = true
	_ = in.writer.Close()
	for id, read := range in.barriers {
		delete(in.barriers, id)
		read <- errInputClosed
	}
}
