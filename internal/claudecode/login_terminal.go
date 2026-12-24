package claudecode

import (
	"context"
	"os/exec"
	"slices"

	"github.com/parallelworks/piko/internal/logincli"
)

type LoginTerminalState = logincli.State

func LoginTerminalSupported() bool { return logincli.Supported() }

// LoginTerminal is `claude auth login` attached to a terminal.
type LoginTerminal struct {
	*logincli.Terminal
	config Config
}

func StartLoginTerminal(ctx context.Context, account string, policy Policy, columns, rows uint16) (*LoginTerminal, error) {
	var cmd *exec.Cmd
	terminal, err := logincli.Start(ctx, columns, rows, func(ctx context.Context) (*exec.Cmd, error) {
		var err error
		cmd, err = LoginCommand(ctx, account, policy)
		return cmd, err
	})
	if err != nil {
		return nil, err
	}
	return &LoginTerminal{Terminal: terminal, config: Config{Policy: policy, Binary: cmd.Path, Workspace: cmd.Dir, Env: slices.Clone(cmd.Env)}}, nil
}

func (l *LoginTerminal) Config() Config {
	config := l.config
	config.Env = slices.Clone(config.Env)
	return config
}
