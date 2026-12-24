package piko

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/piko/serverapi"
)

type loginOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         serverapi.ClaudeLoginEvent
}

func (s *appServer) registerClaudeLoginRoutes(api huma.API) {
	s.registerLoginRoutes(api, "/v1/claude-code/logins", s.claudeLogins, &claudeAccountUse)
}

// registerLoginRoutes serves the sign-ins of one CLI's accounts, whose use guards them, at path.
func (s *appServer) registerLoginRoutes(api huma.API, path string, logins *loginService, use *accountClaims) {
	type startInput struct {
		RemoteUser string `header:"X-PW-User"`
		Body       serverapi.ClaudeLoginRequest
	}
	huma.Post(api, path, func(ctx context.Context, in *startInput) (*loginOutput, error) {
		if in.Body.Account == "." || in.Body.Account == ".." {
			return nil, logins.cli.invalid.New("invalid account name")
		}
		if in.Body.SessionId != "" {
			if err := checkSessionId(in.Body.SessionId); err != nil {
				return nil, mapSessionErr(err)
			}
		}
		login, err := s.startLogin(ctx, logins, use, in.Body.SessionId, in.RemoteUser, in.Body.Account, in.Body.Columns, in.Body.Rows)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		event, _, _ := login.snapshot(0)
		return &loginOutput{CacheControl: "no-store", Body: event}, nil
	})
	type readInput struct {
		LoginId    string `path:"loginId" pattern:"^[0-9a-f]{32}$"`
		RemoteUser string `header:"X-PW-User"`
		After      int64  `query:"after" minimum:"0"`
		Status     string `query:"status"`
		Wait       bool   `query:"wait"`
	}
	huma.Get(api, path+"/{loginId}", func(ctx context.Context, in *readInput) (*loginOutput, error) {
		login, err := logins.access(ctx, in.LoginId, in.RemoteUser)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		event, terminalChanged, changed := login.snapshot(in.After)
		if in.Wait && len(event.Data) == 0 && event.Login.Status == in.Status && !login.finished() {
			timer := time.NewTimer(10 * time.Second)
			defer timer.Stop()
			select {
			case <-terminalChanged:
			case <-changed:
			case <-login.done:
			case <-timer.C:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if _, err := logins.access(ctx, in.LoginId, in.RemoteUser); err != nil {
				return nil, mapSessionErr(err)
			}
			event, _, _ = login.snapshot(in.After)
		}
		return &loginOutput{CacheControl: "no-store", Body: event}, nil
	})
	type input struct {
		LoginId    string `path:"loginId" pattern:"^[0-9a-f]{32}$"`
		RemoteUser string `header:"X-PW-User"`
		Body       serverapi.ClaudeLoginInput
	}
	huma.Post(api, path+"/{loginId}/input", func(ctx context.Context, in *input) (*struct{}, error) {
		if len(in.Body.Data) > 4096 || (in.Body.Columns == 0) != (in.Body.Rows == 0) {
			return nil, logins.cli.invalid.New("invalid login terminal input or size")
		}
		login, err := logins.access(ctx, in.LoginId, in.RemoteUser)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		select {
		case <-login.terminal.Done():
			return nil, logins.cli.finished.New(msgLoginFinished)
		default:
		}
		if in.Body.Columns != 0 {
			if err := login.terminal.Resize(in.Body.Columns, in.Body.Rows); err != nil {
				return nil, logins.inputErr(err)
			}
		}
		if len(in.Body.Data) > 0 {
			if _, err := login.terminal.Write(in.Body.Data); err != nil {
				return nil, logins.inputErr(err)
			}
		}
		return &struct{}{}, nil
	})
	type cancelInput struct {
		LoginId    string `path:"loginId" pattern:"^[0-9a-f]{32}$"`
		RemoteUser string `header:"X-PW-User"`
	}
	huma.Delete(api, path+"/{loginId}", func(ctx context.Context, in *cancelInput) (*struct{}, error) {
		// The original actor can always stop its process, including after policy revocation.
		login, err := logins.find(in.LoginId, in.RemoteUser)
		if err != nil {
			return nil, err
		}
		login.stop()
		return &struct{}{}, nil
	})
}

const msgLoginFinished = "sign-in terminal has finished"

// The terminal closes as its process exits, which can land between the finished check and the input.
func (s *loginService) inputErr(err error) error {
	if errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EIO) {
		return s.cli.finished.New(msgLoginFinished).WithCause(err)
	}
	return err
}
