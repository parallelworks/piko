package piko

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/tunnel"
)

// machineIdPath carries the machine for the same reason the socket does: a
// shared cluster home must not give every login node one identity.
func machineIdPath() (string, error) {
	return machineIdPathFor(hostkey.Current())
}

func machineIdPathFor(key string) (string, error) {
	return appdirs.StatePath("code-" + key + ".machine-id")
}

// loadMachineId returns this machine's stable id, minting it on first use. The
// platform lists the machine under it, so it survives daemon restarts.
func loadMachineId() (string, error) {
	path, err := machineIdPath()
	if err != nil {
		return "", err
	}
	id, err := readMachineId(path)
	if id != "" || err != nil {
		return id, err
	}
	// Older builds filed the id under the hostname; keeping it keeps this
	// machine's listing and the links into its sessions.
	if legacy, err := machineIdPathFor(currentHostname()); err == nil && legacy != path {
		if id, err = readMachineId(legacy); err != nil {
			return "", err
		}
	}
	if id == "" {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		id = hex.EncodeToString(buf)
	}
	if err := saveMachineId(path, id); err != nil {
		return "", err
	}
	return id, nil
}

// readMachineId reads the id at path, empty when the file is missing or
// garbled. Only those are replaced: a read that merely failed (an NFS home
// blip) would otherwise re-mint the id and list the machine anew.
func readMachineId(path string) (string, error) {
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if id := strings.TrimSpace(string(data)); tunnel.AgentdMachineIDPattern.MatchString(id) {
			return id, nil
		}
	case !errors.Is(err, fs.ErrNotExist):
		return "", err
	}
	return "", nil
}

func saveMachineId(path, id string) error {
	if err := appdirs.EnsureParent(path); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, []byte(id+"\n"), 0o600)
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
