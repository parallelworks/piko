// Package orgsettings reads and applies the organization's Code settings.
package orgsettings

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// Timeout bounds a request for the organization's Code settings.
const Timeout = 10 * time.Second

// orgExcludedKeys are never taken from the organization: each runs code, grants approval, deletes the member's data, or is read per settings file.
var orgExcludedKeys = []string{"permissions", "allowedTools", "permissionMode", "useAutoModeDuringPlan", "remoteControl", "mcpServers", "hooks", "disableAllHooks", "disableSkillShellExecution", "allowedEnvVars", "webFetchAllowedPrivateNetworks", "trustedSkills", "disabledSkills", "workspaceSettingsTrust", "sessionRetentionDays"}

// Layer holds the most recently read organization settings. Its zero value is ready to use.
type Layer struct {
	mu      sync.Mutex
	tried   bool
	reading chan struct{} // closed when the read in flight ends; nil while none runs
	name    string
	keys    map[string]json.RawMessage
}

// Refresh reads the organization's settings again, one refresh at a time, holding callers up only until the first read ends.
func (o *Layer) Refresh(ctx context.Context, client *parallelworks.Client) {
	o.mu.Lock()
	tried, reading := o.tried, o.reading
	if reading == nil {
		reading = make(chan struct{})
		o.reading = reading
		go o.read(context.WithoutCancel(ctx), client, reading)
	}
	o.mu.Unlock()
	if !tried {
		<-reading
	}
}

func (o *Layer) read(ctx context.Context, client *parallelworks.Client, done chan struct{}) {
	defer close(done)
	o.Fetch(ctx, client)
	o.mu.Lock()
	o.reading = nil
	o.mu.Unlock()
}

// Fetch reads the organization's settings and reports whether it could; when the read fails, the ones read before stay.
func (o *Layer) Fetch(ctx context.Context, client *parallelworks.Client) bool {
	name, keys, ok := readOrgSettings(ctx, client)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tried = true
	if ok {
		o.name, o.keys = name, keys
	}
	return ok
}

func readOrgSettings(ctx context.Context, client *parallelworks.Client) (string, map[string]json.RawMessage, bool) {
	if client == nil {
		return "", nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	// Raw, so a key the platform adds applies in every piko that has the setting, not only builds with a newer SDK.
	body, err := client.GetRaw(ctx, "/api/code/settings")
	if err != nil {
		return "", nil, false
	}
	var resp struct {
		OrganizationDisplayName string                     `json:"organizationDisplayName"`
		Settings                map[string]json.RawMessage `json:"settings"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return "", nil, false
	}
	return resp.OrganizationDisplayName, resp.Settings, true
}

// CreditFor names the organization when it sets key, for showing where a value came from.
func (o *Layer) CreditFor(key string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, ok := o.keys[key]; !ok {
		return ""
	}
	return o.name
}

// Sets reports whether the last successful read contained key.
func (o *Layer) Sets(key string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.keys[key]
	return ok
}

// Apply sets each key the organization sets, whole and even when zero; one that doesn't decode keeps the member's.
func (o *Layer) Apply(s *settings.CodeSettings) {
	o.mu.Lock()
	keys := o.keys
	o.mu.Unlock()
	fields := reflect.ValueOf(s).Elem()
	for i, key := range codeSettingsKeys() {
		raw, ok := keys[key]
		if !ok {
			continue
		}
		if key == "sandbox" {
			var r settings.SandboxRequirements
			if json.Unmarshal(raw, &r) == nil {
				s.TightenSandbox(r)
			}
			continue
		}
		if slices.Contains(orgExcludedKeys, key) {
			continue
		}
		value := reflect.New(fields.Field(i).Type())
		if json.Unmarshal(raw, value.Interface()) == nil {
			fields.Field(i).Set(value.Elem())
		}
	}
}

var codeSettingsKeys = sync.OnceValue(func() []string {
	t := reflect.TypeFor[settings.CodeSettings]()
	keys := make([]string, t.NumField())
	for i := range keys {
		keys[i], _, _ = strings.Cut(t.Field(i).Tag.Get("json"), ",")
	}
	return keys
})

// ResetForTest clears a shared fixture once its background refresh ends. Tests must stop initiating reads first.
func (o *Layer) ResetForTest() {
	for {
		o.mu.Lock()
		reading := o.reading
		if reading == nil {
			o.tried, o.name, o.keys = false, "", nil
			o.mu.Unlock()
			return
		}
		o.mu.Unlock()
		<-reading
	}
}
