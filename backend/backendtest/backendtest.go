package backendtest

import (
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/backend"
)

type prefixBackend struct{ name, prefix string }

// Prefix is a backend owning the models whose IDs start with prefix.
func Prefix(name, prefix string) backend.Backend { return prefixBackend{name: name, prefix: prefix} }

func (b prefixBackend) Name() string { return b.name }

func (b prefixBackend) OwnsModel(model string) bool { return strings.HasPrefix(model, b.prefix) }
