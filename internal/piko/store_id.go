package piko

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/tunnel"
)

const storeIdRetry = time.Minute

// No hostname, unlike machineIdPath: login nodes sharing a home share the store it names.
func storeIdPath() (string, error) {
	return appdirs.StatePath("code-sessions.store-id")
}

// The hard link fails for every daemon but the first to mint, so nodes starting at once agree.
func loadStoreId() (string, error) {
	path, err := storeIdPath()
	if err != nil {
		return "", err
	}
	if id, err := readStoreId(path); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	if err := appdirs.EnsureParent(path); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+atomicfile.TempMarker+"*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(hex.EncodeToString(buf) + "\n")
	if err == nil {
		// Unflushed, a crash can publish an empty id, which is never rewritten.
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return readStoreId(path)
}

// A garbled id reads as none, never replaced: another node may already list under it.
func readStoreId(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if id := strings.TrimSpace(string(data)); tunnel.AgentdMachineIDPattern.MatchString(id) {
		return id, nil
	}
	return "", nil
}

// storeId is loadStoreId cached for the daemon's life; a miss is retried at most once per storeIdRetry.
func (s *appServer) storeId() string {
	s.storeIdMu.Lock()
	defer s.storeIdMu.Unlock()
	if s.storeIdValue == "" && time.Since(s.storeIdTriedAt) >= storeIdRetry {
		s.storeIdTriedAt = time.Now()
		s.storeIdValue, _ = loadStoreId()
	}
	return s.storeIdValue
}
