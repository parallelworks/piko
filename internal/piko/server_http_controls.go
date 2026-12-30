package piko

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/stagedimage"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
)

type clearInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
}

type permissionRulesInput struct {
	Id string `path:"id"`
	// Subagent has WorkingDirectory be where it works, which its rules start from.
	Subagent string `query:"subagent"`
}

type exitWorktreeInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.ExitWorktreeRequest
}

type exitWorktreeOutput struct {
	Body serverapi.ExitWorktreeResponse
}

type clearSessionInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.ClearRequest
}
type clearOutput struct {
	Body serverapi.ClearResponse
}
type compactInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.CompactRequest
}
type compactOutput struct {
	Body serverapi.CompactResponse
}
type approveDenialInput struct {
	Id         string `path:"id"`
	DenialId   string `path:"denialId"`
	RemoteUser string `header:"X-PW-User"`
}
type directoryCheckInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.DirectoryCheckRequest
}
type rewindInput struct {
	Id         string `path:"id"`
	Client     string `header:"X-Piko-Client"`
	RemoteUser string `header:"X-PW-User"`
	Pastes     bool   `query:"pastes"`
	Body       serverapi.RewindRequest
}
type rewindOutput struct {
	Body serverapi.RewindResponse
}
type commandInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.CommandRequest
}
type commandOutput struct {
	Body serverapi.CommandResponse
}
type goalInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.GoalRequest
}
type goalOutput struct {
	Body serverapi.GoalResponse
}
type planInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.PlanRequest
}
type planCommandOutput struct {
	Body serverapi.PlanResponse
}
type commandOutputInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.CommandOutputRequest
}
type imageInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.ImageUploadRequest
}
type imageOutput struct {
	Body serverapi.ImageUploadResponse
}
type stagedImageInput struct {
	Body serverapi.StagedImageRequest
}
type stagedImageOutput struct {
	Body serverapi.StagedImageResponse
}
type textInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.TextUploadRequest
}
type textOutput struct {
	Body serverapi.TextUploadResponse
}
type attachmentInput struct {
	Id         string `path:"id"`
	Name       string `query:"name" required:"true" minLength:"1" maxLength:"255" doc:"The file's name. The saved file keeps it after a number, so a message can name the file the agent should read."`
	RemoteUser string `header:"X-PW-User"`
	body       io.Reader
}

// Resolve takes the body as it arrives, so a file up to serverapi.MaxFileBytes streams to disk.
func (in *attachmentInput) Resolve(ctx huma.Context) []error {
	in.body = ctx.BodyReader()
	// A connection without deadlines still uploads, only without the bound.
	_ = ctx.SetReadDeadline(time.Now().Add(serverapi.FileUploadTimeout))
	return nil
}

type attachmentOutput struct {
	Body serverapi.FileUploadResponse
}
type shellInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.ShellRequest
}
type shellBackgroundInput struct {
	Id   string `path:"id"`
	Body serverapi.ShellBackgroundRequest
}
type shellDetachOutput struct {
	Body serverapi.ShellDetachResponse
}
type shellOutput struct {
	Body serverapi.ShellResponse
}
type promptCheckInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.PromptCheckRequest
}
type promptCheckOutput struct {
	Body serverapi.PromptCheckResponse
}
type mcpNameInput struct {
	Id         string `path:"id"`
	Name       string `path:"name"`
	RemoteUser string `header:"X-PW-User"`
}
type mcpEnabledInput struct {
	Id         string `path:"id"`
	Name       string `path:"name"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.MCPEnabledRequest
}
type mcpPromptInput struct {
	Id   string `path:"id"`
	Name string `path:"name"`
	Args string `query:"args"`
}
type mcpPromptOutput struct {
	Body serverapi.MCPPromptResponse
}
type reauthInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.ReauthRequest
}
type reauthOutput struct {
	Body serverapi.ReauthResponse
}
type idleInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
}
type draftInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.DraftRequest
}
type childMessageInput struct {
	Id         string `path:"id"`
	SubId      string `path:"subId"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.MessageRequest
}
type childCommandInput struct {
	Id         string `path:"id"`
	SubId      string `path:"subId"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.CommandRequest
}
type childDirectionInput struct {
	Id         string `path:"id"`
	SubId      string `path:"subId"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.DirectionRequest
}
type sessionDirectionInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.DirectionRequest
}
type directionWithdrawInput struct {
	Id   string `path:"id"`
	Body serverapi.DirectionWithdrawRequest
}
type directionWithdrawOutput struct {
	Body serverapi.DirectionWithdrawResponse
}
type childDirectionWithdrawInput struct {
	Id    string `path:"id"`
	SubId string `path:"subId"`
	Body  serverapi.DirectionWithdrawRequest
}
type directionOutput struct {
	Body serverapi.DirectionResponse
}
type childStopInput struct {
	Id         string `path:"id"`
	SubId      string `path:"subId"`
	RemoteUser string `header:"X-PW-User"`
}

// A handoff can claim the session after lookup; the create claim would also block a stop during adoption.
func claimTaskControl(ls *liveSession, err error) (*liveSession, func(), error) {
	if err != nil {
		return nil, nil, err
	}
	ls.taskControls.RLock()
	ls.mu.Lock()
	closed := ls.closed
	ls.mu.Unlock()
	if closed {
		ls.taskControls.RUnlock()
		return nil, nil, mapSessionErr(errSessionClosed)
	}
	return ls, ls.taskControls.RUnlock, nil
}

