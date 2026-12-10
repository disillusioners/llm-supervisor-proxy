package proxy

// race_responses_encrypted_test.go — responses-api-adapter / wi-ac82df5d
// (T1.18b / touch #1 — D-3, AC-CHK-1).
//
// Drives the executor stream renderer directly (handleInternalStream) with
// useResponses=true and scripted done events, pinning the done-arm
// delta.reasoning_details emission:
//   - the dedicated chunk lands IMMEDIATELY BEFORE the finish chunk, before
//     data: [DONE];
//   - a degenerate usage-only done (nil Choices) does NOT panic;
//   - a done with NO details is byte-identical to the chat lane (masked for
//     the volatile id/created fields);
//   - an encrypted-only stream (empty content) passes HasModelContent.

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/normalizers"
)

var (
	reChatcmplID  = regexp.MustCompile(`chatcmpl-\d+`)
	reCreatedUnix = regexp.MustCompile(`"created":\d+`)
)

// maskStreamIDs normalizes the volatile framing fields so two stream renders
// compare structurally.
func maskStreamIDs(s string) string {
	s = reChatcmplID.ReplaceAllString(s, "chatcmpl-X")
	s = reCreatedUnix.ReplaceAllString(s, `"created":0`)
	return s
}

// runStream respositories the stream renderer for one scripted provider.
func runResponsesStream(t *testing.T, events []providers.StreamEvent, useResponses bool) (*upstreamRequest, error) {
	t.Helper()
	mock := newMockProvider()
	mock.setStreamEvents(events)
	cfg := newTestConfigSnapshot("internal-model")
	req := newTestUpstreamRequest("internal-model")
	err := handleInternalStream(
		context.Background(),
		mock,
		newChatCompletionRequest(),
		req,
		"internal-model",
		normalizers.NewContext("openai", "0"),
		cfg.ToolRepair,
		cfg.StreamDeadline,
		[]byte(`{"messages":[{"role":"user","content":"test"}]}`),
		useResponses,
	)
	return req, err
}

// TestResponsesLane_Stream_EncryptedReasoningDetailsChunk — the dedicated
// chunk lands immediately before the finish chunk, then [DONE].
func TestResponsesLane_Stream_EncryptedReasoningDetailsChunk(t *testing.T) {
	events := []providers.StreamEvent{
		{Type: "content", Content: "answer"},
		{
			Type:         "done",
			FinishReason: "stop",
			Response: &providers.ChatCompletionResponse{
				Usage: providers.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5},
				Choices: []providers.Choice{{
					Index: 0,
					Message: &providers.ChatMessage{
						Role:    "assistant",
						Content: "answer",
						ReasoningDetails: []providers.ReasoningDetailEntry{
							{Type: providers.ReasoningEncryptedType, ID: "rs_abc", Data: "blob"},
						},
					},
					FinishReason: "stop",
				}},
			},
		},
	}

	req, err := runResponsesStream(t, events, true)
	if err != nil {
		t.Fatalf("handleInternalStream: %v", err)
	}
	out := string(req.buffer.GetAllRawBytes())

	detailsIdx := strings.Index(out, `"reasoning_details"`)
	if detailsIdx < 0 {
		t.Fatalf("no delta.reasoning_details chunk emitted:\n%s", out)
	}
	finishIdx := strings.Index(out, `"finish_reason":"stop"`)
	if finishIdx < 0 {
		t.Fatalf("no finish chunk emitted:\n%s", out)
	}
	if detailsIdx > finishIdx {
		t.Fatalf("reasoning_details chunk must come BEFORE the finish chunk (detailsIdx=%d finishIdx=%d):\n%s", detailsIdx, finishIdx, out)
	}
	doneIdx := strings.LastIndex(out, "data: [DONE]")
	if doneIdx < 0 || doneIdx < finishIdx {
		t.Fatalf("[DONE] must follow the finish chunk:\n%s", out)
	}
	// The encrypted entry shape rides the chunk.
	if !strings.Contains(out, `"type":"reasoning.encrypted"`) || !strings.Contains(out, `"data":"blob"`) {
		t.Fatalf("encrypted entry shape missing from the reasoning_details chunk:\n%s", out)
	}
}

// TestResponsesLane_EncryptedOnly_CountsAsModelContent — an encrypted-only
// done (empty content) must pass HasModelContent via AddContent so the
// coordinator's winner gate accepts it.
func TestResponsesLane_EncryptedOnly_CountsAsModelContent(t *testing.T) {
	events := []providers.StreamEvent{
		{
			Type:         "done",
			FinishReason: "stop",
			Response: &providers.ChatCompletionResponse{
				Choices: []providers.Choice{{
					Index: 0,
					Message: &providers.ChatMessage{
						Role: "assistant",
						ReasoningDetails: []providers.ReasoningDetailEntry{
							{Type: providers.ReasoningEncryptedType, ID: "rs_only", Data: "blob-only"},
						},
					},
					FinishReason: "stop",
				}},
			},
		},
	}
	req, err := runResponsesStream(t, events, true)
	if err != nil {
		t.Fatalf("handleInternalStream: %v", err)
	}
	if !req.buffer.HasModelContent() {
		t.Fatal("encrypted-only stream did not register model content; the winner gate would reject it (AddContent required)")
	}
}

