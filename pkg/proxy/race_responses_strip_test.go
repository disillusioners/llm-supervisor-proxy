package proxy

// race_responses_strip_test.go — responses-api-adapter / wi-ac82df5d
// (E8 / W6 — AC-STRIP-1).
//
// The encrypted-reasoning blob (ReasoningDetailEntry.Data) must NEVER
// re-marshal into an outbound chat-completions body on a non-responses lane.
// This is the cross-provider hazard created by stage A adding Data to the
// hydrated entry: without the executor-side strip, a client-echoed blob would
// ride to MiniMax/OpenAI/etc. The carve-out (W6): entries WITHOUT data (the
// MiniMax reasoning.text shape, {type,id} only) ride out byte-identically.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
)

// TestNonResponsesLane_StripsEncryptedReasoningDetails pins the E8 strip on a
// non-responses lane: a hydrated encrypted entry WITH data is removed from
// the outbound request; a no-data sibling is preserved.
func TestNonResponsesLane_StripsEncryptedReasoningDetails(t *testing.T) {
	cap := &seamCaptureProvider{chatResp: &providers.ChatCompletionResponse{ID: "x", Object: "chat.completion", Created: 1, Model: "glm-4-flash", Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}}}}
	seamStubBoth(t, cap)

	cfg := seamConfig("seam-model", models.APITypeChatCompletions, "")
	req := newUpstreamRequest(1, modelTypeSecond, "seam-model", 1024*1024)
	req.SetUseSecondaryUpstream(true)

	// An assistant turn echoing an encrypted reasoning blob AND a text-only
	// reasoning entry.
	body := []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","reasoning_details":[` +
		`{"type":"reasoning.encrypted","id":"rs_1","data":"SECRET-BLOB"},` +
		`{"type":"reasoning.text","id":"rs_text"}]}],"stream":false}`)

	if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}

	c := cap.captured()
	if c == nil {
		t.Fatal("provider captured no request")
	}
	var sawEncrypted, sawText bool
	for _, m := range c.Messages {
		for _, d := range m.ReasoningDetails {
			if d.Data == "SECRET-BLOB" {
				sawEncrypted = true
			}
			if d.Type == "reasoning.text" && d.ID == "rs_text" {
				sawText = true
			}
		}
	}
	if sawEncrypted {
		t.Fatal("encrypted reasoning blob (data) rode out to a non-responses upstream — E8 strip did not fire")
	}
	if !sawText {
		t.Fatal("no-data reasoning entry was dropped; W6 requires it to ride out byte-identically")
	}
}

// TestNonResponsesLane_NoEncryptedEntry_ByteIdentical — a request with NO
// reasoning_details at all must marshal to EXACTLY the pre-change body bytes
// (the strip is a total no-op). This is a true byte compare: the marshalled
// outbound ChatCompletionRequest equals the pinned golden, not a mere
// absence check.
func TestNonResponsesLane_NoEncryptedEntry_ByteIdentical(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)

	cap := &seamCaptureProvider{chatResp: &providers.ChatCompletionResponse{ID: "x", Object: "chat.completion", Created: 1, Model: "glm-4-flash", Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}}}}
	seamStubBoth(t, cap)
	cfg := seamConfig("seam-model", models.APITypeChatCompletions, "")
	req := newUpstreamRequest(1, modelTypeSecond, "seam-model", 1024*1024)
	req.SetUseSecondaryUpstream(true)
	if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	c := cap.captured()
	if c == nil {
		t.Fatal("provider captured no request")
	}
	got, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal outbound request: %v", err)
	}
	const want = `{"model":"glm-4-flash","messages":[{"role":"user","content":"hi"}],"stream":false}`
	if string(got) != want {
		t.Fatalf("no-reasoning outbound body is not byte-identical to the pre-change golden:\n got=%s\nwant=%s", got, want)
	}
}

// TestF2_NonResponsesLane_FabricatedDataStripped_PreChangeShape closes the F2
// byte-identity hole: stage A's hydration extracts `data` for EVERY
// reasoning_details entry type, so a client-fabricated NON-encrypted entry
// ({"type":"reasoning.text","data":"x"}) would otherwise re-marshal a `data`
// key into an outbound chat-completions body. Post-fix the non-responses
// strip clears Data on every kept entry, restoring the pre-change shape (no
// `data` key) while preserving the entry's type/id/text. Drives the REAL
// OpenAIProvider against an httptest upstream and inspects the raw outbound
// bytes (json.Marshal of the typed request is exactly what the provider
// sends, openai.go:120).
func TestF2_NonResponsesLane_FabricatedDataStripped_PreChangeShape(t *testing.T) {
	srv, cap := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c1","object":"chat.completion","created":1,"model":"glm-4-flash",`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	})
	body := []byte(`{"messages":[` +
		`{"role":"user","content":"hi"},` +
		`{"role":"assistant","content":"x","reasoning_details":[{"type":"reasoning.text","id":"rs_text","text":"t","data":"x"}]}],` +
		`"stream":false}`)
	if _, err := runLane(t, srv, models.APITypeChatCompletions, false, body); err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	if len(cap.body) == 0 {
		t.Fatal("upstream captured no outbound body")
	}
	out := string(cap.body)
	if strings.Contains(out, `"data"`) {
		t.Fatalf("outbound CC body re-marshalled a fabricated data key (F2 hole):\n%s", out)
	}
	if !strings.Contains(out, `"type":"reasoning.text"`) ||
		!strings.Contains(out, `"id":"rs_text"`) ||
		!strings.Contains(out, `"text":"t"`) {
		t.Fatalf("strip dropped the entry or one of its fields (type/id/text):\n%s", out)
	}
}

// TestF2_ResponsesLane_EncryptedDataReplayed pins the other half of the strip
// contract: on the responses lane NOTHING is stripped — the client-echoed
// encrypted-reasoning blob (the entry type that actually replays) rides the
// outbound /responses body as a reasoning item's encrypted_content. This is
// the contrast case for the non-responses strip above.
func TestF2_ResponsesLane_EncryptedDataReplayed(t *testing.T) {
	srv, cap := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"r","object":"response","created_at":1,"model":"glm-4-flash","status":"completed",`+
			`"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],`+
			`"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	})
	body := []byte(`{"messages":[` +
		`{"role":"user","content":"hi"},` +
		`{"role":"assistant","content":"x","reasoning_details":[{"type":"reasoning.encrypted","id":"rs_1","data":"SECRET-BLOB"}]}],` +
		`"stream":false}`)
	if _, err := runLane(t, srv, models.APITypeResponses, false, body); err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	if len(cap.body) == 0 {
		t.Fatal("upstream captured no outbound body")
	}
	out := string(cap.body)
	if !strings.Contains(out, `"encrypted_content":"SECRET-BLOB"`) {
		t.Fatalf("responses lane did not replay the encrypted blob (strip must not fire here):\n%s", out)
	}
	if !strings.Contains(out, `"type":"reasoning"`) {
		t.Fatalf("responses lane did not emit a reasoning input item:\n%s", out)
	}
}
