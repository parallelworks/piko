//go:build !darwin

package gocache

import "errors"

// clone leaves it to the copy, for which io.Copy has Linux share the blocks where the filesystem can.
func clone(_, _ string) error { return errors.ErrUnsupported }