// TestResponsesLane_DegenerateUsageOnlyDone_NoPanic — a done with nil Choices
// (the degenerate usage-only shape flowing through the shared arm for every
// provider) must not panic.
func TestResponsesLane_DegenerateUsageOnlyDone_NoPanic(t *testing.T) {
	events := []providers.StreamEvent{
		{
			Type:         "done",
			FinishReason: "stop",
			Response: &providers.ChatCompletionResponse{
				Usage:   providers.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
				Choices: nil, // degenerate usage-only done
			},
		},
	}
	if _, err := runResponsesStream(t, events, true); err != nil {
		t.Fatalf("handleInternalStream panicked or errored on nil-Choices done: %v", err)
	}
}

// TestResponsesLane_NoDetails_ByteIdenticalToCC — a done with NO reasoning
// details renders byte-identically on the responses and chat lanes (masked
// for id/created). This is the "no details ⇒ byte-identical" pin.
func TestResponsesLane_NoDetails_ByteIdenticalToCC(t *testing.T) {
	events := []providers.StreamEvent{
		{Type: "content", Content: "hello"},
		{Type: "content", Content: " world"},
		{
			Type:         "done",
			FinishReason: "stop",
			Response: &providers.ChatCompletionResponse{
				Usage: providers.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6},
				Choices: []providers.Choice{{
					Index:        0,
					Message:      &providers.ChatMessage{Role: "assistant", Content: "hello world"},
					FinishReason: "stop",
				}},
			},
		},
	}

	respReq, err := runResponsesStream(t, events, true)
	if err != nil {
		t.Fatalf("responses lane: %v", err)
	}
	ccReq, err := runResponsesStream(t, events, false)
	if err != nil {
		t.Fatalf("chat lane: %v", err)
	}
	got := maskStreamIDs(string(respReq.buffer.GetAllRawBytes()))
	want := maskStreamIDs(string(ccReq.buffer.GetAllRawBytes()))
	if got != want {
		t.Fatalf("no-details stream differs between lanes:\n responses=%s\n chat=%s", got, want)
	}
	if strings.Contains(got, "reasoning_details") {
		t.Fatalf("no-details stream must not carry a reasoning_details chunk:\n%s", got)
	}
}

// TestResponsesLane_EncryptedOnly_FirstChunkRole — an ENCRYPTED-ONLY responses
// stream (a done carrying ReasoningDetails with no preceding content/thinking/
// tool delta) must prepend the CC role chunk, so the FIRST client-visible
// chunk carries delta.role="assistant". Sequence:
// role chunk -> reasoning_details chunk -> finish chunk -> data: [DONE].
func TestResponsesLane_EncryptedOnly_FirstChunkRole(t *testing.T) {
	events := []providers.StreamEvent{
		{
			Type:         "done",
			FinishReason: "stop",
			Response: &providers.ChatCompletionResponse{
				Choices: []providers.Choice{{
					Index: 0,
					Message: &providers.ChatMessage{
						Role: "assistant",
						ReasoningDetails: []providers.ReasoningDetailEntry{
							{Type: providers.ReasoningEncryptedType, ID: "rs_only", Data: "blob-only"},
						},
					},
					FinishReason: "stop",
				}},
			},
		},
	}
	req, err := runResponsesStream(t, events, true)
	if err != nil {
		t.Fatalf("handleInternalStream: %v", err)
	}
	out := req.buffer.GetAllRawBytes()

	if role, _ := firstChunkDeltaRole(out); role != "assistant" {
		t.Fatalf("first chunk role = %q, want assistant (encrypted-only stream):\n%s", role, out)
	}

	objs := sseObjects(out)
	chunkDelta := func(o map[string]interface{}) map[string]interface{} {
		choices, _ := o["choices"].([]interface{})
		if len(choices) == 0 {
			return nil
		}
		ch, _ := choices[0].(map[string]interface{})
		d, _ := ch["delta"].(map[string]interface{})
		return d
	}
	if len(objs) != 3 {
		t.Fatalf("want exactly 3 CC chunks (role, details, finish), got %d:\n%s", len(objs), out)
	}
	if _, ok := chunkDelta(objs[0])["reasoning_details"]; ok {
		t.Fatalf("chunk 0 must be the bare role chunk, not the details chunk:\n%s", out)
	}
	if _, ok := chunkDelta(objs[1])["reasoning_details"]; !ok {
		t.Fatalf("chunk 1 must carry reasoning_details:\n%s", out)
	}

	s := string(out)
	roleIdx := strings.Index(s, `"role":"assistant"`)
	detailsIdx := strings.Index(s, `"reasoning_details"`)
	finishIdx := strings.Index(s, `"finish_reason":"stop"`)
	doneIdx := strings.LastIndex(s, "data: [DONE]")
	if !(roleIdx >= 0 && roleIdx < detailsIdx && detailsIdx < finishIdx && finishIdx < doneIdx) {
		t.Fatalf("bad sequence (role=%d details=%d finish=%d done=%d):\n%s", roleIdx, detailsIdx, finishIdx, doneIdx, s)
	}
}
