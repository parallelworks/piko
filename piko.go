// Package piko exposes the commands and error formatting needed to embed Piko.
package piko

import (
	"github.com/parallelworks/piko/internal/agents"
	pikoapp "github.com/parallelworks/piko/internal/piko"
)

// Cmd runs Piko. An embedding CLI can configure it before adding it to its command tree.
var Cmd = pikoapp.Cmd

// AgentsCmd runs the agents command, which browses and manages Piko sessions on this machine.
var AgentsCmd = agents.Cmd

// ApiErrorMessage returns a user-facing API error message when one is available.
func ApiErrorMessage(err error) string {
	return pikoapp.ApiErrorMessage(err)
}
