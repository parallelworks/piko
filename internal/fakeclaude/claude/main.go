// Command claude is the fake claude CLI pw code's tests run.
package main

import (
	"context"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/fakeclaude"
)

func main() {
	fakeclaude.Main(context.Background())
}
