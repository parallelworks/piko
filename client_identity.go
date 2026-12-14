package piko

import "github.com/parallelworks/piko/host"

func aiRequestHeaders(allocation string) map[string]string {
	headers := map[string]string{
		"User-Agent": host.Current().UserAgent(),
	}
	if allocation != "" {
		headers["X-Allocation"] = allocation
	}
	return headers
}
