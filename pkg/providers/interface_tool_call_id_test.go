package providers

// toolcall-buffer-integrity — the tool_call_id wire shape.
//
// An EMPTY tool_call_id must be EXPLICIT on the wire: with the old
// `string` + `omitempty` field it was silently dropped, so a malformed
// conversation was forwarded as a DIFFERENT malformed conversation (a
// tool result with no id at all) and the upstream answered
// `tool call result does not follow tool call (2013)`.
//
// The pointer keeps "absent" and "present but empty" apart:
//   nil   → the key is absent (byte-identical to the pre-fix wire for
//           every well-formed request)
//   &""   → the key is present and explicitly empty
//   &"id" → the key is present with the id

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestChatMessage_ToolCallIDWireShape(t *testing.T) {
	cases := []struct {
		name      string
		id        *string
		wantKey   bool
		wantValue string
	}{
		{name: "absent", id: nil, wantKey: false},
		{name: "explicitly empty", id: ToolCallIDPtr(""), wantKey: true, wantValue: ""},
		{name: "populated", id: ToolCallIDPtr("call_1"), wantKey: true, wantValue: "call_1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := ChatMessage{Role: "tool", Content: "ok", ToolCallID: tc.id}
			raw, err := json.Marshal(msg)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var obj map[string]interface{}
			if err := json.Unmarshal(raw, &obj); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			value, present := obj["tool_call_id"]
			if present != tc.wantKey {
				t.Fatalf("tool_call_id present = %v, want %v (body=%s)", present, tc.wantKey, string(raw))
			}
			if tc.wantKey {
				got, ok := value.(string)
				if !ok {
					t.Fatalf("tool_call_id = %v, want a string", value)
				}
				if got != tc.wantValue {
					t.Errorf("tool_call_id = %q, want %q", got, tc.wantValue)
				}
			}
		})
	}
}

// TestChatMessage_ToolCallIDAbsentIsByteIdentical pins the no-regression
// property of the pointer: a request that carries no tool_call_id at all
// marshals EXACTLY as it did before the change (the key is absent —
// omitempty on a pointer drops nil, not "").
func TestChatMessage_ToolCallIDAbsentIsByteIdentical(t *testing.T) {
	raw, err := json.Marshal(ChatMessage{Role: "user", Content: "hi"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "tool_call_id") {
		t.Errorf("a message without a tool_call_id must not carry the key, got %s", string(raw))
	}
}

// TestToolCallIDValue covers the nil-safe read side.
func TestToolCallIDValue(t *testing.T) {
	if got := ToolCallIDValue(nil); got != "" {
		t.Errorf("ToolCallIDValue(nil) = %q, want %q", got, "")
	}
	if got := ToolCallIDValue(ToolCallIDPtr("call_1")); got != "call_1" {
		t.Errorf("ToolCallIDValue(call_1) = %q, want %q", got, "call_1")
	}
	if got := ToolCallIDValue(ToolCallIDPtr("")); got != "" {
		t.Errorf("ToolCallIDValue(empty) = %q, want %q", got, "")
	}
}
