package antigravity

import (
	"context"
	"fmt"
	"os"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

// Completion is a reply agy wrote with no tools, and what it cost.
type Completion struct {
	Text  string
	Usage *acp.Usage
}

// Complete asks agy for one reply in a tool-less folder of its own under dir, with system as its whole system prompt. An empty model or effort keeps agy's.
func Complete(ctx context.Context, dir string, cfg Config, model, effort, system, prompt string, progress func()) (Completion, error) {
	folder, err := os.MkdirTemp(dir, "complete-")
	if err != nil {
		return Completion{}, err
	}
	defer os.RemoveAll(folder)
	cfg.Home = Home(folder)
	if err := cfg.Home.Prepare(system, nil); err != nil {
		return Completion{}, err
	}
	p, err := Start(ctx, cfg)
	if err != nil {
		return Completion{}, err
	}
	defer p.Shutdown()
	session, err := p.New(ctx)
	if err != nil {
		return Completion{}, err
	}
	if model != "" && model != session.Options.Model {
		if !session.Options.Offers(OptionModel, model) {
			return Completion{}, fmt.Errorf("Antigravity doesn't offer the model %s", model)
		}
		if session.Options, err = p.Set(ctx, session.ID, OptionModel, model); err != nil {
			return Completion{}, err
		}
	}
	if effort != "" && effort != session.Options.Effort && session.Options.Offers(OptionEffort, effort) {
		if _, err := p.Set(ctx, session.ID, OptionEffort, effort); err != nil {
			return Completion{}, err
		}
	}
	var text strings.Builder
	resp, err := p.Prompt(ctx, session.ID, []acp.ContentBlock{acp.TextBlock(prompt)}, func(u acp.SessionUpdate) {
		if progress != nil {
			progress()
		}
		if chunk := u.AgentMessageChunk; chunk != nil && chunk.Content.Text != nil {
			text.WriteString(chunk.Content.Text.Text)
		}
	})
	if err != nil {
		return Completion{Usage: resp.Usage}, err
	}
	// A summary or a name cut short is worse than none, though it still cost its usage.
	if resp.StopReason != acp.StopReasonEndTurn {
		return Completion{Usage: resp.Usage}, fmt.Errorf("Antigravity stopped the reply early (%s)", resp.StopReason)
	}
	return Completion{Text: text.String(), Usage: resp.Usage}, nil
}
