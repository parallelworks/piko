//go:build windows

package code

func restrictiveUmask() (restore func()) {
	return func() {}
}
