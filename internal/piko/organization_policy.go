package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/orgsettings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// organizationPolicy is which integrations on a member's own subscription the organization turned off.
type organizationPolicy struct {
	DisableClaudeCode  *bool `json:"disableClaudeCode"`
	DisableAntigravity *bool `json:"disableAntigravity"`
}

// organizationPolicyAnswers holds each identity's last answer, so a lookup the platform doesn't answer, such as one
// stalled on a dropped connection, keeps that answer rather than failing every turn. It is keyed by
// IdentityFingerprint rather than the platform host, since one daemon can hold clients of several organizations on a host.
var organizationPolicyAnswers sync.Map

// readOrganizationPolicy asks the platform for the organization's policy on every use, so a restriction never waits on
// a refresh. It reads the settings raw, so it also sees keys this SDK predates. integration names the policy in an error.
func readOrganizationPolicy(ctx context.Context, client *parallelworks.Client, integration string) (organizationPolicy, error) {
	identity, named := host.Current().IdentityFingerprint(client)
	lookupCtx, cancel := context.WithTimeout(ctx, orgsettings.Timeout)
	defer cancel()
	body, err := client.GetRaw(lookupCtx, "/api/code/settings")
	var answer struct {
		Settings organizationPolicy `json:"settings"`
	}
	if err == nil {
		err = json.Unmarshal(body, &answer)
	} else {
		err = platformError(err)
	}
	// A sign-in's token is read as the request goes out, so a login saved into its context meanwhile was asked instead.
	if after, _ := host.Current().IdentityFingerprint(client); after != identity {
		named = false
	}
	if err == nil {
		if named {
			organizationPolicyAnswers.Store(identity, answer.Settings)
		}
		return answer.Settings, nil
	}
	if ctx.Err() != nil {
		// Not the request's error, which gives the cause of the cancellation and so doesn't read as one.
		return organizationPolicy{}, ctx.Err()
	}
	if platformAnswered(err) {
		return organizationPolicy{}, err
	}
	if policy, ok := organizationPolicyAnswers.Load(identity); named && ok {
		return policy.(organizationPolicy), nil
	}
	return organizationPolicy{}, fmt.Errorf("could not reach the platform to check the organization's %s policy: %w", integration, err)
}

// platformAnswered reports whether err is the platform's own answer rather than none: a stall, a dropped connection,
// or a failure on its side.
func platformAnswered(err error) bool {
	apiErr, ok := errors.AsType[*parallelworks.APIError](err)
	return ok && apiErr.StatusCode < http.StatusInternalServerError && apiErr.StatusCode != http.StatusTooManyRequests
}

// platformError gives a raw request's error by the platform's message, as the typed client would, rather than its whole body.
func platformError(err error) error {
	apiErr, ok := errors.AsType[*parallelworks.APIError](err)
	if !ok {
		return err
	}
	answer := &parallelworks.ErrorResponse{APIError: apiErr}
	if json.Unmarshal(apiErr.Body, &answer.Detail) != nil {
		return err
	}
	return answer
}

func turnedOn(setting *bool) bool { return setting != nil && *setting }
