package piko

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/rs/zerolog"
)

type inferenceResultMetadata struct {
	model, transport, requestedEffort, appliedEffort, requestID, finishReason string
	thinking                                                                  bool
	textBytes                                                                 int
}

var (
	errReviewEmptyAnswer = errors.New("reviewer returned no final answer")
	errReviewInvalidJSON = errors.New("assessment was not valid JSON")
)

func logUnreadableAssessment(ctx context.Context, sessionID, reviewID string, attempt int, err error, outBytes int, m inferenceResultMetadata) {
	kind := "invalid_schema"
	switch {
	case errors.Is(err, errReviewEmptyAnswer):
		kind = "empty_answer"
	case errors.Is(err, errReviewInvalidJSON):
		kind = "invalid_json"
	}
	entry := zerolog.Ctx(ctx).Warn().
		Str("session_id", sessionID).Str("review_id", reviewID).Int("attempt", attempt).
		Str("failure", kind).Str("model", m.model).Str("transport", m.transport).
		Str("requested_effort", diagnosticEffort(m.requestedEffort)).Str("applied_effort", diagnosticEffort(m.appliedEffort)).
		Str("finish_reason", diagnosticFinishReason(m.finishReason)).Bool("thinking_observed", m.thinking).
		Int("final_text_bytes", m.textBytes).Int("assessment_bytes", outBytes)
	// The gateway generates canonical UUIDv4 request IDs. Do not log arbitrary headers from a provider.
	if id, err := uuid.Parse(m.requestID); err == nil && id.Version() == 4 && id.String() == m.requestID {
		entry.Str("request_id", m.requestID)
	}
	entry.Msg("Automatic approval reviewer returned an unreadable assessment")
}

func diagnosticEffort(effort string) string {
	switch effort {
	case "", "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return effort
	}
	if strings.HasPrefix(effort, inference.EffortDroppedPrefix) {
		return "dropped"
	}
	return "unrecognized"
}

func diagnosticFinishReason(reason string) string {
	switch reason {
	case "", "stop", "length", "tool_calls", "function_call", "content_filter", "completed", "incomplete",
		"end_turn", "max_tokens", "stop_sequence", "tool_use", "pause_turn", "refusal", "model_context_window_exceeded":
		return reason
	default:
		return "unrecognized"
	}
}