func (s *appServer) registerControlRoutes(api huma.API) {
	type checkpointsInput struct {
		Id        string `path:"id"`
		Timelines bool   `query:"timelines"`
	}
	huma.Get(api, "/v1/sessions/{id}/checkpoints", func(ctx context.Context, input *checkpointsInput) (*struct{ Body []serverapi.RewindCheckpoint }, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &struct{ Body []serverapi.RewindCheckpoint }{Body: ls.agent.rewindCheckpoints(input.Timelines)}, nil
	})

	type rewindFilesInput struct {
		Id           string `path:"id"`
		CheckpointId string `path:"checkpointId"`
		RemoteUser   string `header:"X-PW-User"`
	}
	huma.Get(api, "/v1/sessions/{id}/checkpoints/{checkpointId}/files", func(ctx context.Context, input *rewindFilesInput) (*struct{ Body serverapi.RewindFiles }, error) {
		ls, err := s.steeredSession(input.Id, input.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		files, err := ls.agent.rewindFiles(ctx, input.CheckpointId)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &struct{ Body serverapi.RewindFiles }{Body: files}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/diff", func(ctx context.Context, input *clearInput) (*struct{ Body serverapi.WorkspaceDiff }, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &struct{ Body serverapi.WorkspaceDiff }{Body: ls.agent.WorkspaceDiff(ctx)}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/worktree", func(ctx context.Context, input *clearInput) (*struct{ Body serverapi.SessionWorktree }, error) {
		if err := s.requireListedSession(input.Id); err != nil {
			return nil, err
		}
		remote := input.RemoteUser != ""
		var state serverapi.SessionWorktree
		ls := s.get(input.Id)
		if ls != nil {
			state = ls.agent.WorktreeState(ctx, remote)
		} else {
			rec, _, err := savedWorktree(ctx, input.Id)
			if err != nil {
				return nil, mapSessionErr(err)
			}
			if rec != nil {
				state = worktreeState(ctx, *rec, savedRepositoryChange(input.Id, remote))
			}
		}
		state.Shared = state.Root != "" && s.worktreeInUse(state.Root, ls, false)
		return &struct{ Body serverapi.SessionWorktree }{Body: state}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/worktree/exit", func(ctx context.Context, input *exitWorktreeInput) (*exitWorktreeOutput, error) {
		remote := input.RemoteUser != ""
		ls, err := s.steeredSession(input.Id, remote)
		if err != nil {
			return nil, err
		}
		if remote && input.Body.Action == "remove" {
			if err := errWorktreeReadOnly(ls.agent.engine.Mode()); err != nil {
				return nil, err
			}
		}
		var out worktreeExit
		if input.Body.ExpectedRoot != "" || input.Body.ExpectedInstance != "" {
			out, err = ls.exitIdleWorktree(ctx, input.Id, input.Body, remote)
		} else {
			out, err = ls.agent.leaveWorktree(ctx, input.Body.Action, input.Body.Discard, remote)
		}
		if errors.Is(err, ErrTurnBusy) {
			return nil, problems.SessionBusy.New("session is busy; the worktree was not removed")
		}
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &exitWorktreeOutput{Body: serverapi.ExitWorktreeResponse{Message: out.message, Outcome: out.outcome}}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/review-denials", func(ctx context.Context, input *clearInput) (*struct{ Body []serverapi.ReviewDenial }, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &struct{ Body []serverapi.ReviewDenial }{Body: ls.agent.ReviewDenials()}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/permission-rules", func(ctx context.Context, input *permissionRulesInput) (*struct{ Body serverapi.PermissionRules }, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		rules := permissionRules(ls.agent)
		if child := ls.agent.Subagent(input.Subagent); child != nil {
			rules.WorkingDirectory = child.cwd()
		}
		return &struct{ Body serverapi.PermissionRules }{Body: rules}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/directories/check", func(ctx context.Context, input *directoryCheckInput) (*struct{ Body serverapi.DirectoryCheck }, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		if err := ls.refuseRemoteDrive(input.RemoteUser != ""); err != nil {
			return nil, mapSessionErr(err)
		}
		dir, problem := ls.agent.CheckDirectory(input.Body.Path)
		return &struct{ Body serverapi.DirectoryCheck }{Body: serverapi.DirectoryCheck{Path: dir, Problem: problem, Completions: ls.agent.DirectoryCompletions(input.Body.Path)}}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/review-denials/{denialId}/approve", func(ctx context.Context, input *approveDenialInput) (*struct{}, error) {
		ls, err := s.steeredSession(input.Id, input.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		return &struct{}{}, ls.agent.ApproveReviewDenial(input.DenialId)
	})

	huma.Post(api, "/v1/sessions/{id}/rewind", func(ctx context.Context, input *rewindInput) (*rewindOutput, error) {
		remote := input.RemoteUser != ""
		ls, err := s.steeredSession(input.Id, remote)
		if err != nil {
			return nil, err
		}
		if err := ls.claimQuietWindow(); err != nil {
			return nil, problems.SessionBusy.New("session is mid-turn; retry once it settles")
		}
		defer ls.endFork()
		result, err := ls.agent.rewindForOrigin(ctx, input.Body, remote, input.Pastes)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if !input.Pastes {
			result.Typed, result.Pastes = "", nil
		}
		if result.Mode == serverapi.RewindConversation || result.Mode == serverapi.RewindCodeAndConversation {
			ls.mu.Lock()
			ls.signedOut = nil
			ls.mu.Unlock()
			ls.emit(serverapi.StreamEvent{Type: serverapi.EventHistoryChanged, Content: "rewind", Client: input.Client})
		}
		return &rewindOutput{Body: result}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/clear", func(ctx context.Context, input *clearSessionInput) (*clearOutput, error) {
		newId, _, err := s.clearSession(ctx, input.Id, input.RemoteUser != "", input.Body.Client)
		if err != nil {
			if errors.Is(err, ErrTurnBusy) {
				return nil, problems.SessionBusy.New("session is mid-turn; retry once it settles")
			}
			return nil, mapSessionErr(err)
		}
		return &clearOutput{Body: serverapi.ClearResponse{Id: newId}}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/compact", func(ctx context.Context, input *compactInput) (*compactOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		if err := ls.refuseRemoteDrive(input.RemoteUser != ""); err != nil {
			return nil, mapSessionErr(err)
		}
		if err := ls.refuseForeignOwner(); err != nil {
			return nil, mapSessionErr(err)
		}
		output, compacted, err := ls.compact(ctx, input.Body.Focus, input.Body.Client)
		if err != nil {
			if errors.Is(err, ErrTurnBusy) {
				return nil, problems.SessionBusy.New("session is mid-turn; retry once it settles")
			}
			return nil, mapSessionErr(err)
		}
		return &compactOutput{Body: serverapi.CompactResponse{Output: output, Compacted: compacted}}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/commands", func(ctx context.Context, input *commandInput) (*commandOutput, error) {
		remote := input.RemoteUser != ""
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		if err := ls.refuseRemoteDrive(remote); err != nil {
			return nil, mapSessionErr(err)
		}
		name := canonicalSlashName(strings.TrimPrefix(strings.TrimSpace(input.Body.Name), "/"))
		switch name {
		case "clear", "compact", "goal", "plan":
			return nil, problems.CommandUnavailable.Newf("/%s has its own route; POST /v1/sessions/{id}/%s", name, name)
		case "fork":
			if len(dropLeadingSystem(ls.agent.snapshotMessages())) == 0 {
				return &commandOutput{Body: serverapi.CommandResponse{Output: "Nothing to fork yet. Send a message first."}}, nil
			}
			out, err := s.fork(ctx, input.Id, serverapi.ForkRequest{Prompt: input.Body.Args}, remote)
			if errors.Is(err, errNoReplyYet) {
				return &commandOutput{Body: serverapi.CommandResponse{Output: "Nothing to fork yet: the first turn is still running. Fork once it ends."}}, nil
			}
			if err != nil {
				return nil, mapSessionErr(err)
			}
			return &commandOutput{Body: serverapi.CommandResponse{Output: out.Output}}, nil
		}
		// Standing grants persist past this session (always-allow rules, saved
		// directories, hook and skill trust); a remote origin may grant for the
		// session only, matching how remote approval answers are stripped of
		// allowRules.
		if remote && mutatesStandingGrants(name, input.Body.Args) {
			return nil, problems.StandingGrant.Newf("/%s %s changes standing permissions and cannot be run remotely", name, input.Body.Args)
		}
		model, account := ls.agent.Model(), ls.agent.ClaudeAccount()
		ctx, answer := withCommandAnswer(ctx)
		output, err := ls.runCommand(ctx, ls.agent, name, input.Body.Args, remote)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		ls.announceSkillsChange(name, input.Body.Args)
		ls.maybeEmitState()
		if ls.agent.Model() != model || ls.agent.ClaudeAccount() != account {
			ls.loadModelMetadata()
		}
		answer.Output = output
		return &commandOutput{Body: *answer}, nil
	})

	// /goal has a route of its own rather than riding /commands because setting
	// or resuming a goal starts a turn, which is the session's to drive.
	huma.Post(api, "/v1/sessions/{id}/goal", func(ctx context.Context, input *goalInput) (*goalOutput, error) {
		ls, err := s.steeredSession(input.Id, input.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		output, err := ls.goalCommand(input.Body.Args, input.RemoteUser != "", input.Body.Client)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &goalOutput{Body: ls.agent.goalResponse(output)}, nil
	})

	// /plan has a route of its own rather than riding /commands because it moves
	// the session's permission mode and answers with the session's plan; neither
	// is a window's to hold.
	huma.Post(api, "/v1/sessions/{id}/plan", func(ctx context.Context, input *planInput) (*planCommandOutput, error) {
		ls, err := s.steeredSession(input.Id, input.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		return &planCommandOutput{Body: ls.planCommand(ctx, input.Body.Args, input.Body.Client)}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/command-output", func(ctx context.Context, input *commandOutputInput) (*struct{}, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		if err := ls.refuseRemoteDrive(input.RemoteUser != ""); err != nil {
			return nil, mapSessionErr(err)
		}
		// The auto reviewer trusts an /approve record as the person's, so only the approve route writes one.
		if input.Body.Name == "approve" {
			return nil, problems.CommandUnavailable.New("/approve has its own route; POST /v1/sessions/{id}/review-denials/{denialId}/approve")
		}
		ls.recordCommandOutput(input.Id, input.Body.Name, input.Body.Args, input.Body.Output, input.Body.Client)
		return &struct{}{}, nil
	})

	// Saving an image is the first half of sending it, as saving a paste is. One with no usable data leaves the session as it was.
	huma.Post(api, "/v1/sessions/{id}/images", func(ctx context.Context, input *imageInput) (*imageOutput, error) {
		data := input.Body.Data
		if input.Body.Staged != "" {
			if len(data) > 0 {
				return nil, problems.ImageInvalid.New("send an image's data or its staged token, not both")
			}
			var err error
			if data, err = stagedimage.Read(input.Body.Staged); err != nil {
				switch {
				case errors.Is(err, stagedimage.ErrInvalidToken):
					return nil, invalid(problems.ImageInvalid, "staged must be the token an image staging answered with")
				case errors.Is(err, stagedimage.ErrGone):
					return nil, invalid(problems.ImageInvalid, "the staged image is gone; send its data instead")
				default:
					return nil, mapSessionErr(err)
				}
			}
		}
		if len(data) == 0 {
			return nil, problems.ImageInvalid.New("image data is required")
		}
		if len(data) > serverapi.MaxImageBytes {
			return nil, problems.ImageTooLarge.New("image exceeds the 6MiB attachment limit")
		}
		remote := input.RemoteUser != ""
		ls, err := s.ensureLive(input.Id, "", remote)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if err := ls.refuseRemoteDrive(remote); err != nil {
			return nil, mapSessionErr(err)
		}
		if err := ls.refuseForeignOwner(); err != nil {
			return nil, mapSessionErr(err)
		}
		path, err := saveImageIn(input.Id, input.Body.Seq, data, input.Body.Mime)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &imageOutput{Body: serverapi.ImageUploadResponse{Path: path}}, nil
	}, func(op *huma.Operation) {
		op.MaxBodyBytes = serverapi.MaxImageBodyBytes
		op.BodyReadTimeout = serverapi.AttachmentUploadTimeout
	})

	// Not under /v1/sessions, so the remote gate checks it as it does starting a
	// session: it is the first half of one.
	huma.Post(api, "/v1/images", func(ctx context.Context, input *stagedImageInput) (*stagedImageOutput, error) {
		if len(input.Body.Data) == 0 {
			return nil, problems.ImageInvalid.New("image data is required")
		}
		if len(input.Body.Data) > serverapi.MaxImageBytes {
			return nil, problems.ImageTooLarge.New("image exceeds the 6MiB attachment limit")
		}
		token, err := stagedimage.Stage(input.Body.Data)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &stagedImageOutput{Body: serverapi.StagedImageResponse{Token: token}}, nil
	}, func(op *huma.Operation) {
		op.MaxBodyBytes = serverapi.MaxImageBodyBytes
		op.BodyReadTimeout = serverapi.AttachmentUploadTimeout
	})

	// Saving a paste is the first half of sending it, so it adopts the session
	// and faces the same checks a message does.
	huma.Post(api, "/v1/sessions/{id}/texts", func(ctx context.Context, input *textInput) (*textOutput, error) {
		remote := input.RemoteUser != ""
		ls, err := s.ensureLive(input.Id, "", remote)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if err := ls.refuseRemoteDrive(remote); err != nil {
			return nil, mapSessionErr(err)
		}
		if err := ls.refuseForeignOwner(); err != nil {
			return nil, mapSessionErr(err)
		}
		if len(input.Body.Data) == 0 {
			return nil, problem.Status(http.StatusUnprocessableEntity, "text data is required")
		}
		if len(input.Body.Data) > serverapi.MaxPasteBytes {
			return nil, problem.Status(http.StatusUnprocessableEntity, "text exceeds the 16MiB paste limit")
		}
		saved, err := ls.agent.saveTextIn(input.Id, string(input.Body.Data))
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &textOutput{Body: saved}, nil
	}, func(op *huma.Operation) {
		op.MaxBodyBytes = serverapi.MaxPasteBodyBytes
		op.BodyReadTimeout = serverapi.AttachmentUploadTimeout
	})

	// Attaching a file is the first half of a message that names it, so it faces the checks a paste does.
	huma.Post(api, "/v1/sessions/{id}/attachments", func(ctx context.Context, input *attachmentInput) (*attachmentOutput, error) {
		remote := input.RemoteUser != ""
		ls, err := s.ensureLive(input.Id, "", remote)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if err := ls.refuseRemoteDrive(remote); err != nil {
			return nil, mapSessionErr(err)
		}
		if err := ls.refuseForeignOwner(); err != nil {
			return nil, mapSessionErr(err)
		}
		saved, err := saveFileIn(input.Id, input.Name, input.body)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &attachmentOutput{Body: saved}, nil
	}, func(op *huma.Operation) {
		op.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{
			"application/octet-stream": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}},
		}}
	})

	huma.Post(api, "/v1/sessions/{id}/shell", func(ctx context.Context, input *shellInput) (*shellOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		command := input.Body.Command
		var resp serverapi.ShellResponse
		var recorded, moved bool
		if input.RemoteUser == "" {
			if err := ls.refuseForeignOwner(); err != nil {
				return nil, mapSessionErr(err)
			}
			ls.mu.Lock()
			if ls.worktreeExit {
				ls.mu.Unlock()
				return nil, problems.SessionBusy.New(msgShellBusy)
			}
			ls.localShells++
			ls.mu.Unlock()
			defer func() {
				ls.mu.Lock()
				ls.localShells--
				ls.mu.Unlock()
			}()
			run := terminalShortcut(input.Body.Client)
			run.watch = ls.shellOutputWatcher(input.Body.Client, input.Body.ReplyTurnId)
			var res shortcutResult
			res, err = ls.agent.runShortcut(ctx, command, run)
			resp.Output, recorded, moved = res.output, res.recorded, res.movedTo != ""
		} else {
			resp, recorded, err = ls.runRemoteShell(command)
		}
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if !recorded {
			return &shellOutput{Body: resp}, nil
		}
		// Every other attached window learns of the run from the record it left.
		ls.emit(serverapi.StreamEvent{Type: serverapi.EventHistoryChanged, Content: "shell", Client: input.Body.Client})
		// A command moved to the background is still running; the model hears of it when it exits.
		if resp.Stop == "" && !moved {
			resp.ReplyTurnId = ls.replyToShell(input.RemoteUser != "", input.Body.ReplyTurnId)
		}
		return &shellOutput{Body: resp}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/shell/background", func(ctx context.Context, input *shellBackgroundInput) (*struct{}, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		ls.agent.MoveToBackground(input.Body.Client)
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/shell/detach", func(ctx context.Context, input *shellBackgroundInput) (*shellDetachOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &shellDetachOutput{Body: serverapi.ShellDetachResponse{Moved: ls.agent.moveShortcut(input.Body.Client)}}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/prompt-check", func(ctx context.Context, input *promptCheckInput) (*promptCheckOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		if err := ls.agent.ValidateSlashPrompt(input.Body.Name, input.Body.Args); err != nil {
			//nolint:nilerr // A failed check is the answer this endpoint reports, not a request error.
			return &promptCheckOutput{Body: serverapi.PromptCheckResponse{Error: err.Error()}}, nil
		}
		return &promptCheckOutput{Body: serverapi.PromptCheckResponse{Ok: true}}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/mcp/{name}/reconnect", func(ctx context.Context, input *mcpNameInput) (*struct{}, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		if err := ls.refuseRemoteDrive(input.RemoteUser != ""); err != nil {
			return nil, mapSessionErr(err)
		}
		ls.agent.ReconnectMCPServer(ctx, input.Name)
		ls.emitMCPStatus(input.Name)
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/mcp/{name}/enabled", func(ctx context.Context, input *mcpEnabledInput) (*struct{}, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		if err := ls.refuseRemoteDrive(input.RemoteUser != ""); err != nil {
			return nil, mapSessionErr(err)
		}
		ls.agent.SetMCPServerEnabled(ctx, input.Name, input.Body.Enabled)
		ls.emitMCPStatus(input.Name)
		return &struct{}{}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/mcp-prompts/{name}", func(ctx context.Context, input *mcpPromptInput) (*mcpPromptOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		prompt, err := ls.agent.ResolveMCPPrompt(ctx, input.Name, input.Args)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &mcpPromptOutput{Body: serverapi.MCPPromptResponse{Prompt: prompt}}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/reauthenticate", func(ctx context.Context, input *reauthInput) (*reauthOutput, error) {
		// The credential is the platform token itself; it only ever travels the
		// owner's 0600 local socket.
		if input.RemoteUser != "" {
			return nil, problems.HostOnly.New("reauthentication is only available on the machine hosting the session")
		}
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		// An empty credential means the caller already updated this machine's
		// credential store; the daemon only re-resolves. It never prompts — it
		// has no stdin.
		var message string
		if input.Body.Credential == "" {
			message, err = ls.agent.ReauthenticateFromStore(ctx)
		} else {
			message, err = ls.agent.ReauthenticateWithCredential(ctx, input.Body.Credential)
		}
		if err != nil {
			return nil, mapSessionErr(reauthErr(err))
		}
		// The credential is this session's alone; what the daemon resolves for the rest did not change.
		if ls.agent.HoldsOwnCredential() {
			ls.resumeForOwner()
			return &reauthOutput{Body: serverapi.ReauthResponse{Message: message}}, nil
		}
		// An explicit /auth inside a session is a deliberate, visible act: this
		// one session re-stamps to the new identity (persisted by the next
		// header save). Every other session keeps its owner; only same-subject
		// rotation reaches it.
		if subject := currentPlatformSubject(); subject != "" && subject != ls.agent.Owner() {
			ls.agent.SetOwner(subject)
		}
		ls.resumeForOwner()
		s.rotateCredential(ctx, ls)
		// The tunnel would otherwise keep the old sign-in until its next evaluation.
		s.tunnel.nudge(false)
		return &reauthOutput{Body: serverapi.ReauthResponse{Message: message}}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/draft", func(ctx context.Context, input *draftInput) (*struct{}, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		ls.emitEphemeral(serverapi.StreamEvent{
			Type:      serverapi.EventDraft,
			Content:   input.Body.Text,
			Client:    input.Body.Client,
			PasteRefs: input.Body.Pastes,
		})
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/idle", func(ctx context.Context, input *idleInput) (*struct{}, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		ls.agent.NotifyIdle()
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/recap", func(ctx context.Context, input *clearInput) (*struct{}, error) {
		ls, err := s.steeredSession(input.Id, input.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		ls.recap(ctx)
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/subagents/{subId}/messages", func(ctx context.Context, input *childMessageInput) (*messageOutput, error) {
		out, err := answerOnce(ctx, &s.sends, sendKey{input.Id, "subagents/" + input.SubId + "/messages", input.Body.SendId}, func() (serverapi.MessageResponse, error) {
			return s.messageSubagent(input)
		})
		if err != nil {
			return nil, err
		}
		return &messageOutput{Body: out}, nil
	}, func(op *huma.Operation) { op.MaxBodyBytes = serverapi.MaxMessageBodyBytes })

	huma.Post(api, "/v1/sessions/{id}/direction", func(ctx context.Context, input *sessionDirectionInput) (*directionOutput, error) {
		out, err := answerOnce(ctx, &s.sends, sendKey{input.Id, "direction", input.Body.SendId}, func() (serverapi.DirectionResponse, error) {
			return s.directSession(input)
		})
		if err != nil {
			return nil, err
		}
		return &directionOutput{Body: out}, nil
	}, func(op *huma.Operation) { op.MaxBodyBytes = serverapi.MaxMessageBodyBytes })

	// Outside the remote ceiling like withdrawing a queued message: it only ever keeps a note from the model.
	huma.Post(api, "/v1/sessions/{id}/direction/withdraw", func(ctx context.Context, input *directionWithdrawInput) (*directionWithdrawOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return ls.withdrawDirection(input.Id, ls.agent, input.Body.Ids), nil
	})

	huma.Post(api, "/v1/sessions/{id}/direction/now", func(ctx context.Context, input *clearInput) (*struct{}, error) {
		ls, err := s.steeredSession(input.Id, input.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		ls.agent.SendNow()
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/subagents/{subId}/direction", func(ctx context.Context, input *childDirectionInput) (*directionOutput, error) {
		out, err := answerOnce(ctx, &s.sends, sendKey{input.Id, "subagents/" + input.SubId + "/direction", input.Body.SendId}, func() (serverapi.DirectionResponse, error) {
			return s.directSubagent(input)
		})
		if err != nil {
			return nil, err
		}
		return &directionOutput{Body: out}, nil
	}, func(op *huma.Operation) { op.MaxBodyBytes = serverapi.MaxMessageBodyBytes })

	huma.Post(api, "/v1/sessions/{id}/subagents/{subId}/direction/withdraw", func(ctx context.Context, input *childDirectionWithdrawInput) (*directionWithdrawOutput, error) {
		ls, release, err := claimTaskControl(s.liveOnly(input.Id))
		if err != nil {
			return nil, err
		}
		defer release()
		child := ls.agent.subagentById(input.SubId)
		if child == nil {
			return nil, problem.Status(http.StatusNotFound, "no such subagent")
		}
		return ls.withdrawDirection(input.Id, child, input.Body.Ids), nil
	})

	huma.Post(api, "/v1/sessions/{id}/subagents/{subId}/direction/now", func(ctx context.Context, input *childStopInput) (*struct{}, error) {
		ls, release, err := claimTaskControl(s.steeredSession(input.Id, input.RemoteUser != ""))
		if err != nil {
			return nil, err
		}
		defer release()
		child := ls.agent.subagentById(input.SubId)
		if child == nil {
			return nil, problem.Status(http.StatusNotFound, "no such subagent")
		}
		child.SendNow()
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/subagents/{subId}/commands", func(ctx context.Context, input *childCommandInput) (*commandOutput, error) {
		ls, release, err := claimTaskControl(s.liveOnly(input.Id))
		if err != nil {
			return nil, err
		}
		defer release()
		if err := ls.refuseRemoteDrive(input.RemoteUser != ""); err != nil {
			return nil, mapSessionErr(err)
		}
		child := ls.agent.subagentById(input.SubId)
		if child == nil {
			return nil, problem.Status(http.StatusNotFound, "no such subagent")
		}
		name := canonicalSlashName(strings.TrimPrefix(strings.TrimSpace(input.Body.Name), "/"))
		switch name {
		case "clear", "compact", "goal", "plan", "fork", "retry":
			return nil, problems.CommandUnavailable.Newf("/%s is not available on a subagent", name)
		}
		if input.RemoteUser != "" && mutatesStandingGrants(name, input.Body.Args) {
			return nil, problems.StandingGrant.Newf("/%s %s changes standing permissions and cannot be run remotely", name, input.Body.Args)
		}
		ctx, answer := withCommandAnswer(ctx)
		output, err := ls.runCommand(ctx, child, name, input.Body.Args, input.RemoteUser != "")
		if err != nil {
			return nil, mapSessionErr(err)
		}
		ls.announceSkillsChange(name, input.Body.Args)
		ls.maybeEmitState()
		answer.Output = output
		return &commandOutput{Body: *answer}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/subagents/{subId}/stop", func(ctx context.Context, input *childStopInput) (*struct{}, error) {
		ls, release, err := claimTaskControl(s.liveOnly(input.Id))
		if err != nil {
			return nil, err
		}
		defer release()
		// Deliberately outside the remote ceiling, like interrupt: stopping only
		// ever ends work.
		ls.agent.StopSubagent(input.SubId)
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/subagents/{subId}/dismiss", func(ctx context.Context, input *childStopInput) (*struct{}, error) {
		ls, release, err := claimTaskControl(s.liveOnly(input.Id))
		if err != nil {
			return nil, err
		}
		defer release()
		// Outside the remote ceiling like a stop: it only takes a row off the list.
		switch err := ls.agent.DismissSubagent(input.SubId); {
		case errors.Is(err, errNoSuchSubagent):
			return nil, problem.Status(http.StatusNotFound, "no such subagent")
		case errors.Is(err, errSubagentRunning):
			return nil, problem.Status(http.StatusConflict, "the subagent is still running")
		}
		ls.emit(serverapi.StreamEvent{Type: serverapi.EventSubagentDismissed, Id: input.SubId})
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/shells/{shellId}/stop", func(ctx context.Context, input *backgroundShellInput) (*struct{}, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		// Outside the remote ceiling like a subagent's stop: it only ever ends work.
		found, stopped := ls.agent.StopShell(input.ShellId)
		if !found {
			return nil, problem.Status(http.StatusNotFound, "no such background command")
		}
		if !stopped {
			return nil, problem.Status(http.StatusConflict, "the command is no longer running")
		}
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/subagents/stop-all", func(ctx context.Context, input *clearInput) (*struct{}, error) {
		ls, release, err := claimTaskControl(s.liveOnly(input.Id))
		if err != nil {
			return nil, err
		}
		defer release()
		ls.agent.StopAllSubagents()
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/subagents/clear", func(ctx context.Context, input *clearInput) (*struct{}, error) {
		ls, release, err := claimTaskControl(s.liveOnly(input.Id))
		if err != nil {
			return nil, err
		}
		defer release()
		if err := ls.refuseRemoteDrive(input.RemoteUser != ""); err != nil {
			return nil, mapSessionErr(err)
		}
		ls.agent.ClearSubagents(ctx)
		ls.maybeEmitState()
		return &struct{}{}, nil
	})
}

