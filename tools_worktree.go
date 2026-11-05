package code

import (
	"context"
	"encoding/json"
)

type EnterWorktreeTool struct{ host worktreeHost }

type enterWorktreeArgs struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func (t *EnterWorktreeTool) Name() string { return "EnterWorktree" }

func (t *EnterWorktreeTool) Description() string {
	if t.host.entersOnly() {
		return `Moves you into an existing git worktree under the repository's .agents/worktrees, for work the user or your task asks to happen there. Your working directory and write access go with you; the session and other agents stay where they are.

You can't create a worktree with this tool. The path must be a worktree of the repository you started in, under .agents/worktrees (see git worktree list).

While you work in a worktree, edits to the checkout you left are refused, as are commands that run in it or point git at it.`
	}
	return `Use this tool ONLY when the user, or project instructions or memory, explicitly ask you to work in a worktree. It moves the session into a git worktree: the working directory, write access and project configuration (AGENTS.md, settings, permission rules, hooks, skills) go with it.

Do not use it to create or switch branches, or for an ordinary bug fix or feature; use git for those unless a worktree is asked for.

- With name, or neither parameter: creates a worktree at .agents/worktrees/<name> in the repository's main checkout, on a new branch named worktree-<name>, and moves the session into it. It starts from the repository's default branch (origin/<default-branch>, fetched when it is a day old) unless the worktree.baseRef setting is "head", which starts it from the current HEAD. A worktree of that name that already exists is reopened. A configured WorktreeCreate hook makes the worktree instead of git. Not allowed while the session already works in a worktree.
- With path: moves the session into a worktree that already exists, such as one you just made with git worktree add. It must appear in git worktree list for the repository the session started in. Entering one outside .agents/worktrees asks the user first. From a worktree, the session can only switch into another one under .agents/worktrees; the one it leaves is no longer writable.

While the session works in a worktree, edits to the checkout it left are refused, as are commands that run in it, point git at it, or whose git use pw code can't verify from the command's text. Leave with ExitWorktree.`
}

func (t *EnterWorktreeTool) Parameters() map[string]any {
	path := map[string]any{
		"type":        "string",
		"description": "Path to an existing worktree to move into instead of creating one. It must appear in git worktree list for the repository the session started in. Mutually exclusive with name.",
	}
	if t.host.entersOnly() {
		path["description"] = "Path to an existing worktree of the repository you started in, under its .agents/worktrees."
		return map[string]any{
			"type":       "object",
			"properties": map[string]any{"path": path},
			"required":   []string{"path"},
		}
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Optional name for a new worktree. Each /-separated part may hold only letters, digits, dots, underscores and dashes; 64 characters at most. A random name is used when neither name nor path is given. Mutually exclusive with path.",
			},
			"path": path,
		},
	}
}

func (t *EnterWorktreeTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[enterWorktreeArgs](rawArgs)
	if err != nil {
		return "", err
	}
	return t.host.enterWorktree(ctx, args.Name, args.Path)
}

type ExitWorktreeTool struct{ host worktreeHost }

type exitWorktreeArgs struct {
	Action         string `json:"action"`
	DiscardChanges bool   `json:"discard_changes"`
}

func (t *ExitWorktreeTool) Name() string { return "ExitWorktree" }

func (t *ExitWorktreeTool) Description() string {
	return `Leave the worktree EnterWorktree moved you into and return to the directory you started in. Without an active worktree session it changes nothing.

Use it only when the user asks to exit or leave the worktree, or to go back; do not call it on your own.

- action "keep": leaves the worktree and its branch on disk, for work the user wants to come back to or keep.
- action "remove": deletes the worktree and its branch, for work that is done or abandoned. Only a worktree EnterWorktree created or reopened by name in this session can be removed; use "keep" for one entered by path. When the worktree has uncommitted files or commits since it was created, the tool refuses and lists them: confirm with the user before calling again with discard_changes: true. A worktree a WorktreeCreate hook made always needs discard_changes: true, since pw code can't check it for work.`
}

func (t *ExitWorktreeTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"keep", "remove"},
				"description": `"keep" leaves the worktree and its branch on disk; "remove" deletes both.`,
			},
			"discard_changes": map[string]any{
				"type":        "boolean",
				"description": `Required true with action "remove" when the worktree has uncommitted files or new commits, or a WorktreeCreate hook made it; the tool refuses and says why otherwise.`,
			},
		},
		"required": []string{"action"},
	}
}

func (t *ExitWorktreeTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[exitWorktreeArgs](rawArgs)
	if err != nil {
		return "", err
	}
	return t.host.exitWorktree(ctx, args.Action, args.DiscardChanges)
}
