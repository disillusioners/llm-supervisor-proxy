package proxy

// toolcall-buffer-integrity — the REQUEST-side half of the phantom
// tool_call fix.
//
// A tool call and the tool result that answers it are paired by id. An
// id that is empty (or missing) cannot be paired:
//   - the upstream sees a tool result with no id at all (the id was
//     silently dropped) or a declared call that no result ever satisfies,
//   - and answers MiniMax's `tool call result does not follow tool call
//     (2013)` / `duplicate tool_call id:  (2013)`.
//
// The proxy knows the conversation is malformed BEFORE it reaches an
// upstream, so it rejects it locally with the existing 400 envelope
// (invalid_request_error) instead of forwarding bytes it already knows
// cannot be satisfied — and instead of silently mutating them (the
// `tool_call_id` omitempty seam: an empty id used to vanish from the
// outbound JSON, turning one malformed conversation into a DIFFERENT
// malformed one).
//
// DETECTION POINT: this validation runs in the request→provider
// converter (race_executor.go:convertToProviderRequest), which is where
// the empty id was previously only WARNed about.

import (
	"errors"
	"fmt"
)

// ErrInvalidToolCallID is the sentinel for a request whose tool-call
// ids cannot be paired. The caller maps it to HTTP 400 (the proxy's
// existing client-attributable validation envelope) — see
// race_executor.go:executeInternalRequest.
var ErrInvalidToolCallID = errors.New("invalid tool_call id")

// isLocalValidationFailure reports whether err is the LOCAL tool-call-id
// validation failure — the discriminator for the fabricated 400.
//
// toolcall-buffer-integrity: the request-side validation REJECTS the
// request before any upstream is contacted (race_executor.go
// convertToProviderRequest → executeInternalRequest stamps
// SetHTTPStatus(400)). That 400 is therefore NOT an upstream error, even
// though it carries a 4xx status. The predicate is errors.Is on the one
// sentinel — the same precision contract as the F1 exclusion
// (isSuppressedAttempt): true ONLY for that error, so no real upstream
// 400 is ever excluded and no fabricated status is recorded.
func isLocalValidationFailure(err error) bool {
	return errors.Is(err, ErrInvalidToolCallID)
}

// validateToolCallIDs checks that every tool call / tool result in the
// conversation carries a usable id.
//
// Two shapes are rejected:
//
//  1. a role="tool" message whose tool_call_id is missing or empty —
//     the tool result cannot be matched to the call it answers. This
//     is the exact condition the previous WARN-only check reported.
//
//  2. an assistant tool_call whose id is present but EMPTY — the
//     phantom fingerprint: the proxy's own streaming tool-call buffer
//     used to manufacture such a call, and a client that echoes it back
//     would otherwise replay the phantom into the next turn (the 2013
//     class). An id that is merely ABSENT is left alone: it is not the
//     phantom shape, and rejecting it could break a client that omits
//     the key.
//
// The error message names the offending message index so the client can
// see WHICH part of the conversation is broken.
func validateToolCallIDs(messages []interface{}) error {
	for i, m := range messages {
		msg, ok := m.(map[string]interface{})
		if !ok {
			continue
		}

		role, _ := msg["role"].(string)
		if role == "tool" {
			raw, present := msg["tool_call_id"]
			if !present {
				return fmt.Errorf("%w: messages[%d]: role='tool' message has NO tool_call_id — a tool result must carry the id of the tool call it answers", ErrInvalidToolCallID, i)
			}
			// Two distinct defects, two distinct messages: the sibling
			// ensemble lane repairs poisoned histories from this string,
			// so "empty" must never stand in for a non-string value.
			id, ok := raw.(string)
			if !ok {
				return fmt.Errorf("%w: messages[%d]: role='tool' message has a NON-STRING tool_call_id (got %T) — a tool result must carry the id of the tool call it answers", ErrInvalidToolCallID, i, raw)
			}
			if id == "" {
				return fmt.Errorf("%w: messages[%d]: role='tool' message has an EMPTY tool_call_id — a tool result must carry the id of the tool call it answers", ErrInvalidToolCallID, i)
			}
		}

		toolCalls, ok := msg["tool_calls"].([]interface{})
		if !ok {
			continue
		}
		for j, tc := range toolCalls {
			tcMap, ok := tc.(map[string]interface{})
			if !ok {
				continue
			}
			raw, present := tcMap["id"]
			if !present {
				continue
			}
			// An id that is PRESENT and (empty OR not a string) is invalid.
			// The non-string arm is load-bearing, not pedantry: the
			// request-side hydration type-asserts the id to a string, so
			// `"id": 42` / `null` / `{}` silently hydrates to "" and —
			// providers.ToolCall.ID carrying `json:"id"` WITHOUT
			// omitempty — reaches the upstream as `"id":""`, which is the
			// phantom shape this validation exists to stop. An id that is
			// merely ABSENT stays untouched (see the doc comment above).
			if id, ok := raw.(string); !ok || id == "" {
				return fmt.Errorf("%w: messages[%d].tool_calls[%d]: assistant tool call id must be a non-empty string (got %T) — a non-string or empty id hydrates to \"\" and reaches the upstream as an unpairable tool call", ErrInvalidToolCallID, i, j, raw)
			}
		}
	}
	return nil
}