// reauthErr answers a credential the platform refused with 401 rather than a 500.
func reauthErr(err error) error {
	if isUnauthorizedError(err) {
		return problem.Status(http.StatusUnauthorized, "the platform refused the credential: it is expired or invalid").WithCause(err)
	}
	return err
}

// mutatesStandingGrants reports whether a built-in command invocation would
// change what outlives the answer: the allow, ask and deny rules, hook trust, or
// skill execution trust.
func mutatesStandingGrants(name, args string) bool {
	verb := ""
	if fields := strings.Fields(args); len(fields) > 0 {
		verb = strings.ToLower(fields[0])
	}
	switch name {
	case "permissions":
		// Closing a directory added for the session narrows access; its handler refuses one a settings file lists.
		if _, ok := removeDirArg(args); ok {
			return false
		}
		// Only the bare listing reads; whatever verb a later rule kind adds must not slip past.
		return verb != ""
	case "add-dir":
		// A directory added for the session is open to remote turns too; saving it outlasts the session.
		return verb == "--remember"
	case "hooks":
		return verb == "trust"
	case "skills":
		return verb == "trust" || verb == "untrust"
	case "remote-control":
		return verb != "status"
	}
	return false
}

// A var so tests can shorten it.
var compactTimeout = serverapi.CompactTimeout

