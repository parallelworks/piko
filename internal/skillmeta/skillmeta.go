// Package skillmeta decodes and validates the YAML frontmatter of SKILL.md files.
package skillmeta

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const MaxDescriptionLen = 1024

type Frontmatter struct {
	Name                   string            `yaml:"name"`
	Description            string            `yaml:"description"`
	License                string            `yaml:"license"`
	Compatibility          string            `yaml:"compatibility"`
	Metadata               map[string]string `yaml:"metadata"`
	ArgumentHint           string            `yaml:"argument-hint"`
	AllowedTools           allowedTools      `yaml:"allowed-tools"`
	Arguments              arguments         `yaml:"arguments"`
	DisableModelInvocation bool              `yaml:"disable-model-invocation"`
	UserInvocable          *bool             `yaml:"user-invocable"`
	Context                string            `yaml:"context"`
	Agent                  string            `yaml:"agent"`
	Background             *bool             `yaml:"background"`
	Model                  string            `yaml:"model"`
	Effort                 string            `yaml:"effort"`

	// Only explicitly provided top-level fields reject an empty string.
	HasContext       bool `yaml:"-"`
	HasCompatibility bool `yaml:"-"`
}

// Decode checks the YAML structure and types before any fields can be used.
func Decode(fm string) (Frontmatter, error) {
	var document yaml.Node
	err := yaml.Unmarshal([]byte(fm), &document)
	keys := topLevelKeys(fm, &document)
	var duplicates []string
	for key, count := range keys {
		if count > 1 {
			duplicates = append(duplicates, key)
		}
	}
	if len(duplicates) > 0 {
		slices.Sort(duplicates)
		return Frontmatter{}, errors.New("duplicate frontmatter field(s) are ambiguous: " + strings.Join(duplicates, ", "))
	}

	var meta Frontmatter
	if err == nil {
		err = document.Decode(&meta)
	}
	if err != nil {
		return Frontmatter{}, yamlError(err)
	}
	if err := validateTypes(&document); err != nil {
		return Frontmatter{}, err
	}
	var unsupported []string
	for _, key := range []string{
		"allowedTools", "allowed_tools", "disable_model_invocation",
		"disallowed-tools", "disallowedTools", "hooks", "paths",
		"shell", "user_invocable", "when_to_use",
	} {
		if keys[key] > 0 {
			unsupported = append(unsupported, key)
		}
	}
	if len(unsupported) > 0 {
		return Frontmatter{}, errors.New("unsupported behavior-changing frontmatter field(s): " + strings.Join(unsupported, ", "))
	}
	meta.HasContext = keys["context"] > 0
	meta.HasCompatibility = keys["compatibility"] > 0
	return meta, nil
}

// yaml.v3 names the Go destination type in some diagnostics. Keep the original
// discovery diagnostic without rewriting input text.
func yamlError(err error) error {
	if typeErr, ok := errors.AsType[*yaml.TypeError](err); ok {
		for i, msg := range typeErr.Errors {
			start := strings.LastIndexByte(msg, ' ') + 1
			switch msg[start:] {
			case "skillmeta.Frontmatter":
				typeErr.Errors[i] = msg[:start] + "piko.skillFrontmatter"
			case "skillmeta.arguments":
				typeErr.Errors[i] = msg[:start] + "piko.stringOrList"
			case "skillmeta.allowedTools":
				typeErr.Errors[i] = msg[:start] + "piko.allowedToolsValue"
			}
		}
	}
	return fmt.Errorf("frontmatter is not valid YAML: %w", err)
}

// Validate checks the sanitized fields after execution settings have been applied.
// As in discovery, length and compatibility errors take precedence over missing fields.
func Validate(name, description, compatibility string, hasCompatibility bool) error {
	var err error
	if name == "" {
		err = errors.New(`required frontmatter field "name" is missing or empty`)
	} else if description == "" {
		err = errors.New(`required frontmatter field "description" is missing or empty`)
	}
	if utf8.RuneCountInString(description) > MaxDescriptionLen {
		err = fmt.Errorf("description is longer than the %d-character Agent Skills limit", MaxDescriptionLen)
	}
	if utf8.RuneCountInString(compatibility) > 500 {
		err = errors.New("compatibility is longer than the 500-character Agent Skills limit")
	}
	if hasCompatibility && compatibility == "" {
		err = errors.New("compatibility must be a non-empty string when provided")
	}
	return err
}

func topLevelKeys(fm string, document *yaml.Node) map[string]int {
	keys := map[string]int{}
	if len(document.Content) > 0 && document.Content[0].Kind == yaml.MappingNode {
		node := document.Content[0]
		for i := 0; i+1 < len(node.Content); i += 2 {
			keys[node.Content[i].Value]++
		}
		return keys
	}
	// Even malformed YAML gets the duplicate-field diagnostic first. Never
	// use this fallback to populate fields, especially invocation controls.
	for line := range strings.SplitSeq(fm, "\n") {
		if key, _, ok := CutField(line); ok {
			keys[key]++
		}
	}
	return keys
}

// CutField reads an unindented key: value line for custom commands and
// duplicate detection. Further colons belong to the value.
func CutField(line string) (key, val string, ok bool) {
	if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
		return "", "", false
	}
	key, val, ok = strings.Cut(line, ":")
	if !ok {
		return "", "", false
	}
	return strings.TrimSpace(key), strings.Trim(strings.TrimSpace(val), `"'`), true
}

// yaml.v3 can coerce scalars during decoding; check the original tags too.
func validateTypes(document *yaml.Node) error {
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("frontmatter must be a YAML mapping")
	}
	root := document.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, value := root.Content[i].Value, root.Content[i+1]
		switch key {
		case "name", "description", "license", "compatibility", "argument-hint", "context", "agent", "model", "effort":
			if !isString(value) {
				return fmt.Errorf("frontmatter field %q must be a string", key)
			}
		case "allowed-tools", "arguments":
			if isString(value) {
				continue
			}
			if value.Kind != yaml.SequenceNode {
				return fmt.Errorf("frontmatter field %q must be a string or list of strings", key)
			}
			for _, item := range value.Content {
				if !isString(item) {
					return fmt.Errorf("frontmatter field %q must contain only strings", key)
				}
			}
		case "metadata":
			if value.Kind != yaml.MappingNode {
				return fmt.Errorf("frontmatter field %q must be a string-to-string mapping", key)
			}
			for _, entry := range value.Content {
				if !isString(entry) {
					return fmt.Errorf("frontmatter field %q must be a string-to-string mapping", key)
				}
			}
		case "disable-model-invocation", "user-invocable", "background":
			if value.Kind != yaml.ScalarNode || value.Tag != "!!bool" {
				return fmt.Errorf("frontmatter field %q must be a boolean", key)
			}
		}
	}
	return nil
}

func isString(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.Tag == "!!str"
}
