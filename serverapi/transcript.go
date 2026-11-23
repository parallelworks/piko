package serverapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// A transcript read tail first is {"tail":…,"older":[…]}: the session with the end of its
// history, then the history before that, oldest first. A reader on a slow connection shows the
// end while the rest arrives.

// TailStart is where the end of history begins when it holds about n items: the first item at
// least that near the end that starts cleanly, or failing one the last before it. A fold of
// history pairs results to calls in order, so an item starts cleanly when every call before it
// has its result.
func TailStart(history []HistoryItem, n int) int {
	from := len(history) - n
	if from <= 0 {
		return 0
	}
	open, clean := 0, 0
	for i, item := range history {
		if open == 0 && item.Kind != "tool_result" {
			if i >= from {
				return i
			}
			clean = i
		}
		switch item.Kind {
		case "tool_call":
			open++
		case "tool_result":
			open = max(open-1, 0)
		}
	}
	return clean
}

// TranscriptWriter writes a transcript tail first, a piece at a time, as json.Marshal would write it whole.
type TranscriptWriter struct {
	w     io.Writer
	buf   bytes.Buffer
	enc   *json.Encoder
	older int
}

// NewTranscriptWriter writes to w. escapeHTML is json.Marshal's escaping of <, > and &, which
// grows each sixfold.
func NewTranscriptWriter(w io.Writer, escapeHTML bool) *TranscriptWriter {
	t := &TranscriptWriter{w: w}
	t.enc = json.NewEncoder(&t.buf)
	t.enc.SetEscapeHTML(escapeHTML)
	return t
}

func (t *TranscriptWriter) write(prefix string, v any, suffix string) error {
	t.buf.Reset()
	t.buf.WriteString(prefix)
	if err := t.enc.Encode(v); err != nil {
		return err
	}
	t.buf.Truncate(t.buf.Len() - 1)
	t.buf.WriteString(suffix)
	_, err := t.w.Write(t.buf.Bytes())
	return err
}

// Tail writes the session with the end of its history, and opens the history before it.
func (t *TranscriptWriter) Tail(tail any) error {
	return t.write(`{"tail":`, tail, `,"older":[`)
}

// Older writes the next item of the history before the tail.
func (t *TranscriptWriter) Older(item *HistoryItem) error {
	prefix := ","
	if t.older == 0 {
		prefix = ""
	}
	t.older++
	return t.write(prefix, item, "")
}

// End closes the transcript.
func (t *TranscriptWriter) End() error {
	_, err := io.WriteString(t.w, "]}")
	return err
}

// TranscriptReader reads a transcript written tail first, a piece at a time.
type TranscriptReader struct {
	dec *json.Decoder
}

func NewTranscriptReader(r io.Reader) *TranscriptReader {
	return &TranscriptReader{dec: json.NewDecoder(r)}
}

func (t *TranscriptReader) expect(want json.Token) error {
	got, err := t.dec.Token()
	if errors.Is(err, io.EOF) {
		// Short of its closing, the transcript was cut off; an EOF would read as its end.
		return io.ErrUnexpectedEOF
	}
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("transcript: read %v where %v belongs", got, want)
	}
	return nil
}

// Tail reads the session with the end of its history into tail.
func (t *TranscriptReader) Tail(tail any) error {
	if err := t.expect(json.Delim('{')); err != nil {
		return err
	}
	if err := t.expect("tail"); err != nil {
		return err
	}
	if err := t.dec.Decode(tail); err != nil {
		return err
	}
	if err := t.expect("older"); err != nil {
		return err
	}
	return t.expect(json.Delim('['))
}

// Older reads the next item of the history before the tail into item, and io.EOF once the
// transcript has ended.
func (t *TranscriptReader) Older(item *HistoryItem) error {
	if !t.dec.More() {
		if err := t.expect(json.Delim(']')); err != nil {
			return err
		}
		if err := t.expect(json.Delim('}')); err != nil {
			return err
		}
		return io.EOF
	}
	*item = HistoryItem{}
	return t.dec.Decode(item)
}