// compact runs a manual compaction inside the same quiet window rename and
// fork use, so a turn cannot interleave with the history rewrite; queued
// messages drain when it lifts. Watchers are told the history changed so they
// refetch instead of trusting their cached transcript.
func (ls *liveSession) compact(ctx context.Context, focus, client string) (string, bool, error) {
	if err := ls.claimQuietWindow(); err != nil {
		return "", false, err
	}
	defer ls.endFork()
	// A window that sent this while the session was busy cannot tell from its pending request whether it runs or is refused.
	ls.emit(serverapi.StreamEvent{Type: serverapi.EventCommandStarted, Name: "compact", Client: client})

	ctx, cancel := context.WithTimeout(ctx, compactTimeout)
	defer cancel()
	output, compacted, err := ls.agent.CompactConversation(ctx, focus)
	if err != nil {
		return "", false, err
	}
	if compacted {
		ls.emit(serverapi.StreamEvent{Type: serverapi.EventHistoryChanged, Content: "compact", Client: client})
		ls.maybeEmitState()
	}
	return output, compacted, nil
}

// announceSkillsChange tells every window a /skills change may have moved its palette and skills list.
func (ls *liveSession) announceSkillsChange(name, args string) {
	if name != "skills" {
		return
	}
	if verb, _ := splitSkillsArgs(args); slices.Contains(skillsStateVerbs, verb) {
		ls.emit(serverapi.StreamEvent{Type: serverapi.EventSkillsChanged})
	}
}

