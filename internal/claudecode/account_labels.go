package claudecode

import (
	"context"
	"errors"
)

var ErrAccountNameTaken = errors.New("another Claude account already uses this name")

func AccountLabel(name string) string { return accounts.Label(name) }

func AccountDisplayNames(names []string) map[string]string { return accounts.DisplayNames(names) }

func RenameAccount(ctx context.Context, name, label string) error {
	return accounts.Rename(ctx, name, label)
}
