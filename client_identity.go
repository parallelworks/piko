package code

import "github.com/parallelworks/core/cmd/cli/build"

func aiRequestHeaders(allocation string) map[string]string {
	headers := map[string]string{
		"User-Agent": "pw-code/" + build.Version,
	}
	if allocation != "" {
		headers["X-Allocation"] = allocation
	}
	return headers
}
