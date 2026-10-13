package permissions

import (
	"encoding/json"
	"sync"
	"testing"
)

func TestEngineModeConcurrentAccess(t *testing.T) {
	e := NewEngine(ModeReadOnly, nil)
	args := json.RawMessage(`{"command":"ls"}`)

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		mode := ModeReadOnly
		for range 10000 {
			mode = mode.Cycle(true)
			e.SetMode(mode)
		}
	}()

	go func() {
		defer wg.Done()
		for range 10000 {
			e.Decide("Bash", args)
			_ = e.Mode()
		}
	}()

	wg.Wait()
}
