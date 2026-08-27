package code

import (
	"sync"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// Two goroutines reaching deliver for one turn, which the pump and a submit
// flushing parked events both do: a send must not race the terminal close.
func TestTurnChannelSurvivesConcurrentDelivery(t *testing.T) {
	p := &eventPump{turns: map[string]*boundTurn{}}
	turn := newBoundTurn(make(chan any, 4), "")
	p.turns["turn-1"] = turn

	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for range turn.ch {
		}
	}()

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			p.deliver("turn-1", turn, serverapi.StreamEvent{Type: "delta", TurnId: "turn-1"})
		})
	}
	wg.Go(func() {
		p.deliver("turn-1", turn, serverapi.StreamEvent{Type: "done", TurnId: "turn-1"})
	})
	wg.Wait()
	<-drained
}

// stop closes turns a submit may still be flushing into.
func TestStopRacesASendIntoATurn(t *testing.T) {
	p := &eventPump{turns: map[string]*boundTurn{}, donech: make(chan struct{}), cancel: func() {}}
	close(p.donech)
	turn := newBoundTurn(make(chan any, 4), "")
	p.turns["turn-1"] = turn

	go func() {
		for range turn.ch {
		}
	}()

	var wg sync.WaitGroup
	wg.Go(func() {
		for range 8 {
			turn.send(serverapi.StreamEvent{Type: "delta"})
		}
	})
	wg.Go(p.stop)
	wg.Wait()
}
