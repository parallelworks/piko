package registrybroker

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/parallelworks/core/internal/netguard"
)

func directDialer() *net.Dialer {
	return &net.Dialer{Timeout: 5 * time.Second, Control: netguard.Control(requirePublicIP)}
}

func directTransport() *http.Transport {
	d := directDialer()
	return &http.Transport{
		DialContext:            d.DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression:     true,
		MaxResponseHeaderBytes: 32 << 10,
		MaxConnsPerHost:        maxConcurrent,
		MaxIdleConns:           maxConcurrent,
		IdleConnTimeout:        30 * time.Second,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  10 * time.Second,
	}
}

var globalIPv6 = netip.MustParsePrefix("2000::/3")

// Special-use ranges beyond those checked by netguard.RequirePublic.
var excluded = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("3fff::/20"),
}

func requirePublicIP(ip netip.Addr) error {
	if !ip.IsGlobalUnicast() || ip.Zone() != "" || (ip.Is6() && !globalIPv6.Contains(ip)) {
		return netguard.ErrNotPublic
	}
	for _, prefix := range excluded {
		if prefix.Contains(ip) {
			return netguard.ErrNotPublic
		}
	}
	return netguard.RequirePublic(ip)
}
