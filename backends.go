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

func registeredBackends[T any]() []T {
	var all []T
	for _, name := range backends.Names() {
		if b, ok := backends.ForName(name); ok {
			if t, ok := b.(T); ok {
				all = append(all, t)
			}
		}
	}
	return all
}
