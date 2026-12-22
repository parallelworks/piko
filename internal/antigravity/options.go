package antigravity

import (
	"encoding/json"
	"slices"

	acp "github.com/coder/acp-go-sdk"
)

// Option is a session option agy offers.
type Option string

const (
	OptionModel  Option = "model"
	OptionEffort Option = "thought_level"
)

type Choice struct {
	Value string
	Name  string
}

// Options are a session's model and thinking level, and their choices; a model without thinking levels has none.
type Options struct {
	Model   string
	Models  []Choice
	Effort  string
	Efforts []Choice
}

// Offers reports whether value is one of option's choices.
func (o Options) Offers(option Option, value string) bool {
	choices := o.Models
	if option == OptionEffort {
		choices = o.Efforts
	}
	return slices.ContainsFunc(choices, func(c Choice) bool { return c.Value == value })
}

func parseOptions(options []acp.SessionConfigOption) Options {
	var parsed Options
	for _, option := range options {
		selected := option.Select
		if selected == nil {
			continue
		}
		var choices []Choice
		if list := selected.Options.Ungrouped; list != nil {
			for _, choice := range *list {
				choices = append(choices, Choice{Value: string(choice.Value), Name: choice.Name})
			}
		}
		if groups := selected.Options.Grouped; groups != nil {
			for _, group := range *groups {
				for _, choice := range group.Options {
					choices = append(choices, Choice{Value: string(choice.Value), Name: choice.Name})
				}
			}
		}
		category := ""
		if selected.Category != nil {
			category = string(*selected.Category)
		}
		switch {
		case category == string(acp.SessionConfigOptionCategoryModel) || selected.Id == acp.SessionConfigId(OptionModel):
			parsed.Model, parsed.Models = string(selected.CurrentValue), choices
		case category == string(acp.SessionConfigOptionCategoryThoughtLevel) || selected.Id == acp.SessionConfigId(OptionEffort):
			parsed.Effort, parsed.Efforts = string(selected.CurrentValue), choices
		}
	}
	return parsed
}

// planName reads the Google AI plan agy names in a session's metadata.
func planName(meta acp.Meta) string {
	var antigravity struct {
		Tier struct {
			Name string `json:"name"`
		} `json:"tier"`
	}
	if raw, ok := meta["antigravity"]; ok && json.Unmarshal(raw, &antigravity) == nil {
		return antigravity.Tier.Name
	}
	return ""
}

// reportsRequest tells a usage report agy sends as a request to the model ends, whose metadata names what the turn took so far, from one of the context a conversation holds.
func reportsRequest(meta acp.Meta) bool {
	var antigravity struct {
		TurnUsage *struct{} `json:"turnUsage"`
	}
	raw, ok := meta["antigravity"]
	return ok && json.Unmarshal(raw, &antigravity) == nil && antigravity.TurnUsage != nil
}
