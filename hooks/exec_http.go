package hooks

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
)

// runHTTP POSTs the payload to the hook URL; the response body follows the
// same reply schema as command-hook stdout. Transport failures and non-2xx
// statuses are non-blocking errors.
func runHTTP(ctx context.Context, deps Deps, allowedEnvVars []string, def HookDef, payload []byte) execResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, def.URL, bytes.NewReader(payload))
	if err != nil {
		return execResult{err: err}
	}
	req.Header.Set("Content-Type", "application/json")

	lookup := deps.LookupEnv
	if lookup == nil {
		lookup = env.Lookup
	}
	for k, v := range def.Headers {
		expanded, err := expandEnv(v, allowedEnvVars, lookup)
		if err != nil {
			return execResult{err: fmt.Errorf("header %s: %w", k, err)}
		}
		req.Header.Set(k, expanded)
	}

	resp, err := deps.HTTPClient.Do(req)
	if err != nil {
		return execResult{err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHookOutputBytes+1))
	if err != nil {
		return execResult{err: err}
	}
	truncated := len(body) > maxHookOutputBytes
	if truncated {
		body = body[:maxHookOutputBytes]
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return execResult{exitCode: 1, stderr: fmt.Appendf(nil, "%s: %s", resp.Status, firstLine(body))}
	}
	return execResult{stdout: body, truncated: truncated}
}
