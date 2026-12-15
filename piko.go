// Package piko exposes the commands and error formatting needed to embed Piko.
package piko

import pikoapp "github.com/parallelworks/piko/internal/piko"

// Cmd runs Piko. An embedding CLI can configure it before adding it to its command tree.
var Cmd = pikoapp.Cmd

// ApiErrorMessage returns a user-facing API error message when one is available.
func ApiErrorMessage(err error) string {
	return pikoapp.ApiErrorMessage(err)
}
