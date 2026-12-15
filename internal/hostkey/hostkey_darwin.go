package hostkey

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"time"
)

// hardwareHostKey names the Mac by its hardware UUID, hashed so no file name
// carries the id itself.
func hardwareHostKey() (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) //nolint:forbidigo // resolved once for the whole process, not for any caller
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return "", false
	}
	return parseHardwareHostKey(out)
}

func parseHardwareHostKey(out []byte) (string, bool) {
	_, rest, ok := bytes.Cut(out, []byte(`"IOPlatformUUID" = "`))
	if !ok {
		return "", false
	}
	uuid, _, ok := bytes.Cut(rest, []byte(`"`))
	if !ok || len(uuid) == 0 {
		return "", false
	}
	sum := sha256.Sum256(uuid)
	return "mac-" + hex.EncodeToString(sum[:6]), true
}
