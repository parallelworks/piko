package permissions

import (
	"encoding/json"
	"sync"
	"testing"
)

func TestEngineModeConcurrentAccess(t *testing.T) {
	e := NewEngine(ModeReadOnly, nil)
	args := json.RawMessage(`{"command":"ls"}`)
	sets := [][]Rule{{{Raw: "Bash(ls:*)", Kind: KindAllow}}, {{Raw: "Bash(ls:*)", Kind: KindDeny}}}
	e.SetRules(sets[0])

	var wg sync.WaitGroup
	wg.Add(3)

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
		for i := range 10000 {
			e.SetRules(sets[i%2])
		}
	}()

	go func() {
		defer wg.Done()
		for range 10000 {
			// Rule sets swap whole, so a decision sees the allow rule or the deny rule, never neither and a prompt.
			if d := e.Decide("Bash", args); d.NeedsConfirm {
				t.Errorf("a decision read no rule set: %+v", d)
				return
			}
			_ = e.Mode()
		}
	}()

	wg.Wait()
}
