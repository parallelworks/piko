package textutil

import (
	"crypto/rand"
	"encoding/hex"
)

// RandomHex returns n hex-encoded random bytes. Callers rely on uniqueness for
// identity — a lease token collision would let a released holder delete a live
// lease — so it comes from crypto/rand, which fills b entirely and crashes the
// program rather than returning a weaker value.
func RandomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
