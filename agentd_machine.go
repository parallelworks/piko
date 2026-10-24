package code

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/parallelworks/core/internal/paths"
	sshwslib "github.com/parallelworks/core/internal/sshws"
)

// machineIdPath carries the hostname for the same reason the socket does: a
// shared cluster home must not give every login node one identity.
func machineIdPath() (string, error) {
	return paths.StatePath("code-" + stateHostname() + ".machine-id")
}

// loadMachineId returns this machine's stable id, minting it on first use. The
// platform lists the machine under it, so it survives daemon restarts.
func loadMachineId() (string, error) {
	path, err := machineIdPath()
	if err != nil {
		return "", err
	}
	// Only a missing or garbled file is replaced: a read that merely failed (an
	// NFS home blip) would otherwise re-mint the id and list the machine anew.
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if id := strings.TrimSpace(string(data)); sshwslib.AgentdMachineIDPattern.MatchString(id) {
			return id, nil
		}
	case !errors.Is(err, fs.ErrNotExist):
		return "", err
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	id := hex.EncodeToString(buf)
	if err := paths.EnsureParent(path); err != nil {
		return "", err
	}
	if err := writeFileAtomic(path, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	return id, nil
}

// machineId is loadMachineId cached for the daemon's life; empty while the
// state dir is unwritable, retried on the next call.
func (s *appServer) machineId() string {
	s.machineIdMu.Lock()
	defer s.machineIdMu.Unlock()
	if s.machineIdValue == "" {
		s.machineIdValue, _ = loadMachineId()
	}
	return s.machineIdValue
}
