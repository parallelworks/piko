// Package hostkey resolves the machine key used to distinguish daemons on a shared store.
package hostkey

import "strings"

// Resolve prefers a valid inherited key, then a platform hardware key,
// then the hostname. Hostname is looked up only as a last resort.
func Resolve(inherited string, hostname func() (string, error)) string {
	return resolve(inherited, hardwareHostKey, hostname)
}

func resolve(inherited string, hardwareKey func() (string, bool), hostname func() (string, error)) string {
	if validHostKey(inherited) {
		return inherited
	}
	if key, ok := hardwareKey(); ok {
		return key
	}
	return HostnameOrLocal(hostname())
}

// validHostKey keeps an inherited key to one plain path segment.
func validHostKey(key string) bool {
	return key != "" && key != "." && key != ".." && !strings.ContainsAny(key, `/\`)
}

// HostnameOrLocal returns the hostname or "local" if the lookup failed or came back empty.
func HostnameOrLocal(host string, err error) string {
	if err != nil || host == "" {
		return "local"
	}
	return host
}
