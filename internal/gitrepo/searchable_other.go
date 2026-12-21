//go:build !unix

package gitrepo

// searchable reports a path git can search: Git for Windows drops X_OK from access(), so any entry counts.
func searchable(path string) bool {
	return exists(path)
}
