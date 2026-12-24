package gocache

import "golang.org/x/sys/unix"

// clone makes dst a copy of src that shares its disk blocks until either is written; a write to one never reaches the other.
func clone(dst, src string) error { return unix.Clonefile(src, dst, 0) }
