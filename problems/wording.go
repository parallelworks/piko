package problems

import (
	"slices"
	"strings"
)

// UnknownErrorMessage is the message the API returns for an unhandled internal error — the
// catch-all when there is no user-facing message to show. Clients match on it to substitute
// their own context rather than surfacing this opaque string.
const UnknownErrorMessage = "Unknown error"

// AIManualModelRejectedCode is the problem code the platform answers with when an AI provider refuses a model
// added to its connection by name, which no retry with a smaller request fixes.
const AIManualModelRejectedCode = "ai_manual_model_rejected"

var requestTooLargeWordings = []string{"request_too_large", "request entity too large", "request body is too large", "payload too large"}

// SaysRequestTooLarge reports whether a provider's message rejects a request for its size, which an upstream AI gateway does with a 400.
func SaysRequestTooLarge(message string) bool {
	message = strings.ToLower(message)
	return slices.ContainsFunc(requestTooLargeWordings, func(wording string) bool { return strings.Contains(message, wording) })
}
