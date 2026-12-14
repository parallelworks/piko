//go:build ruleguard

// Package gorules holds custom go-ruleguard lint rules run through gocritic.
// See .golangci.yaml (linters.settings.gocritic.settings.ruleguard).
package gorules

import (
	"github.com/parallelworks/foundation/problem/problemrules"
	"github.com/quasilyte/go-ruleguard/dsl"
)

// foundation's rules keep internal errors out of problem responses.
func init() { dsl.ImportRules("", problemrules.Bundle) }

// noRawHumaError forbids huma's own errors: every API error is a foundation
// problem, so clients get one shape with a stable code.
func noRawHumaError(m dsl.Matcher) {
	m.Import("github.com/danielgtaylor/huma/v2")
	m.Match(`huma.$f($*_)`).
		Where(m["f"].Text.Matches(`^(Error\d{3}[A-Za-z]*|NewError|NewErrorWithContext)$`)).
		Report(`return a foundation problem (problem.Status(status, detail), or a type from piko's problems package) instead of huma.$f`)
	m.Match(`huma.ErrorModel{$*_}`).
		Report(`return a foundation problem (problem.Status(status, detail), or a type from piko's problems package) instead of a huma.ErrorModel`)
}

// noMsgfWithoutFormatArgs forbids zerolog's Msgf when there is nothing to format.
func noMsgfWithoutFormatArgs(m dsl.Matcher) {
	m.Match(`$log.Msgf($msg)`).
		Suggest(`$log.Msg($msg)`).
		Report(`Msgf with no format arguments formats for nothing and mangles a literal % in the message; use Msg instead`)
}

// envLookupsCentralized keeps environment reads in internal/env, parsed once.
func envLookupsCentralized(m dsl.Matcher) {
	m.Match(
		`os.Getenv($*_)`,
		`os.LookupEnv($*_)`,
	).
		Where(m.File().PkgPath.Matches(`^github\.com/parallelworks/piko`) &&
			!m.File().PkgPath.Matches(`/internal/env$`) &&
			!m.File().Name.Matches(`_test\.go`)).
		Report(`env var lookups must live in internal/env (parsed once), not scattered via os.Getenv/os.LookupEnv`)
}
