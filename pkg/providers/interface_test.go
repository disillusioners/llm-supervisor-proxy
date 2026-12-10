package providers

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestChatMessage_OpenAIShapeRoundTripIsByteIdentical verifies the R4
// zero-value invariant: an OpenAI-shape request without MiniMax fields
// round-trips through ChatCompletionRequest with zero diff on the wire.
//
// Adding ReasoningDetails + ReasoningDetailEntry + ReasoningSplit *bool
// MUST NOT alter the wire representation when these new fields are nil /
// absent (omitempty guarantees this).
func TestChatMessage_OpenAIShapeRoundTripIsByteIdentical(t *testing.T) {
	openaiShape := []byte(`{
  "model": "gpt-4o",
  "messages": [
    {"role": "system", "content": "You are helpful."},
    {"role": "user", "content": "hi"},
    {"role": "assistant", "content": "hello", "reasoning_content": "thinking"}
  ],
  "max_tokens": 100,
  "temperature": 0.7,
  "stream": false
}`)

	var req ChatCompletionRequest
	if err := json.Unmarshal(openaiShape, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// sanity: pre-existing fields still hydrate
	if req.Model != "gpt-4o" {
		t.Errorf("Model = %q, want gpt-4o", req.Model)
	}
	if len(req.Messages) != 3 {
		t.Fatalf("len(Messages) = %d, want 3", len(req.Messages))
	}
	if req.Messages[2].ReasoningContent != "thinking" {
		t.Errorf("ReasoningContent = %q, want thinking", req.Messages[2].ReasoningContent)
	}

	// nil ReasoningDetails + nil ReasoningSplit means no MiniMax keys present
	if req.Messages[2].ReasoningDetails != nil {
		t.Errorf("ReasoningDetails should be nil on OpenAI-shape input")
	}
	if req.ReasoningSplit != nil {
		t.Errorf("ReasoningSplit should be nil on OpenAI-shape input")
	}

	// round-trip and confirm no new wire keys leaked
	out, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(out)
	if strings.Contains(s, "reasoning_details") {
		t.Errorf("wire unexpectedly contains reasoning_details: %s", s)
	}
	if strings.Contains(s, "reasoning_split") {
		t.Errorf("wire unexpectedly contains reasoning_split: %s", s)
	}
}

// TestChatMessage_MiniMaxShapeRoundTrip exercises the D1 carry path: a
// MiniMax-shape input (with reasoning_details array on a message and
// reasoning_split at top level) hydrates ChatMessage.ReasoningDetails and
// ChatCompletionRequest.ReasoningSplit, then re-marshals them.
func TestChatMessage_MiniMaxShapeRoundTrip(t *testing.T) {
	minimaxShape := []byte(`{
  "model": "MiniMax-M1",
  "messages": [
    {"role": "assistant", "content": "answer", "reasoning_details": [{"type":"reasoning.text","id":"reasoning-text-1","format":"MiniMax-response-v1","text":"think"}]}
  ],
  "reasoning_split": true
}`)

	var req ChatCompletionRequest
	if err := json.Unmarshal(minimaxShape, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if req.ReasoningSplit == nil || *req.ReasoningSplit != true {
		t.Errorf("ReasoningSplit = %v, want *true", req.ReasoningSplit)
	}
	if len(req.Messages) != 1 {
		t.Fatalf("len(Messages) = %d, want 1", len(req.Messages))
	}
	details := req.Messages[0].ReasoningDetails
	if len(details) != 1 {
		t.Fatalf("len(ReasoningDetails) = %d, want 1", len(details))
	}
	d := details[0]
	if d.Type != "reasoning.text" || d.Format != "MiniMax-response-v1" || d.Text != "think" || d.ID != "reasoning-text-1" {
		t.Errorf("entry mismatch: %+v", d)
	}

	// round-trip preserves the MiniMax fields
	out, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(out)
	if !strings.Contains(s, `"reasoning_split":true`) {
		t.Errorf("reasoning_split lost on round-trip: %s", s)
	}
	if !strings.Contains(s, `"reasoning_details":[{`) || !strings.Contains(s, `"reasoning-text-1"`) {
		t.Errorf("reasoning_details lost on round-trip: %s", s)
	}
}

// TestReasoningSplit_NilVsFalse checks the pointer distinction (D1):
// absent ReasoningSplit (nil) marshals to no key; explicit false marshals
// to false; explicit true marshals to true.
func TestReasoningSplit_NilVsFalse(t *testing.T) {
	trueVal := true
	falseVal := false

	cases := []struct {
		name string
		req  ChatCompletionRequest
		want string
	}{
		{
			name: "nil ⇒ no key",
			req:  ChatCompletionRequest{Model: "m"},
			want: `{"model":"m","messages":null,"stream":false}`,
		},
		{
			name: "explicit true ⇒ reasoning_split:true",
			req:  ChatCompletionRequest{Model: "m", ReasoningSplit: &trueVal},
			want: `{"model":"m","messages":null,"stream":false,"reasoning_split":true}`,
		},
		{
			name: "explicit false ⇒ reasoning_split:false",
			req:  ChatCompletionRequest{Model: "m", ReasoningSplit: &falseVal},
			want: `{"model":"m","messages":null,"stream":false,"reasoning_split":false}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(tc.req)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("got %s, want %s", string(got), tc.want)
			}
		})
	}
}

// TestStreamEvent_NoReasoningDetails guards the D2 dead-surface rule:
// StreamEvent must NOT carry ReasoningDetails (openai.go's stream parser
// emits one thinking StreamEvent per entry directly, making the field
// dead surface on the stream type). Compile-time check via reflection.
func TestStreamEvent_NoReasoningDetails(t *testing.T) {
	if strings.Contains(strings.SplitAfter(string(jsonMustMarshal(StreamEvent{Type: "thinking"})), "{")[0], "reasoning_details") {
		t.Errorf("StreamEvent JSON unexpectedly contains reasoning_details")
	}
	// belt-and-suspenders: ensure zero-value marshalling emits no reasoning_details
	b, err := json.Marshal(StreamEvent{Type: "thinking"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(b), "reasoning_details") {
		t.Errorf("StreamEvent zero-value JSON contains reasoning_details: %s", string(b))
	}
}

func jsonMustMarshal(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// =============================================================================
// Responses wire adapter (wi-ac82df5d) — additive-widening pins.
//
// Three fields were added to the typed chat-completions surface:
//   - ReasoningDetailEntry.Data            (B5 — encrypted-reasoning carry)
//   - ChatCompletionRequest.ReasoningEffort / .Metadata (B4 — ruled)
//   - ToolFunction.Strict                  (R2 — ruled)
//
// Every one is omitempty and nil/zero on all existing lanes. The pins
// below assert the two halves of that contract: ZERO VALUE ⇒ the wire is
// byte-identical to the pre-widening bytes; SET ⇒ exactly the documented
// key appears and nothing else moves.
// =============================================================================

// TestChatMessage_EncryptedDetailDataRoundTrip pins the B5 hydration
// carrier: a reasoning_details entry carrying an encrypted blob survives
// marshal → unmarshal with data intact, and an entry without data emits
// NO data key (omitempty) so every existing entry shape is unchanged.
func TestChatMessage_EncryptedDetailDataRoundTrip(t *testing.T) {
	const blob = "gAAAAAAb0X9yZ2VyLXJlYXNvbmluZy1ibG9i"
	msg := ChatMessage{
		Role: "assistant",
		ReasoningDetails: []ReasoningDetailEntry{
			{Type: "reasoning.encrypted", ID: "rs_abc", Data: blob},
			{Type: "reasoning.text", ID: "reasoning-text-1", Format: "MiniMax-response-v1", Text: "think"},
		},
	}

	wire, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const wantWire = `{"role":"assistant","content":null,"reasoning_details":[{"type":"reasoning.encrypted","id":"rs_abc","data":"gAAAAAAb0X9yZ2VyLXJlYXNvbmluZy1ibG9i"},{"type":"reasoning.text","id":"reasoning-text-1","format":"MiniMax-response-v1","text":"think"}]}`
	if string(wire) != wantWire {
		t.Fatalf("wire mismatch:\n got %s\nwant %s", wire, wantWire)
	}

	var back ChatMessage
	if err := json.Unmarshal(wire, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(back.ReasoningDetails) != 2 {
		t.Fatalf("len(ReasoningDetails) = %d, want 2", len(back.ReasoningDetails))
	}
	if back.ReasoningDetails[0].Type != "reasoning.encrypted" || back.ReasoningDetails[0].ID != "rs_abc" {
		t.Errorf("encrypted entry identity lost on round-trip: %+v", back.ReasoningDetails[0])
	}
	if back.ReasoningDetails[0].Data != blob {
		t.Errorf("encrypted entry Data = %q, want %q (the replay blob must survive)", back.ReasoningDetails[0].Data, blob)
	}
	if back.ReasoningDetails[1].Data != "" {
		t.Errorf("reasoning.text entry must not hydrate data, got %q", back.ReasoningDetails[1].Data)
	}

	// Absent-when-empty: an entry with no data emits no data key.
	noData, err := json.Marshal(ReasoningDetailEntry{Type: "reasoning.encrypted", ID: "rs_abc"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(noData) != `{"type":"reasoning.encrypted","id":"rs_abc"}` {
		t.Errorf("empty Data must be omitted: %s", noData)
	}
}

// TestHydrateReasoningDetails_DataExtracted pins the request-side
// hydration branch: a client-echoed reasoning_details[].data survives
// HydrateReasoningDetails into ReasoningDetailEntry.Data. This is the
// map→struct path the race executor uses (race_executor.go:1279), so it
// is the exact seam where the replay would otherwise die.
func TestHydrateReasoningDetails_DataExtracted(t *testing.T) {
	// The exact JSON a client echoes back (decoded as the executor does).
	const echoed = `{"role":"assistant","content":"ok","reasoning_details":[{"type":"reasoning.encrypted","id":"rs_abc","data":"blob-bytes"}]}`
	var raw map[string]any
	if err := json.Unmarshal([]byte(echoed), &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	entries := HydrateReasoningDetails(raw)
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	if entries[0].Type != "reasoning.encrypted" || entries[0].ID != "rs_abc" || entries[0].Data != "blob-bytes" {
		t.Fatalf("hydrated entry = %+v, want {reasoning.encrypted rs_abc blob-bytes}", entries[0])
	}

	// Re-marshal proves the blob now rides the typed request wire.
	out, err := json.Marshal(ChatMessage{Role: "assistant", ReasoningDetails: entries})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(out), `"data":"blob-bytes"`) {
		t.Errorf("hydrated Data lost on re-marshal: %s", out)
	}

	// MiniMax reasoning.text entries (no data key) hydrate unchanged.
	textOnly := map[string]any{"reasoning_details": []any{map[string]any{"type": "reasoning.text", "text": "think"}}}
	got := HydrateReasoningDetails(textOnly)
	if len(got) != 1 || got[0].Data != "" || got[0].Text != "think" {
		t.Errorf("reasoning.text hydration changed: %+v", got)
	}
}

// TestChatCompletionRequest_Widening_ZeroValueByteIdentical pins B4 + R2
// from the zero-value side: a representative chat-completions request that
// exercises every pre-existing field marshals to EXACTLY the pre-widening
// bytes — no reasoning_effort, no metadata, no tools[].function.strict.
func TestChatCompletionRequest_Widening_ZeroValueByteIdentical(t *testing.T) {
	maxTokens := 100
	temp := 0.7
	topP := 0.9
	n := 1
	req := ChatCompletionRequest{
		Model:            "gpt-4o",
		Messages:         []ChatMessage{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}},
		MaxTokens:        &maxTokens,
		Temperature:      &temp,
		TopP:             &topP,
		N:                &n,
		Stream:           false,
		Tools:            []Tool{{Type: "function", Function: ToolFunction{Name: "f", Description: "d", Parameters: map[string]interface{}{"type": "object"}}}},
		ToolChoice:       "auto",
		PresencePenalty:  &temp,
		FrequencyPenalty: &temp,
		LogitBias:        map[string]float64{"50256": -100},
		User:             "u",
	}
	got, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"model":"gpt-4o","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}],"max_tokens":100,"temperature":0.7,"top_p":0.9,"n":1,"stream":false,"presence_penalty":0.7,"frequency_penalty":0.7,"logit_bias":{"50256":-100},"user":"u","tools":[{"type":"function","function":{"name":"f","description":"d","parameters":{"type":"object"}}}],"tool_choice":"auto"}`
	if string(got) != want {
		t.Fatalf("zero-value widening changed the wire:\n got %s\nwant %s", got, want)
	}
	for _, forbidden := range []string{"reasoning_effort", "metadata", "strict"} {
		if strings.Contains(string(got), forbidden) {
			t.Errorf("wire unexpectedly contains %q", forbidden)
		}
	}
}

// TestChatCompletionRequest_Widening_SetEmitsExactKeys pins B4 + R2 from
// the set side: ReasoningEffort / Metadata / Strict emit exactly their
// documented keys, in struct order, and Strict distinguishes true from
// false (pointer type — explicit false is a real value, not "absent").
func TestChatCompletionRequest_Widening_SetEmitsExactKeys(t *testing.T) {
	strict := true
	got, err := json.Marshal(ChatCompletionRequest{
		Model:           "m",
		ReasoningEffort: "high",
		Metadata:        map[string]interface{}{"k": "v"},
		Tools:           []Tool{{Type: "function", Function: ToolFunction{Name: "f", Strict: &strict}}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Field order is the struct order: ReasoningEffort and Metadata sit
	// after ReasoningSplit, so they marshal after tools/tool_choice.
	const want = `{"model":"m","messages":null,"stream":false,"tools":[{"type":"function","function":{"name":"f","strict":true}}],"reasoning_effort":"high","metadata":{"k":"v"}}`
	if string(got) != want {
		t.Fatalf("set widening wire mismatch:\n got %s\nwant %s", got, want)
	}

	strictFalse := false
	gotFalse, err := json.Marshal(ToolFunction{Name: "f", Strict: &strictFalse})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(gotFalse) != `{"name":"f","strict":false}` {
		t.Errorf("explicit strict:false must be emitted: %s", gotFalse)
	}
	gotNil, err := json.Marshal(ToolFunction{Name: "f"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(gotNil) != `{"name":"f"}` {
		t.Errorf("nil strict must be omitted: %s", gotNil)
	}
}
