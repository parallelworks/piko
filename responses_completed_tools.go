package code

import (
	"encoding/json"

	"github.com/openai/openai-go/v3/responses"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func completedResponseToolCalls(output []responses.ResponseOutputItemUnion) []parallelworks.ToolCall {
	var calls []parallelworks.ToolCall
	for _, item := range output {
		if item.Type != "function_call" {
			continue
		}
		var call struct {
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(item.RawJSON()), &call); err != nil || call.CallID == "" || call.Name == "" {
			continue
		}
		callID := call.CallID
		callType := "function"
		calls = append(calls, parallelworks.ToolCall{
			ID:   &callID,
			Type: &callType,
			Function: parallelworks.FunctionCall{
				Name:      call.Name,
				Arguments: call.Arguments,
			},
		})
	}
	return calls
}
