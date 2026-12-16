package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type ModelInfo struct {
	Value                 string   `json:"value"`
	ResolvedModel         string   `json:"resolvedModel"`
	DisplayName           string   `json:"displayName"`
	Description           string   `json:"description"`
	SupportsEffort        bool     `json:"supportsEffort"`
	SupportedEffortLevels []string `json:"supportedEffortLevels"`
}

func DiscoverModels(ctx context.Context, cfg Config) ([]ModelInfo, error) {
	data, err := metadataRequest(ctx, cfg, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Models []ModelInfo `json:"models"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, fmt.Errorf("decode Claude model catalog: %w", err)
	}
	if len(response.Models) == 0 {
		return nil, errors.New("Claude Code did not return a model catalog; update Claude Code and refresh the model picker")
	}
	for _, model := range response.Models {
		if strings.TrimSpace(model.Value) == "" {
			return nil, errors.New("Claude Code returned a model with no identifier")
		}
	}
	return response.Models, nil
}
