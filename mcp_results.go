package code

import (
	"context"
	"encoding/json"

	"github.com/parallelworks/core/cmd/cli/cmd/code/mcpclient"
)

type mcpResultTool struct {
	mcpclient.Tool
	execute func(context.Context, json.RawMessage) (mcpclient.Result, error)
}

func wrapMCPTool(tool mcpclient.Tool) ToolImpl {
	if rich, ok := tool.(interface {
		ExecuteResult(context.Context, json.RawMessage) (mcpclient.Result, error)
	}); ok {
		return mcpResultTool{Tool: tool, execute: rich.ExecuteResult}
	}
	return tool
}

func (tool mcpResultTool) ExecuteResult(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	raw, err := tool.execute(ctx, args)
	result := ToolResult{Text: raw.Text, IsError: raw.IsError}
	for _, image := range raw.Images {
		addToolImage(&result, image)
	}
	return result, err
}

func (tool mcpResultTool) ConcurrencySafe() bool {
	c, ok := tool.Tool.(concurrentTool)
	return ok && c.ConcurrencySafe()
}
