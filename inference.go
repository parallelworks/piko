package code

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/inference"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/internal/auth"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type inferenceTarget struct {
	client  *parallelworks.Client
	model   string
	prefix  string
	headers map[string]string
}

func validateEndpointModel(model string) error {
	if inference.IsModel(model) {
		if _, _, err := inference.Lookup(model); err != nil {
			return invalid(problems.ModelInvalid, "%s", err)
		}
	}
	return nil
}

func (c *daemonConn) requireInferenceModel(ctx context.Context, model string) error {
	if !inference.IsModel(model) {
		return nil
	}
	status, err := c.status(ctx)
	if err != nil {
		return err
	}
	if !status.InferenceServers {
		return errors.New("restart the piko daemon before selecting an inference server model")
	}
	return nil
}

func (c *daemonConn) requireInferenceCommand(ctx context.Context, name, args string) error {
	if name == "model" {
		return c.requireInferenceModel(ctx, strings.TrimSpace(args))
	}
	return nil
}

// notSignedInError is an ACTIVATE model asked of a process with no platform sign-in, which no retry can fix.
type notSignedInError struct{ host string }

func (e *notSignedInError) Error() string {
	platform := "ACTIVATE"
	if e.host != "" {
		platform += " at " + e.host
	}
	return fmt.Sprintf("not signed in to %s: run /auth in this session, or `%s auth` on this machine, then try again", platform, host.Current().ProgramName())
}

func resolveInferenceTarget(client *parallelworks.Client, model, allocation string) (inferenceTarget, error) {
	if !inference.IsModel(model) {
		if client == nil || client.PlatformHost() == "" {
			return inferenceTarget{}, &notSignedInError{host: auth.GetEffectivePlatformHost()}
		}
		return inferenceTarget{client: client, model: model, prefix: "/api/openai/v1", headers: aiRequestHeaders(allocation)}, nil
	}
	endpointClient, id, err := inference.Resolve(model)
	if err != nil {
		return inferenceTarget{}, err
	}
	return inferenceTarget{client: endpointClient, model: id}, nil
}

// An unconfigured platform must not prevent a host-only inference session from starting.
func codePlatformClient(ctx context.Context) (*parallelworks.Client, error) {
	client, err := auth.GetSDKClient(ctx)
	if errors.Is(err, parallelworks.ErrNoContextConfigured) || errors.Is(err, parallelworks.ErrNoCredentials) || errors.Is(err, parallelworks.ErrNoContextsAvailable) {
		return parallelworks.NewClient(""), nil
	}
	return client, err
}

func (*Agent) EndpointModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	catalog, err := inference.DefaultCache.Load(ctx, refresh)
	if err != nil {
		return nil, err
	}
	return catalog.Models, catalog.Err()
}

func (r *ClientRunner) EndpointModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	path := "/v1/inference/models"
	if r.SessionId() != "" {
		path = "/v1/sessions/" + url.PathEscape(r.SessionId()) + "/inference/models"
	}
	var catalog inference.Catalog
	err := r.conn.call(ctx, http.MethodGet, path+"?refresh="+strconv.FormatBool(refresh), nil, &catalog)
	if err != nil {
		return nil, err
	}
	return catalog.Models, catalog.Err()
}

func (s *appServer) registerInferenceRoutes(api huma.API) {
	type catalogInput struct {
		Refresh    bool   `query:"refresh"`
		RemoteUser string `header:"X-PW-User"`
	}
	type sessionInput struct {
		Refresh    bool   `query:"refresh"`
		Id         string `path:"id"`
		RemoteUser string `header:"X-PW-User"`
	}
	type output struct {
		Body inference.Catalog
	}
	catalog := func(ctx context.Context, refresh bool) (*output, error) {
		models, err := inference.DefaultCache.Load(ctx, refresh)
		if err != nil {
			return nil, err
		}
		return &output{Body: models}, nil
	}
	huma.Get(api, "/v1/inference/models", func(ctx context.Context, in *catalogInput) (*output, error) {
		if in.RemoteUser != "" && !loadRemotePolicy().remoteStart {
			return nil, mapSessionErr(errRemoteStartOff)
		}
		return catalog(ctx, in.Refresh)
	})
	huma.Get(api, "/v1/sessions/{id}/inference/models", func(ctx context.Context, in *sessionInput) (*output, error) {
		if _, err := s.steeredSession(in.Id, in.RemoteUser != ""); err != nil {
			return nil, err
		}
		return catalog(ctx, in.Refresh)
	})
}
