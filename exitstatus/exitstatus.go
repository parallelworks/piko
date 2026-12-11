// Package exitstatus lets a command exit with a status other than 1, for a caller that tells failures apart by it.
package exitstatus

// Error ends the CLI with Code. The binary that runs piko's commands reads it through CLIExitCode and CLIExitSilent.
type Error struct {
	Err    error
	Code   int
	Silent bool
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) CLIExitCode() int { return e.Code }

func (e *Error) CLIExitSilent() bool { return e.Silent }
