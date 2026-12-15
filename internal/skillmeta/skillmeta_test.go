package skillmeta

import (
	"slices"
	"strings"
	"testing"
)

func TestDecode(t *testing.T) {
	meta, err := Decode(`name: review
description: "Review: a change"
metadata:
  paths: "source"
  version: "1"
other: ignored
context: fork
agent: Explore
background: false
model: inherit
effort: XHigh
user-invocable: false
disable-model-invocation: true
compatibility: ""`)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Name != "review" || meta.Description != "Review: a change" || meta.Metadata["paths"] != "source" || meta.Metadata["version"] != "1" ||
		!meta.HasContext || meta.Context != "fork" || meta.Agent != "Explore" || meta.Model != "inherit" || meta.Effort != "XHigh" ||
		meta.Background == nil || *meta.Background || meta.UserInvocable == nil || *meta.UserInvocable || !meta.DisableModelInvocation ||
		!meta.HasCompatibility || meta.Compatibility != "" {
		t.Errorf("unexpected fields: %+v", meta)
	}
	meta, err = Decode("name: review\ndescription: d")
	if err != nil {
		t.Fatal(err)
	}
	if meta.HasContext || meta.HasCompatibility || meta.Background != nil || meta.UserInvocable != nil {
		t.Errorf("missing fields treated as set: %+v", meta)
	}
}

func TestCommandFields(t *testing.T) {
	key, value, ok := CutField(`allowed-tools : "ReadFile, Bash(git status:*)"`)
	if !ok || key != "allowed-tools" || value != "ReadFile, Bash(git status:*)" {
		t.Fatalf("CutField = %q, %q, %t", key, value, ok)
	}
	if got, comma := SplitScalarList(value); !comma || !slices.Equal(got, []string{"ReadFile", "Bash(git status:*)"}) {
		t.Errorf("SplitScalarList = %q, %t", got, comma)
	}
	for _, line := range []string{"  allowed-tools: ReadFile", "\tallowed-tools: ReadFile", "no colon"} {
		if _, _, ok := CutField(line); ok {
			t.Errorf("CutField accepted %q", line)
		}
	}
}

func TestDecodeLists(t *testing.T) {
	for _, tt := range []struct {
		name      string
		fields    string
		tools     []string
		arguments []string
	}{
		{
			name:      "space-string-tools",
			fields:    "allowed-tools: ReadFile Bash(git status:*) GrepSearch\narguments: issue branch",
			tools:     []string{"ReadFile", "Bash(git status:*)", "GrepSearch"},
			arguments: []string{"issue", "branch"},
		},
		{
			name:      "named-arguments-comma-string",
			fields:    "allowed-tools: ReadFile Bash(a, (b, c))\narguments: issue, branch",
			tools:     []string{"ReadFile", "Bash(a, (b, c))"},
			arguments: []string{"issue", "branch"},
		},
		{
			name:      "named-arguments-list",
			fields:    "allowed-tools: ['ReadFile, Bash', GrepSearch]\narguments:\n  - issue\n  - branch",
			tools:     []string{"ReadFile, Bash", "GrepSearch"},
			arguments: []string{"issue", "branch"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meta, err := Decode(tt.fields)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(meta.AllowedTools, tt.tools) || !slices.Equal(meta.Arguments, tt.arguments) {
				t.Errorf("tools = %q, arguments = %q; want %q, %q", meta.AllowedTools, meta.Arguments, tt.tools, tt.arguments)
			}
		})
	}
}

func TestDecodeDiagnostics(t *testing.T) {
	for _, tt := range []struct{ fields, want string }{
		{"", "frontmatter must be a YAML mapping"},
		{"[review]", "frontmatter is not valid YAML: yaml: unmarshal errors:\n  line 1: cannot unmarshal !!seq into piko.skillFrontmatter"},
		{"arguments: !!null {}\nallowed-tools: !!null {}", "frontmatter is not valid YAML: yaml: unmarshal errors:\n  line 1: cannot unmarshal !!null `` into piko.stringOrList\n  line 2: cannot unmarshal !!null `` into piko.allowedToolsValue"},
		{"name: x\n'name': y\ndescription: d\ndescription: 42\nhooks: {}", "duplicate frontmatter field(s) are ambiguous: description, name"},
		{"name: x\nname: [bad\n  nested: x\n\tnested: y", "duplicate frontmatter field(s) are ambiguous: name"},
		{"name: 123\nallowed-tools: ReadFile, Bash(git status:*)\npaths: x", "frontmatter is not valid YAML: allowed-tools scalar must be space-separated"},
		{"name: 123\ndescription: false\npaths: x", `frontmatter field "name" must be a string`},
		{"allowed-tools: [ReadFile, 3]", `frontmatter field "allowed-tools" must contain only strings`},
		{"arguments: false", `frontmatter field "arguments" must be a string or list of strings`},
		{"metadata: {version: 1}", `frontmatter field "metadata" must be a string-to-string mapping`},
		{"metadata: {1: version}", `frontmatter field "metadata" must be a string-to-string mapping`},
		{"disable-model-invocation: yes\nuser-invocable: no", `frontmatter field "disable-model-invocation" must be a boolean`},
		{"user_invocable: false\npaths: src/**", "unsupported behavior-changing frontmatter field(s): paths, user_invocable"},
	} {
		_, err := Decode(tt.fields)
		if err == nil || err.Error() != tt.want {
			t.Errorf("Decode(%q) error = %v, want %q", tt.fields, err, tt.want)
		}
	}
}

func TestDecodeRejectsUnsupportedBehaviorChangingFields(t *testing.T) {
	fields := []string{
		"allowedTools", "allowed_tools", "disable_model_invocation",
		"disallowed-tools", "disallowedTools", "hooks", "paths",
		"shell", "user_invocable", "when_to_use",
	}
	for _, field := range fields {
		t.Run(field, func(t *testing.T) {
			_, err := Decode("name: review\ndescription: d\n" + field + ": value")
			if err == nil || err.Error() != "unsupported behavior-changing frontmatter field(s): "+field {
				t.Fatalf("field %q was not diagnosed: %v", field, err)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	description := strings.Repeat("界", 1024)
	compatibility := strings.Repeat("界", 500)
	if err := Validate("review", description, compatibility, true); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, description, compatibility string
		provided                         bool
		want                             string
	}{
		{"", "", "", false, `required frontmatter field "name" is missing or empty`},
		{"review", "", "", false, `required frontmatter field "description" is missing or empty`},
		{"", description + "x", "", false, "description is longer than the 1024-character Agent Skills limit"},
		{"", description + "x", compatibility + "x", true, "compatibility is longer than the 500-character Agent Skills limit"},
		{"", description + "x", "", true, "compatibility must be a non-empty string when provided"},
	} {
		err := Validate(tt.name, tt.description, tt.compatibility, tt.provided)
		if err == nil || err.Error() != tt.want {
			t.Errorf("Validate error = %v, want %q", err, tt.want)
		}
	}
}