// recordCommandOutput pairs the filing with the announcement, and only when the
// record actually joined the conversation: a mid-turn one waits for the turn's
// boundary, and refetching before then rebuilds without it.
func (ls *liveSession) recordCommandOutput(session, name, args, output, client string) {
	if !ls.agent.recordCommandIn(session, name, args, output) {
		return
	}
	ls.emit(serverapi.StreamEvent{Type: serverapi.EventHistoryChanged, Content: "command", Client: client})
}

// emitMCPStatus publishes one server's current state as a typed mcp_status
// event, for routes that change it synchronously.
func (ls *liveSession) emitMCPStatus(name string) {
	for _, srv := range ls.agent.MCPServers() {
		if srv.Name != name {
			continue
		}
		status := serverapi.MCPStatus{Server: srv.Name, Tools: len(srv.Tools), Prompts: len(srv.Prompts), Err: srv.Err}
		ls.emit(serverapi.StreamEvent{Type: serverapi.EventMCPStatus, Mcp: &status})
		return
	}
}

func (ls *liveSession) withdrawDirection(sessionId string, agent *Agent, ids []string) *directionWithdrawOutput {
	withdrawn := agent.withdrawUserNotes(ids)
	ls.mu.Lock()
	if ls.id == sessionId {
		for _, noteId := range withdrawn {
			ls.emitEventLocked(serverapi.StreamEvent{Type: serverapi.EventUserNoteWithdrawn, Id: agent.taskId, NoteId: noteId}, true)
		}
	}
	ls.mu.Unlock()
	return &directionWithdrawOutput{Body: serverapi.DirectionWithdrawResponse{Withdrawn: append([]string{}, withdrawn...)}}
}

