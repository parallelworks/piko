package piko

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/parallelworks/piko/internal/inference"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/backend"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/logincli"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const backendACP = "acp"

// antigravityBackend runs a session's agent loop in Google's Antigravity CLI over the Agent Client Protocol, with piko's own system prompt, tools and history.
type antigravityBackend struct{}

func (antigravityBackend) Name() string { return backendACP }

func (antigravityBackend) OwnsModel(model string) bool { return serverapi.IsAntigravityModel(model) }

func (antigravityBackend) require(ctx context.Context, client *parallelworks.Client) error {
	return requireAntigravity(ctx, client)
}

func errAntigravityNotInstalled(err error) error {
	return problems.AntigravityNotInstalled.New("The Antigravity CLI (agy) isn't installed on this computer. Install it from https://antigravity.google/download, or add agy to the PATH piko runs with.").WithCause(err)
}

// antigravityInstalled reports whether this computer has agy, without which it offers no Antigravity models.
func antigravityInstalled() bool { return antigravity.Installed("") == nil }

const msgAntigravitySignInRequired = "The Antigravity CLI is not signed in on this computer. Run agy login in a terminal there, then try again."

func antigravityUnsupported(feature string) error {
	return invalid(problems.CommandUnavailable, "%s is not supported in Antigravity sessions yet", feature)
}

// antigravityConfig is how piko runs agy as account.
func antigravityConfig(account string) (antigravity.Config, error) {
	cfg, err := antigravity.Config{Version: host.Current().Version().Release}.ForAccount(account)
	return cfg, antigravityAccountErr(account, err)
}

// antigravityScratch is the folder for agy's tool-less runs, such as listing models and naming a session, each in a folder of its own.
func antigravityScratch() (string, error) {
	dir, err := appdirs.StatePath(statedirs.AntigravityName, "scratch")
	if err != nil {
		return "", err
	}
	return dir, os.MkdirAll(dir, 0o700)
}

func (antigravityBackend) refuseCommand(name string) error {
	if externalLoopRunsCommand(name) {
		return nil
	}
	return antigravityUnsupported("/" + name)
}

func (antigravityBackend) addStatus(a *Agent, r *serverapi.StatusReport) {
	r.AntigravityAccount, r.AntigravityPlan = a.AntigravityAccount(), a.antigravityPlan()
}

func (antigravityBackend) statusLines(r serverapi.StatusReport) []string {
	lines := []string{"Account:     " + r.AntigravityAccount}
	if r.AntigravityPlan != "" {
		lines = append(lines, "Plan:        "+r.AntigravityPlan)
	}
	return lines
}

func (antigravityBackend) usage(ctx context.Context, a *Agent, refresh bool) (string, error) {
	return handleAntigravityUsage(ctx, a, refresh)
}

func (antigravityBackend) namingModel(context.Context, *Agent) string { return "" }

func (antigravityBackend) completeHelper(ctx context.Context, _ *Agent, req helperRequest) inference.Result {
	return antigravityCompletion(ctx, req.settings.client, req.settings.antigravityAccount, req.settings.model, req.effort, req.messages, req.onProgress)
}

func (b antigravityBackend) compactionCompleter(a *Agent, req helperRequest) func(context.Context, []parallelworks.ChatMessage) inference.Result {
	return func(ctx context.Context, messages []parallelworks.ChatMessage) inference.Result {
		summary := req
		summary.messages = messages
		return b.completeHelper(ctx, a, summary)
	}
}

func antigravityCompletion(ctx context.Context, client *parallelworks.Client, account, model, effort string, messages []parallelworks.ChatMessage, onProgress func()) inference.Result {
	if err := checkTurnInference(ctx); err != nil {
		return inference.Result{Err: err}
	}
	system, prompt, err := helperText(messages)
	if err != nil {
		return inference.Result{Err: err}
	}
	if err := requireAntigravity(ctx, client); err != nil {
		return inference.Result{Err: err}
	}
	dir, err := antigravityScratch()
	if err != nil {
		return inference.Result{Err: err}
	}
	cfg, err := antigravityConfig(account)
	if err != nil {
		return inference.Result{Err: err}
	}
	completion, err := antigravity.Complete(ctx, dir, cfg, antigravityModelID(model), effort, system, prompt, onProgress)
	return inference.Result{Content: completion.Text, Usage: antigravityUsage(completion.Usage), Err: err}
}

