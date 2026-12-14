//go:build windows

package piko

func restrictiveUmask() (restore func()) {
	return func() {}
}