// steeredSession resolves the live session a steering route acts on, refusing a
// remote origin above the ceiling and a foreign owner exactly as /compact does.
// A remote origin at or below the ceiling is accepted; the turns those commands
// lead to carry that origin (see goalRemote), so authority is clamped per turn
// rather than at the route.
func (s *appServer) steeredSession(id string, remote bool) (*liveSession, error) {
	ls, err := s.liveOnly(id)
	if err != nil {
		return nil, err
	}
	if err := ls.refuseRemoteDrive(remote); err != nil {
		return nil, mapSessionErr(err)
	}
	if err := ls.refuseForeignOwner(); err != nil {
		return nil, mapSessionErr(err)
	}
	return ls, nil
}

func (ls *liveSession) runCommand(ctx context.Context, agent *Agent, name, args string, remote bool) (string, error) {
	if name == "upgrade" {
		// It replaces this computer's pw, so a remote origin needs the session to be the signed-in owner's.
		if remote {
			if err := ls.refuseForeignOwner(); err != nil {
				return "", mapSessionErr(err)
			}
		}
		out, err := ls.server.updates.upgradeNow(ctx, ls.tell)
		return out.Output, err
	}
	if c := SlashCommands()[name]; remote && c.remote != nil {
		if err := ls.refuseForeignOwner(); err != nil {
			return "", mapSessionErr(err)
		}
		return c.remote(ctx, agent, args)
	}
	return agent.HandleSlashCommand(withSkillCommandOrigin(ctx, remote), name, args)
}

