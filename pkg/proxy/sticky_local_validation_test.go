package proxy

// toolcall-buffer-integrity, review fix iteration 2 #5: the sticky
// last-success invalidation must NOT fire for a LOCAL tool-call-id
// rejection — no upstream was contacted, so the failure says nothing
// about the recorded winner's health. Unpinning it would discard a
// healthy binding over a payload no upstream ever saw (the same
// mis-attribution class the D-1 meter exclusion closed).
//
// Both directions are pinned at the coordinator seam
// (race_coordinator.go, the failure receipt):
//   (a) a local tool-id 400  → the sticky winner SURVIVES, 0 upstream hits;
//   (b) a REAL upstream failure → the sticky winner is still invalidated
//       (existing behaviour, byte-for-byte).

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/stickyorder"
)

// stickyTestKey is the conversation key the coordinator is built with —
// the same key the sticky winner is pre-recorded under.
const stickyTestKey = "conv-key-sticky-tcid"

// waitForStickyOutcome runs the coordinator to its terminal all-failed
// resolution and asserts no winner was declared.
func waitForStickyOutcome(t *testing.T, coord *raceCoordinator) {
	t.Helper()
	coord.Start()
	if winner := coord.WaitForWinner(); winner != nil {
		t.Fatalf("expected NO winner, got model=%s", winner.modelID)
	}
	select {
	case <-coord.done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the race coordinator to finish")
	}
}

// (a) A LOCAL tool-call-id rejection must leave the sticky winner intact
// (and must not touch the upstream).
func TestStickyInvalidation_LocalToolCallID400_KeepsWinner(t *testing.T) {
	// The unpairable-id body: the tool result carries an EMPTY tool_call_id.
	rawBody := `{"model":"glm-agentic","stream":false,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"","content":"ok"}]}`

	coord, hits := newLocalValidationCoordinator(t, rawBody)
	cfg := coord.cfg
	cfg.StickyLastSuccessEnabled = true

	sticky := stickyorder.NewEngine(time.Minute, time.Hour)
	t.Cleanup(sticky.Stop)
	coord.sticky = sticky
	coord.conversationKey = stickyTestKey
	// The attempt's model IS the recorded winner, so any unfiltered
	// failure would unpin the slot.
	sticky.RecordSuccess(stickyTestKey, "glm-agentic")

	waitForStickyOutcome(t, coord)

	if got := atomic.LoadInt32(hits); got != 0 {
		t.Errorf("upstream hit count = %d, want 0 (the rejection is local)", got)
	}
	if model, ok := sticky.Get(stickyTestKey); !ok || model != "glm-agentic" {
		t.Errorf("the sticky winner must SURVIVE a local tool-id rejection: got model=%q ok=%v, want model=%q ok=true", model, ok, "glm-agentic")
	}
}

// (b) A REAL upstream failure must still invalidate the sticky winner —
// existing behaviour, unchanged by the #5 skip.
func TestStickyInvalidation_RealUpstreamFailure_StillInvalidates(t *testing.T) {
	// A well-formed body (no tool ids involved) that fails upstream.
	rawBody := `{"model":"glm-agentic","stream":false,"messages":[{"role":"user","content":"hi"}]}`

	coord, hits := newLocalValidationCoordinator(t, rawBody, http.StatusInternalServerError)
	cfg := coord.cfg
	cfg.StickyLastSuccessEnabled = true

	sticky := stickyorder.NewEngine(time.Minute, time.Hour)
	t.Cleanup(sticky.Stop)
	coord.sticky = sticky
	coord.conversationKey = stickyTestKey
	sticky.RecordSuccess(stickyTestKey, "glm-agentic")

	waitForStickyOutcome(t, coord)

	if got := atomic.LoadInt32(hits); got == 0 {
		t.Errorf("upstream hit count = 0, want > 0 (the failure must be REAL, not local)")
	}
	if _, ok := sticky.Get(stickyTestKey); ok {
		t.Errorf("the sticky winner must be INVALIDATED by a real upstream failure")
	}
}
