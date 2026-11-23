package models

import "strings"

// Error type constants (for error.type field)
const (
	ErrorTypeRateLimit           = "rate_limit"
	ErrorTypeTooManyRequests     = "too_many_requests"
	ErrorTypeAuthenticationError = "authentication_error"
	ErrorTypeContextOverflow     = "context_length_exceeded"
	ErrorTypeUpstreamError       = "upstream_error"
	ErrorTypeServerError         = "server_error"
	// ErrorTypeInvalidRequest is the client-attributable envelope type:
	// a 400/413/415/422 the CLIENT payload caused. wi-4d2c8e17 F2 —
	// the coordinator must surface that status to the caller instead
	// of masking it as a 502/timeout (retrying the same bytes on
	// another member is guaranteed thrash).
	ErrorTypeInvalidRequest = "invalid_request_error"
)

// Error code constants (for error.code field - triggers OpenCode retry detection)
const (
	ErrorCodeRateLimit   = "rate_limit"
	ErrorCodeExhausted   = "exhausted"
	ErrorCodeUnavailable = "unavailable"
)

// OpenAIErrorResponse is the OpenAI-compatible error format.
// Used for OpenAI endpoint responses.
// Format: {"error": {"type": "...", "code": "...", "message": "..."}}
type OpenAIErrorResponse struct {
	Error ErrorDetails `json:"error"`
}

// AnthropicErrorResponse is the Anthropic-compatible error format.
// Used for Anthropic endpoint responses (HTTP errors, not SSE).
// Format: {"type": "error", "error": {"type": "...", "message": "..."}}
type AnthropicErrorResponse struct {
	Type  string       `json:"type"` // Always "error"
	Error ErrorDetails `json:"error"`
}

type ErrorDetails struct {
	Type    string `json:"type,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`

	// UpstreamErrorType / UpstreamErrorCode carry the UPSTREAM's OWN
	// error-envelope type/code alongside the proxy's derived
	// `type`/`code` (2026-11-23 upstream-error observability).
	//
	// WHY ADDITIVE, NOT A REPLACEMENT: the relay DERIVES `type` from
	// the aggregate failure and (on the SSE path) OVERWRITES it with
	// the generic "server_error" while DROPPING `code` entirely — so
	// the upstream's own vocabulary (e.g. z.ai's
	// type="invalid_request_error" / code="1210") was discarded at the
	// boundary and an outage was invisible per-provider. These two
	// fields carry it through WITHOUT touching the existing ones:
	// `type`/`code` keep today's values and today's omission
	// semantics byte-for-byte, and the only client-visible delta is
	// the two NEW keys appearing.
	//
	// omitempty: an envelope with no upstream error behind it (the
	// proxy's own 403/404/502 envelopes, the Anthropic lane's
	// synthetic errors, every pre-existing call site) serializes
	// EXACTLY as before — no empty keys, no shape change.
	//
	// NEVER the raw upstream message: the message stays in `message`
	// (today's behaviour) — the metering fingerprint is a separate,
	// message-free digest (pkg/usage.ErrorFingerprint).
	UpstreamErrorType string `json:"upstream_error_type,omitempty"`
	UpstreamErrorCode string `json:"upstream_error_code,omitempty"`
}

// NewOpenAIError creates a new OpenAI-compatible error response.
// OpenAI format has NO "type" field at root level.
func NewOpenAIError(errorType, code, message string) OpenAIErrorResponse {
	return OpenAIErrorResponse{
		Error: ErrorDetails{
			Type:    errorType,
			Code:    code,
			Message: message,
		},
	}
}

// NewOpenAIErrorWithUpstream creates a new OpenAI-compatible error
// response that ALSO carries the upstream's own error-envelope
// type/code (2026-11-23 upstream-error observability).
//
// The three EXISTING fields keep the caller's values verbatim — this
// constructor only ADDS the two upstream keys. Passing empty
// upstreamType/upstreamCode yields a byte-identical envelope to
// NewOpenAIError (omitempty drops both keys).
//
// The Anthropic lane has no equivalent constructor on purpose: that
// lane does not share the race-coordinator relay path, so an
// Anthropic-shaped upstream passthrough would be untested surface.
//
// The ERROR-METERING coverage boundary is documented in this repo on
// usage.ErrorCounter (pkg/usage/errorcounter.go, "COVERAGE BOUNDARY"):
// the OpenAI/race lane only — the Anthropic and the internal lanes
// are unmetered by design.
func NewOpenAIErrorWithUpstream(errorType, code, message, upstreamType, upstreamCode string) OpenAIErrorResponse {
	resp := NewOpenAIError(errorType, code, message)
	resp.Error.UpstreamErrorType = upstreamType
	resp.Error.UpstreamErrorCode = upstreamCode
	return resp
}

// NewAnthropicError creates a new Anthropic-compatible error response.
// Anthropic format HAS "type": "error" at root level.
func NewAnthropicError(errorType, code, message string) AnthropicErrorResponse {
	return AnthropicErrorResponse{
		Type: "error",
		Error: ErrorDetails{
			Type:    errorType,
			Code:    code,
			Message: message,
		},
	}
}

// Backward compatibility aliases
// Deprecated: Use NewOpenAIError instead for OpenAI endpoint
var NewOpenCodeError = NewOpenAIError

// Deprecated: Use OpenAIErrorResponse instead for OpenAI endpoint
type OpenCodeErrorResponse = OpenAIErrorResponse

// IsContextOverflowError checks if an error indicates context window overflow.
// OpenCode checks these patterns BEFORE retry logic to trigger compaction instead.
func IsContextOverflowError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	patterns := []string{
		"context_length_exceeded",
		"prompt is too long",
		"exceeds the context window",
		"maximum context length",
		"input is too long",
		"reduce the length of the messages",
	}
	for _, p := range patterns {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}
