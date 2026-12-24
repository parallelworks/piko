package piko

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// sendReceiptLife is how long a send is remembered once answered, well past the time a client goes on repeating one.
const sendReceiptLife = 30 * time.Minute

// sendReceipts remembers how each message or direction that named a sendId was answered, so one sent again because its
// answer was lost is answered alike rather than taken twice. The server keeps them, not the session: a send that waits
// on a slow load is the likeliest to be repeated, and its session can unload before the repeat comes.
type sendReceipts struct {
	mu   sync.Mutex
	kept map[sendKey]*sendReceipt
}

// sendKey is the send as its client named it. to is what it was sent to, as one id can be tried as direction and then
// as a message.
type sendKey struct{ session, to, id string }

// sendReceipt is one send's answer once settled closes, or nil when it failed and so may be sent again.
type sendReceipt struct {
	settled chan struct{}
	answer  json.RawMessage
	at      time.Time
}

// handedOverSend is an answered send on its way to the daemon taking its session over.
type handedOverSend struct {
	To     string          `json:"to"`
	Id     string          `json:"id"`
	Answer json.RawMessage `json:"answer"`
}

// answerOnce runs send unless the send key names was taken already, which it answers as it was answered then. A repeat
// that comes while the first still runs waits for it.
func answerOnce[T any](ctx context.Context, r *sendReceipts, key sendKey, send func() (T, error)) (T, error) {
	if key.id == "" {
		return send()
	}
	var out T
	for {
		receipt, first := r.claim(key)
		if first {
			var answer json.RawMessage
			defer func() { r.settle(key, receipt, answer) }()
			out, err := send()
			if err == nil {
				answer, err = json.Marshal(out)
			}
			return out, err
		}
		select {
		case <-receipt.settled:
		case <-ctx.Done():
			return out, ctx.Err()
		}
		if receipt.answer != nil {
			err := json.Unmarshal(receipt.answer, &out)
			return out, err
		}
	}
}

func (r *sendReceipts) claim(key sendKey) (receipt *sendReceipt, first bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if receipt := r.kept[key]; receipt != nil {
		return receipt, false
	}
	receipt = &sendReceipt{settled: make(chan struct{})}
	r.keepLocked(key, receipt)
	return receipt, true
}

func (r *sendReceipts) settle(key sendKey, receipt *sendReceipt, answer json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	receipt.answer, receipt.at = answer, time.Now()
	if answer == nil && r.kept[key] == receipt {
		delete(r.kept, key)
	}
	close(receipt.settled)
}

func (r *sendReceipts) keepLocked(key sendKey, receipt *sendReceipt) {
	for old, kept := range r.kept {
		if kept.answer != nil && time.Since(kept.at) > sendReceiptLife {
			delete(r.kept, old)
		}
	}
	if r.kept == nil {
		r.kept = map[sendKey]*sendReceipt{}
	}
	r.kept[key] = receipt
}

func (r *sendReceipts) handOver(session string) []handedOverSend {
	r.mu.Lock()
	defer r.mu.Unlock()
	var sends []handedOverSend
	for key, kept := range r.kept {
		if key.session == session && kept.answer != nil {
			sends = append(sends, handedOverSend{To: key.to, Id: key.id, Answer: kept.answer})
		}
	}
	return sends
}

func (r *sendReceipts) takeOver(session string, sends []handedOverSend) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, send := range sends {
		if send.Answer == nil {
			continue
		}
		receipt := &sendReceipt{settled: make(chan struct{}), answer: send.Answer, at: time.Now()}
		close(receipt.settled)
		r.keepLocked(sendKey{session, send.To, send.Id}, receipt)
	}
}
