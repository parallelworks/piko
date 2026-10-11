package code

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// SendMessageTool lets a subagent surface an interim message to the main
// session that delegated its task, without ending the task. Registered only on
// child agents.
type SendMessageTool struct {
	send func(message string) bool
}

type sendMessageArgs struct {
	Message string `json:"message"`
}

func (t *SendMessageTool) Name() string { return "SendMessage" }

func (t *SendMessageTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "SendMessage", Arg: "message"}
}

func (t *SendMessageTool) Description() string {
	return "Send a short interim message to the main session that delegated this task — a load-bearing finding, a blocker, or a scope concern you can keep working past. It is delivered at the main session's next model boundary; you get no reply mid-task, and any direction arrives later as a follow-up message in this conversation. Keep working after sending. Do not use this for progress chatter or for your final summary (return that normally)."
}

func (t *SendMessageTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"message": map[string]any{
				"type":        "string",
				"description": "The message for the main session.",
			},
		},
		"required": []string{"message"},
	}
}

func (t *SendMessageTool) Execute(_ context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[sendMessageArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Message == "" {
		return "", errors.New("message is required")
	}
	if !t.send(args.Message) {
		return "The main session is no longer listening (it was cleared or replaced): your message was not delivered and no direction will come back. Finish what you can on your own and return your summary.", nil
	}
	return "Message queued for the main session.", nil
}