// tell shows text to every window on the session as a notice its history doesn't keep.
func (ls *liveSession) tell(text string) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if !ls.closed {
		ls.emitEventLocked(serverapi.StreamEvent{Type: "notice", Content: text}, false)
	}
}

func (s *appServer) messageSubagent(input *childMessageInput) (serverapi.MessageResponse, error) {
	remote := input.RemoteUser != ""
	ls, err := s.liveOnly(input.Id)
	if err != nil {
		return serverapi.MessageResponse{}, err
	}
	if err := ls.refuseRemoteDrive(remote); err != nil {
		return serverapi.MessageResponse{}, mapSessionErr(err)
	}
	if err := ls.refuseForeignOwner(); err != nil {
		return serverapi.MessageResponse{}, mapSessionErr(err)
	}
	images, err := ls.imageAttachments(input.Body.Images)
	if err != nil {
		return serverapi.MessageResponse{}, mapSessionErr(err)
	}
	turnId, err := ls.submitChildTurn(input.SubId, input.Body.Text, input.Body.Pastes, images, remote)
	if err != nil {
		if errors.Is(err, ErrTurnBusy) {
			return serverapi.MessageResponse{}, problems.SessionBusy.New("subagent is mid-turn; interrupt it or wait")
		}
		if errors.Is(err, errSessionNotFound) {
			return serverapi.MessageResponse{}, problem.Status(http.StatusNotFound, "no such subagent")
		}
		return serverapi.MessageResponse{}, mapSessionErr(err)
	}
	return serverapi.MessageResponse{TurnId: turnId}, nil
}

