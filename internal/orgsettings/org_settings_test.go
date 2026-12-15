package orgsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func settingsClient(t *testing.T, reply func(*http.Request) (int, string)) *parallelworks.Client {
	t.Helper()
	return parallelworks.NewClient("https://platform.invalid", parallelworks.WithHTTPClient(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			assert.Equal(t, "/api/code/settings", r.URL.Path)
			assert.Equal(t, http.MethodGet, r.Method)
			status, body := reply(r)
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}))
}

func fixedSettings(t *testing.T, status int, body string) *parallelworks.Client {
	t.Helper()
	return settingsClient(t, func(*http.Request) (int, string) { return status, body })
}

func TestAFailedReadKeepsTheOrganizationsLastSettings(t *testing.T) {
	var o Layer
	good := fixedSettings(t, http.StatusOK, `{"organizationDisplayName":"Acme Corp","settings":{"includeCoAuthoredBy":false}}`)
	require.True(t, o.Fetch(t.Context(), good))
	for _, client := range []*parallelworks.Client{
		nil,
		fixedSettings(t, http.StatusServiceUnavailable, `{"error":"unavailable"}`),
		fixedSettings(t, http.StatusOK, `{"settings":`),
	} {
		assert.False(t, o.Fetch(t.Context(), client))
		var got settings.CodeSettings
		o.Apply(&got)
		assert.Equal(t, new(false), got.IncludeCoAuthoredBy)
		assert.True(t, o.Sets("includeCoAuthoredBy"))
		assert.Equal(t, "Acme Corp", o.CreditFor("includeCoAuthoredBy"))
	}

	require.True(t, o.Fetch(t.Context(), fixedSettings(t, http.StatusOK, `{"settings":{}}`)))
	assert.False(t, o.Sets("includeCoAuthoredBy"))
	assert.Empty(t, o.CreditFor("includeCoAuthoredBy"))
}

func TestFirstRefreshWaitsAndSharesItsRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var o Layer
		var reads atomic.Int32
		release := make(chan struct{})
		client := settingsClient(t, func(*http.Request) (int, string) {
			reads.Add(1)
			<-release
			return http.StatusOK, `{"settings":{"includeCoAuthoredBy":false}}`
		})
		returned := make(chan struct{}, 2)
		for range 2 {
			go func() {
				o.Refresh(t.Context(), client)
				returned <- struct{}{}
			}()
		}
		synctest.Wait()
		assert.Empty(t, returned, "neither caller should return before the first read")
		assert.EqualValues(t, 1, reads.Load())
		close(release)
		synctest.Wait()
		assert.Len(t, returned, 2)
		assert.True(t, o.Sets("includeCoAuthoredBy"))
	})
}

func TestLaterRefreshDoesNotWaitOrDuplicateARead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var o Layer
		o.Refresh(t.Context(), fixedSettings(t, http.StatusServiceUnavailable, `{"error":"unavailable"}`))

		var reads atomic.Int32
		release := make(chan struct{})
		client := settingsClient(t, func(r *http.Request) (int, string) {
			reads.Add(1)
			deadline, ok := r.Context().Deadline()
			assert.True(t, ok)
			assert.Equal(t, Timeout, time.Until(deadline))
			<-release
			assert.NoError(t, r.Context().Err(), "refresh outlives the caller's cancellation")
			return http.StatusOK, `{"settings":{"includeCoAuthoredBy":false}}`
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		returned := make(chan struct{})
		go func() {
			o.Refresh(ctx, client)
			o.Refresh(ctx, client)
			close(returned)
		}()
		synctest.Wait()
		select {
		case <-returned:
		default:
			t.Error("later refreshes blocked on the background read")
		}
		assert.False(t, o.Sets("includeCoAuthoredBy"))
		assert.EqualValues(t, 1, reads.Load())
		close(release)
		synctest.Wait()
		assert.True(t, o.Sets("includeCoAuthoredBy"))
	})
}

func TestRequiredSandboxOrgOnlyTightens(t *testing.T) {
	s := settings.CodeSettings{Sandbox: &settings.SandboxSettings{RequireFullForWeb: true}}
	o := Layer{keys: map[string]json.RawMessage{"sandbox": json.RawMessage(`{"required":true,"requireFullForWeb":false,"enabled":true,"allowLocalhost":true}`)}}
	o.Apply(&s)
	if !s.Sandbox.Required || !s.Sandbox.RequireFullForWeb || s.SandboxAllowsApproval(false) || s.SandboxLocalhost() {
		t.Fatalf("org sandbox=%+v", s.Sandbox)
	}
}

func TestEveryOrganizationSettingAppliesToPwCode(t *testing.T) {
	for f := range reflect.TypeFor[parallelworks.OrgCodeSettings]().Fields() {
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		t.Run(key, func(t *testing.T) {
			if slices.Contains(orgExcludedKeys, key) {
				t.Fatalf("organizations set %q, which piko never takes from them", key)
			}
			raw, err := json.Marshal(map[string]any{key: sampleValue(f.Type).Interface()})
			require.NoError(t, err)
			strict := json.NewDecoder(bytes.NewReader(raw))
			strict.DisallowUnknownFields()
			require.NoError(t, strict.Decode(&settings.CodeSettings{}), "organizations set %q in a shape piko's settings can't hold", key)

			var o Layer
			client := fixedSettings(t, http.StatusOK, `{"settings":`+string(raw)+`}`)
			require.True(t, o.Fetch(t.Context(), client))
			var got settings.CodeSettings
			o.Apply(&got)
			i := slices.Index(codeSettingsKeys(), key)
			assert.False(t, reflect.ValueOf(got).Field(i).IsZero(), "organizations set %q, but piko's settings don't take it", key)
		})
	}
}

// sampleValue is a value of t with every part set, so none of it drops out of the JSON.
func sampleValue(t reflect.Type) reflect.Value {
	v := reflect.New(t).Elem()
	switch t.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(t.Elem()))
		v.Elem().Set(sampleValue(t.Elem()))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Slice:
		v.Set(reflect.Append(v, sampleValue(t.Elem())))
	case reflect.Map:
		v.Set(reflect.MakeMap(t))
		v.SetMapIndex(sampleValue(t.Key()), sampleValue(t.Elem()))
	case reflect.Struct:
		for i := range t.NumField() {
			if t.Field(i).IsExported() {
				v.Field(i).Set(sampleValue(t.Field(i).Type))
			}
		}
	}
	return v
}
