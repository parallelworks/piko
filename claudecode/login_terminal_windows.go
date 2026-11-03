package claudecode

import (
	"os"

	"github.com/creack/pty"
)

func LoginTerminalSupported() bool { return false }

func prepareLoginTerminal(*os.File) (*os.File, error)    { return nil, pty.ErrUnsupported }
func resizeLoginTerminal(*os.File, uint16, uint16) error { return pty.ErrUnsupported }