func (s *appServer) registerAntigravityRoutes(api huma.API, router chi.Router) {
	s.registerAntigravityAccountRoutes(api)
	s.registerLoginRoutes(api, "/v1/antigravity/logins", s.antigravityLogins, &antigravityAccountUse)
	router.Post("/v1/antigravity/accounts/{name}/hold", s.handleAntigravityAccountHold)
	type input struct {
		Refresh    bool   `query:"refresh"`
		Account    string `query:"account"`
		RemoteUser string `header:"X-PW-User"`
	}
	type output struct {
		Body []parallelworks.ModelEntry
	}
	list := func(ctx context.Context, account string, refresh bool) (*output, error) {
		// A computer without agy offers no Antigravity models, which a picker shows as no group rather than an error.
		if !antigravityInstalled() {
			return &output{Body: []parallelworks.ModelEntry{}}, nil
		}
		if err := requireAntigravityPolicy(ctx, s.sdkClient()); err != nil {
			return nil, err
		}
		models, err := antigravityModels.forAccount(account).load(ctx, refresh)
		if err != nil {
			return nil, antigravitySignInErr(err)
		}
		return &output{Body: models}, nil
	}
	huma.Get(api, "/v1/antigravity/models", func(ctx context.Context, in *input) (*output, error) {
		// Listing them starts agy and reads the account's plan, which a remote caller may only do where it may start sessions.
		if in.RemoteUser != "" && !loadRemotePolicy().remoteStart {
			return nil, mapSessionErr(errRemoteStartOff)
		}
		return list(ctx, cmp.Or(in.Account, config.LoadUser().AntigravityAccount), in.Refresh)
	})
	type sessionInput struct {
		Id         string `path:"id"`
		Refresh    bool   `query:"refresh"`
		Account    string `query:"account"`
		RemoteUser string `header:"X-PW-User"`
	}
	huma.Get(api, "/v1/sessions/{id}/antigravity/models", func(ctx context.Context, in *sessionInput) (*output, error) {
		ls, err := s.steeredSession(in.Id, in.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		return list(ctx, cmp.Or(in.Account, ls.agent.AntigravityAccount()), in.Refresh)
	})
}

func antigravitySignInErr(err error) error {
	if backend.IsSignInRequired(err) {
		return problems.AntigravitySignInRequired.New(msgAntigravitySignInRequired).WithCause(err)
	}
	return err
}

// antigravityStartModel is the model agy starts a conversation on, by its name, for an Antigravity session started without one.
func antigravityStartModel(ctx context.Context, client *parallelworks.Client, account string) (string, error) {
	if err := (antigravityBackend{}).require(ctx, client); err != nil {
		return "", err
	}
	id, err := antigravityModels.forAccount(account).defaultModelID(ctx)
	if err != nil {
		return "", antigravitySignInErr(err)
	}
	if id == "" {
		return "", invalid(problems.ModelInvalid, "Antigravity didn't name the model it starts on; choose one with -m or /model")
	}
	return serverapi.AntigravityModelPrefix + id, nil
}

// replaceAntigravityOldDefault is model, or the model agy starts on for one recorded on the 'default' Antigravity model piko once had, which agy doesn't offer.
func replaceAntigravityOldDefault(ctx context.Context, client *parallelworks.Client, account, model string) (string, error) {
	if model != serverapi.AntigravityModelPrefix+"default" {
		return model, nil
	}
	return antigravityStartModel(ctx, client, account)
}

// refuseModel turns away a model the account's current list doesn't offer. Without one it leaves the check to the next turn, so choosing a model never starts agy.
func (antigravityBackend) refuseModel(model, account string) error {
	models := antigravityModels.forAccount(account).current()
	if len(models) == 0 || slices.ContainsFunc(models, func(m parallelworks.ModelEntry) bool { return m.ID == model }) {
		return nil
	}
	return errAntigravityModelNotOffered(antigravityModelID(model))
}

func errAntigravityModelNotOffered(id string) error {
	return invalid(problems.ModelInvalid, "Antigravity doesn't offer the model %s; pick one of its models from /model", id)
}

func (antigravityBackend) reportStatus(status *serverapi.Status) {
	status.AntigravityAllowed = !antigravityLocallyDisabled()
	status.AntigravityInstalled = antigravityInstalled()
	status.AntigravityAccounts = true
	status.AntigravityLogin = logincli.Supported()
}

// antigravityModelID is model as agy names it.
func antigravityModelID(model string) string {
	return strings.TrimPrefix(model, serverapi.AntigravityModelPrefix)
}

var (
	_ commandBackend = antigravityBackend{}
	_ helperBackend  = antigravityBackend{}
	_ statusBackend  = antigravityBackend{}
)
