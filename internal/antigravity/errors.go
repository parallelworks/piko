package antigravity

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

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

// errStartTimeout is the cause of a start agy never answered, which classify words as agy's.
var errStartTimeout = errors.New("the CLI didn't answer within 30 seconds of starting")

var errSteerRefused = errors.New("Antigravity didn't take the message into its running turn")

// ErrNotFound is agy no longer holding a conversation piko asked for.
var ErrNotFound = errors.New("Antigravity no longer has this conversation")

const (
	codeAuthRequired     = -32000
	codeResourceNotFound = -32002
)

// classify is err as piko acts on it, or in agy's own words rather than the JSON they came in.
func classify(err error) error {
	request, ok := errors.AsType[*acp.RequestError](err)
	if !ok {
		return err
	}
	switch request.Code {
	case codeAuthRequired:
		return ErrSignInRequired
	case codeResourceNotFound:
		return ErrNotFound
	}
	var data struct {
		Error string `json:"error"`
	}
	// agy's own refusals say why in the message; a failure inside it has a message naming only its kind, and the reason in the data.
	_ = json.Unmarshal(request.Data, &data)
	detail := cmp.Or(data.Error, request.Message)
	if detail == "" {
		return err
	}
	return &requestError{request: request, detail: detail}
}

// answerError is an error agy answered a prompt with, unlike one the connection makes up as it closes or fails to write. It holds even when agy stops right after.
type answerError struct{ error }

// requestError is a request agy failed, in the words it gave.
type requestError struct {
	request *acp.RequestError
	detail  string
}

func (e *requestError) Error() string { return "Antigravity: " + e.detail }

func (e *requestError) Unwrap() error { return e.request }

// failureCode is the status agy names a failure of the model's API by, as in "RESOURCE_EXHAUSTED (code 429): …".
var failureCode = regexp.MustCompile(`\(code (\d{3})\)`)

// networkFailure is in agy's words for a model it couldn't reach, which name no status.
const networkFailure = "network issue"

// failedRequestError is a request to the model that failed for reason, in agy's words, as piko acts on it.
func failedRequestError(reason string) error {
	code := 0
	if match := failureCode.FindStringSubmatch(reason); match != nil {
		code, _ = strconv.Atoi(match[1])
	}
	switch {
	case code == http.StatusUnauthorized:
		return fmt.Errorf("%w (%s)", ErrSignInRequired, reason)
	case code == http.StatusTooManyRequests || code >= http.StatusInternalServerError || code == 0 && strings.Contains(reason, networkFailure):
		return &OutageError{reason: reason}
	case code == 0 || code == http.StatusBadRequest || code == http.StatusRequestEntityTooLarge:
		return &RefusedError{reason: reason}
	}
	return errors.New("Antigravity: " + reason)
}

// OutageError is a request to the model that failed while its API was overloaded, out of quota, failing or out of reach.
type OutageError struct{ reason string }

func (e *OutageError) Error() string { return "Antigravity: " + e.reason }

// OutageResumeAt is unknown, as agy doesn't say.
func (*OutageError) OutageResumeAt() time.Time { return time.Time{} }

// RefusedError is a request to the model that failed over what it held, so it fails again each time it's sent.
type RefusedError struct{ reason string }

func (e *RefusedError) Error() string { return "Antigravity: " + e.reason }
