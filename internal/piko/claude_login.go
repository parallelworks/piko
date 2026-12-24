package piko

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/logincli"
	"github.com/parallelworks/piko/problems"
)

var (
	errClaudeLoginNotFound = problems.ClaudeLoginUnavailable.New("Claude Code sign-in is no longer available")
	errClaudeLoginLimit    = problems.ClaudeLoginLimit.New("too many Claude Code sign-ins are running")
	errClaudeLoginScope    = problems.ClaudeLoginScope.New("Claude Code sign-in is already running in another context")
)

func claudeLoginCLI(policy claudecode.Policy) loginCLI {
	return loginCLI{
		product:     "Claude Code",
		errNotFound: errClaudeLoginNotFound, errLimit: errClaudeLoginLimit, errScope: errClaudeLoginScope,
		errUnsupported: problems.ClaudeLoginUnsupported.New("Claude Code sign-in terminals are not supported on this host yet"),
		invalid:        problems.ClaudeLoginInvalid, finished: problems.ClaudeLoginFinished,
		start: func(ctx context.Context, account string, columns, rows uint16) (*logincli.Terminal, func(context.Context) (string, error), error) {
			login, err := claudecode.StartLoginTerminal(ctx, account, policy, columns, rows)
			if errors.Is(err, claudecode.ErrAccountNameTaken) {
				return nil, nil, problems.ClaudeAccountNameTaken.New("another Claude Code account on this computer already uses this name").WithCause(err)
			}
			if err != nil {
				return nil, nil, err
			}
			return login.Terminal, func(ctx context.Context) (string, error) {
				status, err := claudecode.SubscriptionStatus(ctx, login.Config())
				return status.Email, err
			}, nil
		},
	}
}

func (s *appServer) startClaudeLogin(ctx context.Context, session, actor, account string, columns, rows uint16) (*loginRecord, error) {
	return s.startLogin(ctx, s.claudeLogins, &claudeAccountUse, session, actor, account, columns, rows)
}

func (s *appServer) authorizeClaudeAccounts(ctx context.Context, session, actor string) (string, error) {
	return s.authorizeAccounts(ctx, session, actor, "Claude Code", requireClaudeCode)
}

func (s *appServer) registerClaudeLoginRoutes(api huma.API) {
	s.registerLoginRoutes(api, "/v1/claude-code/logins", s.claudeLogins, &claudeAccountUse)
}
