// Package hostkey holds the key and hostname this machine goes by, which tell machines on a shared store apart.
package hostkey

import "strings"

// resolve prefers a valid inherited key, then a platform hardware key,
// then the hostname. Hostname is looked up only as a last resort.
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
