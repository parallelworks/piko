package code

import "github.com/parallelworks/core/cmd/cli/cmd/code/backend"

const backendNative = "native"

type nativeBackend struct{}

func (nativeBackend) Name() string { return backendNative }

func (nativeBackend) OwnsModel(string) bool { return true }

var backends, errBackends = backend.NewRegistry(nativeBackend{}, claudeCodeBackend{})

func runsOnClaudeCode(model string) bool {
	return backends.ForModel(model).Name() == backendClaudeCode
}
