package textutil

import "bytes"

const MaxCommandOutput = 100 * 1024 // 100KB

// BoundedOutput keeps the first MaxCommandOutput bytes written to it. It isn't safe for concurrent use.
type BoundedOutput struct {
	buf       bytes.Buffer
	Truncated bool
}

func (b *BoundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := max(MaxCommandOutput-b.buf.Len(), 0)
	if len(p) > remaining {
		p = p[:remaining]
		b.Truncated = true
	}
	_, _ = b.buf.Write(p)
	return n, nil
}

func (b *BoundedOutput) Len() int      { return b.buf.Len() }
func (b *BoundedOutput) Bytes() []byte { return b.buf.Bytes() }
