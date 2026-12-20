// Command agy is the fake Antigravity CLI piko's tests run.
package main

import (
	"context"

	"github.com/parallelworks/piko/internal/fakeagy"
)

func main() {
	fakeagy.Main(context.Background())
}