func (s *appServer) directSession(input *sessionDirectionInput) (serverapi.DirectionResponse, error) {
	remote := input.RemoteUser != ""
	ls, err := s.liveOnly(input.Id)
	if err != nil {
		return serverapi.DirectionResponse{}, err
	}
	if err := ls.refuseRemoteDrive(remote); err != nil {
		return serverapi.DirectionResponse{}, mapSessionErr(err)
	}
	if err := ls.refuseForeignOwner(); err != nil {
		return serverapi.DirectionResponse{}, mapSessionErr(err)
	}
	images, err := ls.imageAttachments(input.Body.Images)
	if err != nil {
		return serverapi.DirectionResponse{}, mapSessionErr(err)
	}
	note, err := ls.agent.pasteNote(ls.agent, input.Body.Text, input.Body.Pastes, images, remote)
	if err != nil {
		return serverapi.DirectionResponse{}, mapSessionErr(err)
	}
	// Another window may have queued a message this one has not seen yet.
	ls.mu.Lock()
	if slices.ContainsFunc(ls.queued, turnPrompt.isUserMessage) {
		ls.mu.Unlock()
		return serverapi.DirectionResponse{}, nil
	}
	// A note the turn ends without reading waits for a next turn, which an archive would never start.
	ls.cancelArchiveLocked(archiveCanceledByMessage)
	ls.mu.Unlock()
	id, delivered := ls.agent.steer(note)
	return serverapi.DirectionResponse{Delivered: delivered, Id: id}, nil
}

func (s *appServer) directSubagent(input *childDirectionInput) (serverapi.DirectionResponse, error) {
	remote := input.RemoteUser != ""
	ls, release, err := claimTaskControl(s.steeredSession(input.Id, remote))
	if err != nil {
		return serverapi.DirectionResponse{}, err
	}
	defer release()
	child := ls.agent.subagentById(input.SubId)
	if child == nil {
		return serverapi.DirectionResponse{}, problem.Status(http.StatusNotFound, "no such subagent")
	}
	images, err := ls.imageAttachments(input.Body.Images)
	if err != nil {
		return serverapi.DirectionResponse{}, mapSessionErr(err)
	}
	note, err := ls.agent.pasteNote(child, input.Body.Text, input.Body.Pastes, images, remote)
	if err != nil {
		return serverapi.DirectionResponse{}, mapSessionErr(err)
	}
	// Once the note can be sent: the archive would stop the subagent this directs.
	ls.cancelArchive(archiveCanceledByMessage)
	id, delivered := ls.agent.directSubagent(child, input.SubId, note)
	return serverapi.DirectionResponse{Delivered: delivered, Id: id}, nil
}
