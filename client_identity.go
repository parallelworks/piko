package code

import "github.com/parallelworks/core/cmd/cli/cmd/code/host"

func aiRequestHeaders(allocation string) map[string]string {
	headers := map[string]string{
		"User-Agent": host.Current().UserAgent(),
	}
	if allocation != "" {
		headers["X-Allocation"] = allocation
	}
	return headers
}
