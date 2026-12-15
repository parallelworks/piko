package toolcalls

import (
	"reflect"
	"strconv"
	"testing"

	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func testIDs() func() string {
	n := 0
	return func() string {
		n++
		return "generated-" + strconv.Itoa(n)
	}
}

func delta(idx int64, id, name, args string) parallelworks.ToolCall {
	return parallelworks.ToolCall{
		Index: &idx, ID: &id, Type: new("function"),
		Function: parallelworks.FunctionCall{Name: name, Arguments: args},
	}
}

func TestToolCallArgumentsAssembleFromChunks(t *testing.T) {
	acc := New(testIDs(), nil)
	if calls := acc.Complete(); calls != nil {
		t.Fatalf("empty accumulator returned %v, want nil", calls)
	}
	acc.Add([]parallelworks.ToolCall{delta(0, "call_123", "grep_search", `{"pattern":"par`)}, nil)
	acc.Add([]parallelworks.ToolCall{{Index: new(int64(0)), Function: parallelworks.FunctionCall{Arguments: `ity","path":"fixture.txt"`}}}, nil)
	acc.Add([]parallelworks.ToolCall{{Function: parallelworks.FunctionCall{Arguments: `,"output_mode":"count"}`}}}, nil)

	want := []parallelworks.ToolCall{delta(0, "call_123", "grep_search", `{"pattern":"parity","path":"fixture.txt","output_mode":"count"}`)}
	if got := acc.Complete(); !reflect.DeepEqual(got, want) {
		t.Fatalf("assembled calls = %+v, want %+v", got, want)
	}
}

func TestToolCallsInOneTurnAssembleSeparately(t *testing.T) {
	acc := New(testIDs(), nil)
	read := delta(1, "call_read", "ReadFile", `{"path":"fixture.txt"}`)
	acc.Add([]parallelworks.ToolCall{
		delta(4, "", "", `{"pattern":"parity"`),
		read,
		delta(4, "call_grep", "GrepSearch", `,"path":"fixture.txt"}`),
	}, nil)
	want := []parallelworks.ToolCall{read, delta(4, "call_grep", "GrepSearch", `{"pattern":"parity","path":"fixture.txt"}`)}
	if got := acc.Complete(); !reflect.DeepEqual(got, want) {
		t.Fatalf("assembled calls = %+v, want %+v", got, want)
	}
}

func TestCallsWithoutAnIndexAreToldApart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		first  *string
		second *string
	}{
		{"by ID", new("a"), new("b")},
		{"by name", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acc := New(testIDs(), nil)
			acc.Add([]parallelworks.ToolCall{
				{ID: tc.first, Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":`}},
				{Function: parallelworks.FunctionCall{Arguments: `"a.go"}`}},
				{ID: tc.second, Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"b.go"}`}},
			}, nil)
			calls := acc.Complete()
			if len(calls) != 2 || calls[0].Function.Arguments != `{"path":"a.go"}` || calls[1].Function.Arguments != `{"path":"b.go"}` {
				t.Fatalf("unexpected calls: %+v", calls)
			}
			if calls[0].Index != nil || calls[1].Index != nil {
				t.Fatal("internal positions leaked into unindexed calls")
			}
		})
	}
}

func TestUnindexedCallsUseIDsBeforeNames(t *testing.T) {
	acc := New(testIDs(), nil)
	acc.Add([]parallelworks.ToolCall{
		{ID: new("a"), Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{`}},
		{ID: new("a"), Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `}`}},
		{ID: new("b"), Function: parallelworks.FunctionCall{Arguments: `{`}},
		{Function: parallelworks.FunctionCall{Name: "GrepSearch", Arguments: `}`}},
	}, nil)
	want := []parallelworks.ToolCall{
		{ID: new("a"), Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{}`}},
		{ID: new("b"), Function: parallelworks.FunctionCall{Name: "GrepSearch", Arguments: `{}`}},
	}
	if got := acc.Complete(); !reflect.DeepEqual(got, want) {
		t.Fatalf("assembled calls = %+v, want %+v", got, want)
	}
}

func TestWithoutReadinessLateProviderIDWins(t *testing.T) {
	acc := New(testIDs(), nil)
	acc.Add([]parallelworks.ToolCall{delta(0, "", "ReadFile", `{}`), delta(1, "b", "ReadFile", `{}`)}, nil)
	acc.Add([]parallelworks.ToolCall{delta(0, "a", "", "")}, nil)
	calls := acc.Complete()
	if len(calls) != 2 || calls[0].ID == nil || *calls[0].ID != "a" {
		t.Fatalf("assigned an ID before the provider finished streaming: %+v", calls)
	}
}

func TestACallWithoutAnIDGetsOneOfPws(t *testing.T) {
	var ready []parallelworks.ToolCall
	acc := New(testIDs(), func(tc parallelworks.ToolCall) { ready = append(ready, tc) })
	first := delta(0, "", "ReadFile", `{}`)
	first.ID = nil
	acc.Add([]parallelworks.ToolCall{first}, nil)
	if len(ready) != 0 {
		t.Fatal("valid arguments alone should not trigger dispatch")
	}
	acc.Add([]parallelworks.ToolCall{delta(1, "", "ReadFile", `{}`)}, nil)
	want := []parallelworks.ToolCall{delta(0, "generated-1", "ReadFile", `{}`), delta(1, "generated-2", "ReadFile", `{}`)}
	if !reflect.DeepEqual(ready, want[:1]) {
		t.Fatalf("ready = %+v, want first call", ready)
	}
	if got := acc.Complete(); !reflect.DeepEqual(got, want) || len(ready) != 1 {
		t.Fatalf("completion changed IDs or dispatched the last call: %+v, ready: %+v", got, ready)
	}
}

func TestDoneOverridesInferredReadinessWithinEvent(t *testing.T) {
	var ready []parallelworks.ToolCall
	acc := New(testIDs(), func(tc parallelworks.ToolCall) { ready = append(ready, tc) })
	deltas := []parallelworks.ToolCall{delta(0, "a", "ReadFile", `{}`), delta(1, "b", "ReadFile", `{}`)}
	done := []parallelworks.ToolCall{delta(0, "a", "ReadFile", `{"path":"a.go"}`)}
	acc.Add(deltas, done)
	acc.Add(nil, done)
	if !reflect.DeepEqual(ready, done) {
		t.Fatalf("expected one dispatch with explicit arguments, got %+v", ready)
	}
	if got := acc.Complete(); !reflect.DeepEqual(got, deltas) {
		t.Fatalf("done should not replace accumulated deltas: %+v", got)
	}
}

func TestDoneWaitsForEarlierCalls(t *testing.T) {
	var ready []parallelworks.ToolCall
	acc := New(testIDs(), func(tc parallelworks.ToolCall) { ready = append(ready, tc) })
	first := delta(2, "a", "ReadFile", `{"path":`)
	second := delta(5, "b", "ReadFile", `{}`)
	acc.Add([]parallelworks.ToolCall{first, second}, nil)
	acc.Add(nil, []parallelworks.ToolCall{second, first})
	if len(ready) != 0 {
		t.Fatalf("malformed first call should hold back the second: %+v", ready)
	}
	first.Function.Arguments = `{"path":"a.go"}`
	acc.Add(nil, []parallelworks.ToolCall{first})
	if !reflect.DeepEqual(ready, []parallelworks.ToolCall{first, second}) {
		t.Fatalf("calls not dispatched in index order: %+v", ready)
	}
}
