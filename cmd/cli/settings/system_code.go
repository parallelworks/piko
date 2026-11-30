package settings

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"sync/atomic"

	"github.com/parallelworks/core/internal/fsutil"
)

// systemCodeFile is the machine-wide pw code settings file and the user who may write it: the machine's administrator.
type systemCodeFile struct {
	path  string
	owner uint32
}

// Atomic: a session's goroutines read it while a test swaps in its own.
var systemCode atomic.Pointer[systemCodeFile]

func init() { systemCode.Store(&systemCodeFile{path: "/etc/pw/code.json"}) }

// SystemCodePath is the machine-wide pw code settings file.
func SystemCodePath() string { return systemCode.Load().path }

// UseSystemCode makes path, written by owner, the machine-wide file until restore is called; tests stand in their own.
func UseSystemCode(path string, owner uint32) (restore func()) {
	prev := systemCode.Swap(&systemCodeFile{path: path, owner: owner})
	return func() { systemCode.Store(prev) }
}

// SystemCode is what the machine's administrator set in SystemCodePath.
type SystemCode struct {
	Sandbox SandboxRequirements
	// RemoteControl fills in what the user's own file leaves unset.
	RemoteControl *RemoteControlSettings
	// Managed hands remote control to the administrator alone: the user's file can't change it, and every request to
	// the daemon counts as remote, since anything on the machine that can reach the daemon runs as its user.
	Managed bool
}

// maxSystemCodeSize bounds the read of a file that holds a handful of settings.
const maxSystemCodeSize = 64 << 10

// LoadSystemCode reads SystemCodePath. A file someone other than the administrator could write counts as absent. One
// of the administrator's that pw can't read or parse counts as managed at the defaults, so a mistake in it closes the
// machine rather than handing remote control back to the user's file; so does a managed one whose remote control
// settings don't parse.
func LoadSystemCode() SystemCode {
	sc := systemCode.Load()
	data, err := readSystemCode(sc.path, sc.owner)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errSystemCodeUntrusted) {
		return SystemCode{}
	}
	failClosed := SystemCode{Managed: true, Sandbox: SandboxRequirements{Required: true}}
	if err != nil {
		return failClosed
	}
	var file *struct {
		Managed       bool            `json:"managed"`
		RemoteControl json.RawMessage `json:"remoteControl"`
		Sandbox       json.RawMessage `json:"sandbox"`
	}
	if json.Unmarshal(data, &file) != nil || file == nil {
		return failClosed
	}
	code := SystemCode{Managed: file.Managed}
	if len(file.Sandbox) > 0 && json.Unmarshal(file.Sandbox, &code.Sandbox) != nil {
		code.Sandbox = failClosed.Sandbox
	}
	var remote RemoteControlSettings
	if len(file.RemoteControl) > 0 && json.Unmarshal(file.RemoteControl, &remote) == nil {
		code.RemoteControl = &remote
	}
	return code
}

var (
	errSystemCodeUntrusted  = errors.New("not a file only its administrator can write")
	errSystemCodeNotRegular = errors.New("not a regular file")
)

// readSystemCode checks the file it opened, not the path, so nothing swapped in after the check is read.
func readSystemCode(path string, owner uint32) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// Something other than a file here, such as a ConfigMap mounted at the file's path, is the administrator's mistake,
	// so it closes the machine like a file that doesn't parse.
	if !info.Mode().IsRegular() {
		return nil, errSystemCodeNotRegular
	}
	uid, ok := fsutil.OwnerUID(info)
	if info.Mode().Perm()&0o022 != 0 || !ok || uid != owner {
		return nil, errSystemCodeUntrusted
	}
	return io.ReadAll(io.LimitReader(f, maxSystemCodeSize))
}
