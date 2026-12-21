package antigravity

import (
	"errors"

	acp "github.com/coder/acp-go-sdk"
)

// ErrNotInstalled is agy missing from this computer.
var ErrNotInstalled = errors.New("the Antigravity CLI (agy) isn't installed on this computer; install it from https://antigravity.google/download")

// ErrExited is agy stopping while piko still needed it.
var ErrExited = errors.New("the Antigravity CLI stopped")

// ErrSignInRequired is agy refusing a request until its user signs in.
var ErrSignInRequired error = signInRequiredError{}

type signInRequiredError struct{}

func (signInRequiredError) Error() string {
	return "Antigravity is not signed in; run `agy login` in a terminal on this computer, then try again"
}

func (signInRequiredError) SignInRequired() bool { return true }

// ErrNoTurn is a steer for a conversation with no turn running.
var ErrNoTurn = errors.New("no Antigravity turn is running to take the message")

var errSteerRefused = errors.New("Antigravity didn't take the message into its running turn")

// ErrNotFound is agy no longer holding a conversation piko asked for.
var ErrNotFound = errors.New("Antigravity no longer has this conversation")

const (
	codeAuthRequired     = -32000
	codeResourceNotFound = -32002
)

func classify(err error) error {
	if request, ok := errors.AsType[*acp.RequestError](err); ok {
		switch request.Code {
		case codeAuthRequired:
			return ErrSignInRequired
		case codeResourceNotFound:
			return ErrNotFound
		}
	}
	return err
}
