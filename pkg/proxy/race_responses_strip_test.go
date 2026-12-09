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
// encrypted entry must be untouched by the strip (the common case).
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
	for _, m := range c.Messages {
		if len(m.ReasoningDetails) != 0 {
			t.Fatalf("no encrypted entry was sent, but the strip left reasoning details: %+v", m.ReasoningDetails)
		}
	}
}
