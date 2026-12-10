package backend

import (
	"errors"
	"time"
)

// UsageLimitError is a request refused because the account's usage window is spent, which nothing in the prompt causes.
type UsageLimitError interface {
	error
	UsageLimitResetsAt() time.Time
}

// OutageError is a request a backend stopped retrying while its provider was overloaded, failing or out of reach.
type OutageError interface {
	error
	OutageResumeAt() time.Time
}

// SignInError is a request that needs the user to sign in to the backend's account first.
type SignInError interface {
	error
	SignInRequired() bool
}

func IsUsageLimit(err error) bool {
	_, ok := errors.AsType[UsageLimitError](err)
	return ok
}

func IsOutage(err error) bool {
	_, ok := errors.AsType[OutageError](err)
	return ok
}

func IsSignInRequired(err error) bool {
	e, ok := errors.AsType[SignInError](err)
	return ok && e.SignInRequired()
}
