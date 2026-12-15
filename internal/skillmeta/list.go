package skillmeta

import (
	"errors"
	"strings"

	"go.yaml.in/yaml/v3"
)

type arguments []string
type allowedTools []string

func (a *arguments) UnmarshalYAML(node *yaml.Node) error {
	return decodeList(node, (*[]string)(a), true)
}

func (a *allowedTools) UnmarshalYAML(node *yaml.Node) error {
	return decodeList(node, (*[]string)(a), false)
}

func decodeList(node *yaml.Node, items *[]string, allowCommas bool) error {
	if node.Kind == yaml.SequenceNode {
		return node.Decode(items)
	}
	var raw string
	if err := node.Decode(&raw); err != nil {
		return err
	}
	values, comma := SplitScalarList(raw)
	if comma && !allowCommas {
		return errors.New("allowed-tools scalar must be space-separated")
	}
	*items = values
	return nil
}

// SplitScalarList splits on whitespace and commas outside Tool(...).
// Only allowed-tools in a skill rejects comma separators.
func SplitScalarList(s string) (items []string, comma bool) {
	var current strings.Builder
	depth := 0
	flush := func() {
		if item := strings.TrimSpace(current.String()); item != "" {
			items = append(items, item)
		}
		current.Reset()
	}
	for _, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',', ' ', '\t', '\n', '\r':
			if depth == 0 {
				comma = comma || r == ','
				flush()
				continue
			}
		}
		current.WriteRune(r)
	}
	flush()
	return items, comma
}
