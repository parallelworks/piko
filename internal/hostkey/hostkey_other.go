//go:build !darwin

package hostkey

// hardwareHostKey has nothing steadier than the hostname to offer here: a
// cluster's nodes keep theirs, and booting many of them from one image can
// give them all the same /etc/machine-id.
func hardwareHostKey() (string, bool) { return "", false }
