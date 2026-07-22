package code

import "github.com/parallelworks/core/cmd/cli/build"

func aiRequestHeaders(allocation string) map[string]string {
	headers := map[string]string{
		"User-Agent": "pw-code/" + build.BuildVersion,
	}
	if allocation != "" {
		headers["X-Allocation"] = allocation
	}
	return headers
}
