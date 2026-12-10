package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// =============================================================================
// Responses SSE translation (T1.12 / D3 / D-10). Scripted data:-only SSE
// sequences against an httptest upstream; every frame below uses the
// published event names and field names.
// =============================================================================

const (
	respIDFields = `"id":"resp_1","object":"response","created_at":1700000000,"model":"gpt-test"`
	usageFull    = `"usage":{"input_tokens":9,"input_tokens_details":{"cached_tokens":3},"output_tokens":4,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":13}`
	usagePlain   = `"usage":{"input_tokens":5,"input_tokens_details":{"cached_tokens":0},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":7}`
)

// frame renders one pure data: SSE frame (no event: line).
func frame(eventJSON string) string { return "data: " + eventJSON }

// responsesStreamServer serves frames verbatim, each as its own SSE block.
func responsesStreamServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// sseBody joins frames into an SSE body.
func sseBody(frames ...string) string { return strings.Join(frames, "\n\n") + "\n\n" }

// collectStream runs one streaming call and returns every event in order.
func collectStream(t *testing.T, srv *httptest.Server) []StreamEvent {
	t.Helper()
	events, err := responsesProviderAt(t, srv).StreamChatCompletion(context.Background(), &ChatCompletionRequest{
		Model:    "gpt-test",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("StreamChatCompletion: %v", err)
	}
	var out []StreamEvent
	for ev := range events {
		out = append(out, ev)
	}
	return out
}

// mustDone asserts the stream ended with a done event and returns it.
func mustDone(t *testing.T, events []StreamEvent) StreamEvent {
	t.Helper()
	if len(events) == 0 {
		t.Fatal("no events emitted")
	}
	last := events[len(events)-1]
	if last.Type != "done" {
		t.Fatalf("last event = %q (%v), want done — events: %+v", last.Type, last.Error, summarizeEvents(events))
	}
	if last.Response == nil || len(last.Response.Choices) == 0 || last.Response.Choices[0].Message == nil {
		t.Fatalf("done event must carry a Response with a non-nil Choices[0].Message: %+v", last.Response)
	}
	return last
}

// summarizeEvents renders a compact event trace for failure messages.
func summarizeEvents(events []StreamEvent) string {
	var sb strings.Builder
	for _, ev := range events {
		switch ev.Type {
		case "content":
			sb.WriteString("content(" + ev.Content + ") ")
		case "thinking":
			sb.WriteString("thinking(" + ev.ReasoningContent + ") ")
		case "tool_call":
			sb.WriteString("tool_call(")
			for _, tc := range ev.ToolCalls {
				b, _ := json.Marshal(tc)
				sb.Write(b)
			}
			sb.WriteString(") ")
		case "done":
			sb.WriteString("done(" + ev.FinishReason + ") ")
		case "error":
			sb.WriteString("error(" + ev.Error.Error() + ") ")
		default:
			sb.WriteString(ev.Type + " ")
		}
	}
	return strings.TrimSpace(sb.String())
}

// eventsOfType filters the event stream by type.
func eventsOfType(events []StreamEvent, typ string) []StreamEvent {
	var out []StreamEvent
	for _, ev := range events {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

// lifecycle frames shared by the scripted streams.
func createdFrame() string {
	return frame(`{"type":"response.created","response":{` + respIDFields + `,"status":"in_progress","output":[]},"sequence_number":0}`)
}

func completedFrame(output string) string {
	return frame(`{"type":"response.completed","response":{` + respIDFields + `,"status":"completed","error":null,"output":[` + output + `],` + usagePlain + `},"sequence_number":100}`)
}

func TestResponsesStream_TextDeltas(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]},"sequence_number":1}`),
		frame(`{"type":"response.content_part.added","item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]},"sequence_number":2}`),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hel","sequence_number":3}`),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"lo","sequence_number":4}`),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"!","sequence_number":5}`),
		frame(`{"type":"response.output_text.done","item_id":"msg_1","output_index":0,"content_index":0,"text":"Hello!","sequence_number":6}`),
		frame(`{"type":"response.content_part.done","item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"Hello!","annotations":[]},"sequence_number":7}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello!","annotations":[]}]},"sequence_number":8}`),
		completedFrame(`{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello!","annotations":[]}]}`),
	)))

	var contents []string
	for _, ev := range events {
		if ev.Type == "content" {
			contents = append(contents, ev.Content)
		}
	}
	if got := strings.Join(contents, ""); got != "Hello!" {
		t.Errorf("content deltas = %q, want Hello! (exactly the three deltas, the .done full text suppressed)", got)
	}
	if len(contents) != 3 {
		t.Errorf("len(content events) = %d, want 3: %s", len(contents), summarizeEvents(events))
	}
	done := mustDone(t, events)
	if done.Response.Choices[0].Message.Content != "Hello!" {
		t.Errorf("assembled content = %v", done.Response.Choices[0].Message.Content)
	}
	if done.FinishReason != "stop" || done.Response.Choices[0].FinishReason != "stop" {
		t.Errorf("finish = %q / %q, want stop", done.FinishReason, done.Response.Choices[0].FinishReason)
	}
	if done.Response.ID != "resp_1" || done.Response.Model != "gpt-test" || done.Response.Created != 1700000000 || done.Response.Object != "chat.completion" {
		t.Errorf("done response surface = %q %q %d %q", done.Response.ID, done.Response.Model, done.Response.Created, done.Response.Object)
	}
	if done.Response.Usage != (Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7}) {
		t.Errorf("usage = %+v", done.Response.Usage)
	}
}

// TestResponsesStream_SuppressOutputTextDone (AC-SSE-1): output_text.done
// carries the FULL text; emitting it would double the client's output.
func TestResponsesStream_SuppressOutputTextDone(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hel","sequence_number":1}`),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"lo","sequence_number":2}`),
		frame(`{"type":"response.output_text.done","item_id":"msg_1","output_index":0,"content_index":0,"text":"Hello","sequence_number":3}`),
		completedFrame(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello","annotations":[]}]}`),
	)))
	if got := summarizeEvents(eventsOfType(events, "content")); got != "content(Hel) content(lo)" {
		t.Errorf("content events = %s, want exactly the two deltas (no doubled full text)", got)
	}
}

// TestResponsesStream_SuppressReasoningDone (AC-SSE-1): the reasoning
// *.done events carry full text and must not be emitted either.
func TestResponsesStream_SuppressReasoningDone(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.reasoning_summary_part.added","item_id":"rs_1","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""},"sequence_number":1}`),
		frame(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"Thi","sequence_number":2}`),
		frame(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"nk","sequence_number":3}`),
		frame(`{"type":"response.reasoning_summary_text.done","item_id":"rs_1","output_index":0,"summary_index":0,"text":"Think","sequence_number":4}`),
		frame(`{"type":"response.reasoning_summary_part.done","item_id":"rs_1","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":"Think"},"sequence_number":5}`),
		frame(`{"type":"response.reasoning_text.done","item_id":"rs_1","output_index":0,"content_index":0,"text":"Think","sequence_number":6}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"Think"}],"encrypted_content":""},"sequence_number":7}`),
		completedFrame(`{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"Think"}]}`),
	)))
	if got := summarizeEvents(eventsOfType(events, "thinking")); got != "thinking(Thi) thinking(nk)" {
		t.Errorf("thinking events = %s, want exactly the two deltas", got)
	}
	done := mustDone(t, events)
	if done.Response.Choices[0].Message.ReasoningContent != "Think" {
		t.Errorf("assembled reasoning_content = %q, want Think", done.Response.Choices[0].Message.ReasoningContent)
	}
	if done.Response.Choices[0].Message.ReasoningDetails != nil {
		t.Errorf("an empty encrypted_content must not create a reasoning_details entry: %+v", done.Response.Choices[0].Message.ReasoningDetails)
	}
}

// TestResponsesStream_SummaryDeltasWins is the S6 golden: the upstream
// emits BOTH the summary channel and the raw reasoning-text channel; the
// client sees ONE thinking channel (the summary deltas) — never the raw
// deltas interleaved after the summary started.
func TestResponsesStream_SummaryDeltasWins(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"Sum ","sequence_number":1}`),
		frame(`{"type":"response.reasoning_text.delta","item_id":"rs_1","output_index":0,"content_index":0,"delta":"RAW ","sequence_number":2}`),
		frame(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"mary","sequence_number":3}`),
		frame(`{"type":"response.reasoning_text.delta","item_id":"rs_1","output_index":0,"content_index":0,"delta":"raw","sequence_number":4}`),
		frame(`{"type":"response.reasoning_text.done","item_id":"rs_1","output_index":0,"content_index":0,"text":"RAW raw","sequence_number":5}`),
		frame(`{"type":"response.reasoning_summary_text.done","item_id":"rs_1","output_index":0,"summary_index":0,"text":"Sum mary","sequence_number":6}`),
		completedFrame(`{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"Sum mary"}]}`),
	)))
	thinking := eventsOfType(events, "thinking")
	if len(thinking) != 2 || thinking[0].ReasoningContent != "Sum " || thinking[1].ReasoningContent != "mary" {
		t.Errorf("thinking events = %s, want exactly [Sum ][mary] (one channel: summary deltas win)", summarizeEvents(thinking))
	}
	if done := mustDone(t, events); done.Response.Choices[0].Message.ReasoningContent != "Sum mary" {
		t.Errorf("assembled reasoning_content = %q, want %q", done.Response.Choices[0].Message.ReasoningContent, "Sum mary")
	}
}

// TestResponsesStream_RawReasoningTextAlone: when the upstream emits ONLY the
// raw reasoning-text channel (no summary deltas), it is the thinking channel.
func TestResponsesStream_RawReasoningTextAlone(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.reasoning_text.delta","item_id":"rs_1","output_index":0,"content_index":0,"delta":"raw ","sequence_number":1}`),
		frame(`{"type":"response.reasoning_text.delta","item_id":"rs_1","output_index":0,"content_index":0,"delta":"thought","sequence_number":2}`),
		completedFrame(`{"id":"rs_1","type":"reasoning","summary":[]}`),
	)))
	if got := summarizeEvents(eventsOfType(events, "thinking")); got != "thinking(raw ) thinking(thought)" {
		t.Errorf("thinking events = %s, want the two raw reasoning_text deltas", got)
	}
}

// toolLoopFrames is a full tool-loop turn: reasoning (summary + encrypted)
// then a function call announced, streamed and completed.
func toolLoopFrames() []string {
	callDone := `{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_1","name":"get_weather","arguments":"{\"location\":\"Tokyo\"}"}`
	reasoningDone := `{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"I should call the tool"}],"encrypted_content":"blob-rs-1"}`
	return []string{
		createdFrame(),
		frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]},"sequence_number":1}`),
		frame(`{"type":"response.reasoning_summary_part.added","item_id":"rs_1","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""},"sequence_number":2}`),
		frame(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"I should ","sequence_number":3}`),
		frame(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"call the tool","sequence_number":4}`),
		frame(`{"type":"response.reasoning_summary_text.done","item_id":"rs_1","output_index":0,"summary_index":0,"text":"I should call the tool","sequence_number":5}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":` + reasoningDone + `,"sequence_number":6}`),
		frame(`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","status":"in_progress","call_id":"call_1","name":"get_weather","arguments":""},"sequence_number":7}`),
		frame(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"location\"","sequence_number":8}`),
		frame(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":":\"Tokyo\"}","sequence_number":9}`),
		frame(`{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":1,"arguments":"{\"location\":\"Tokyo\"}","sequence_number":10}`),
		frame(`{"type":"response.output_item.done","output_index":1,"item":` + callDone + `,"sequence_number":11}`),
		completedFrame(reasoningDone + `,` + callDone),
		// Trailing bytes after the terminal event must never be read.
		frame(`{"type":"error","code":"server_error","message":"too late","param":null,"sequence_number":101}`),
	}
}

// TestResponsesStream_ToolLoop is the multi-turn tool-call golden: id and
// name ride the FIRST delta, arguments deltas pass through verbatim, the
// encrypted blob is captured on output_item.done, the done response
// assembles the full call, and the stream returns on the terminal latch.
func TestResponsesStream_ToolLoop(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(toolLoopFrames()...)))

	wantTrace := "thinking(I should ) thinking(call the tool) " +
		// ToolCall.Index is omitempty: a call at positional index 0
		// marshals without an index key (the executor assigns it).
		`tool_call({"id":"call_1","type":"function","function":{"name":"get_weather","arguments":""}}) ` +
		`tool_call({"id":"","type":"","function":{"name":"","arguments":"{\"location\""}}) ` +
		`tool_call({"id":"","type":"","function":{"name":"","arguments":":\"Tokyo\"}"}}) ` +
		"done(tool_calls)"
	if got := summarizeEvents(events); got != wantTrace {
		t.Errorf("event trace mismatch:\n got %s\nwant %s", got, wantTrace)
	}

	done := mustDone(t, events)
	msg := done.Response.Choices[0].Message
	if done.FinishReason != "tool_calls" {
		t.Errorf("finish = %q, want tool_calls", done.FinishReason)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "call_1" || msg.ToolCalls[0].Type != "function" ||
		msg.ToolCalls[0].Function.Name != "get_weather" || msg.ToolCalls[0].Function.Arguments != `{"location":"Tokyo"}` {
		t.Errorf("assembled tool_calls = %+v", msg.ToolCalls)
	}
	if msg.ReasoningContent != "I should call the tool" {
		t.Errorf("reasoning_content = %q", msg.ReasoningContent)
	}
	if len(msg.ReasoningDetails) != 1 || msg.ReasoningDetails[0] != (ReasoningDetailEntry{Type: ReasoningEncryptedType, ID: "rs_1", Data: "blob-rs-1"}) {
		t.Errorf("reasoning_details = %+v, want the encrypted blob captured on output_item.done", msg.ReasoningDetails)
	}
	if msg.Content != "" {
		t.Errorf("content = %v, want empty", msg.Content)
	}
	if done.Response.Usage != (Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7}) {
		t.Errorf("usage = %+v", done.Response.Usage)
	}
	// The done event is the LAST event: the trailing error frame was never read.
	if len(eventsOfType(events, "error")) != 0 {
		t.Errorf("bytes after the terminal event must not be read: %s", summarizeEvents(events))
	}
}

// TestResponsesStream_ParallelToolCalls: two function calls interleave their
// events. Indices are assigned by first sight of each item_id and stay
// stable; the done response lists the calls in index order.
func TestResponsesStream_ParallelToolCalls(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"alpha","arguments":""},"sequence_number":1}`),
		frame(`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"beta","arguments":""},"sequence_number":2}`),
		frame(`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"{\"b\":1}","sequence_number":3}`),
		frame(`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":2}","sequence_number":4}`),
		frame(`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"beta","arguments":"{\"b\":1}"},"sequence_number":5}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"alpha","arguments":"{\"a\":2}"},"sequence_number":6}`),
		completedFrame(`{"id":"fc_b","type":"function_call","call_id":"call_b","name":"beta","arguments":"{\"b\":1}"},{"id":"fc_a","type":"function_call","call_id":"call_a","name":"alpha","arguments":"{\"a\":2}"}`),
	)))

	toolEvents := eventsOfType(events, "tool_call")
	if len(toolEvents) != 4 {
		t.Fatalf("len(tool_call events) = %d, want 4: %s", len(toolEvents), summarizeEvents(events))
	}
	// The args deltas keep their item's index regardless of arrival order.
	if toolEvents[2].ToolCalls[0].Index != 1 || toolEvents[2].ToolCalls[0].Function.Arguments != `{"b":1}` {
		t.Errorf("fc_b args delta = %+v, want index 1", toolEvents[2].ToolCalls[0])
	}
	if toolEvents[3].ToolCalls[0].Index != 0 || toolEvents[3].ToolCalls[0].Function.Arguments != `{"a":2}` {
		t.Errorf("fc_a args delta = %+v, want index 0", toolEvents[3].ToolCalls[0])
	}

	done := mustDone(t, events)
	calls := done.Response.Choices[0].Message.ToolCalls
	if len(calls) != 2 || calls[0].ID != "call_a" || calls[0].Function.Arguments != `{"a":2}` || calls[1].ID != "call_b" || calls[1].Function.Arguments != `{"b":1}` {
		t.Errorf("assembled calls = %+v, want [call_a, call_b] in index order", calls)
	}
	if done.FinishReason != "tool_calls" {
		t.Errorf("finish = %q, want tool_calls", done.FinishReason)
	}
}

// TestResponsesStream_UnseenItemArgumentsDelta synthesizes an index for an
// arguments delta whose item was never announced, and the output_item.done
// defensive row supplies the late id/name (AR S9).
func TestResponsesStream_UnseenItemArgumentsDelta(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.function_call_arguments.delta","item_id":"fc_unannounced","output_index":0,"delta":"{\"x\":1}","sequence_number":1}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_unannounced","type":"function_call","call_id":"call_late","name":"late_fn","arguments":"{\"x\":1}"},"sequence_number":2}`),
		completedFrame(`{"id":"fc_unannounced","type":"function_call","call_id":"call_late","name":"late_fn","arguments":"{\"x\":1}"}`),
	)))
	toolEvents := eventsOfType(events, "tool_call")
	if len(toolEvents) != 2 {
		t.Fatalf("len(tool_call events) = %d, want 2 (args delta + late name delta): %s", len(toolEvents), summarizeEvents(events))
	}
	if toolEvents[0].ToolCalls[0].Index != 0 || toolEvents[0].ToolCalls[0].Function.Arguments != `{"x":1}` {
		t.Errorf("unseen-item args delta = %+v, want synthesized index 0", toolEvents[0].ToolCalls[0])
	}
	late := toolEvents[1].ToolCalls[0]
	if late.Index != 0 || late.ID != "call_late" || late.Type != "function" || late.Function.Name != "late_fn" {
		t.Errorf("late name delta = %+v, want {index:0 id:call_late function/late_fn}", late)
	}
	done := mustDone(t, events)
	calls := done.Response.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].ID != "call_late" || calls[0].Function.Name != "late_fn" || calls[0].Function.Arguments != `{"x":1}` {
		t.Errorf("assembled call = %+v", calls)
	}
}

// TestResponsesStream_LateNameDeltaOnlyOnce: the defensive late-name delta
// fires exactly once per call — never for a call whose name was already
// streamed on its first delta.
func TestResponsesStream_LateNameDeltaOnlyOnce(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"","arguments":""},"sequence_number":1}`),
		frame(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{}","sequence_number":2}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"named_now","arguments":"{}"},"sequence_number":3}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"named_now","arguments":"{}"},"sequence_number":4}`),
		completedFrame(`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"named_now","arguments":"{}"}`),
	)))
	toolEvents := eventsOfType(events, "tool_call")
	// intro (id only), args delta, ONE late name delta.
	if len(toolEvents) != 3 {
		t.Fatalf("len(tool_call events) = %d, want 3: %s", len(toolEvents), summarizeEvents(events))
	}
	if toolEvents[2].ToolCalls[0].Function.Name != "named_now" || toolEvents[2].ToolCalls[0].ID != "call_1" {
		t.Errorf("late name delta = %+v", toolEvents[2].ToolCalls[0])
	}
}

// TestResponsesStream_ArgumentsFallbackFromDoneItem: an upstream that sends
// the full arguments only on the done events (no deltas) still yields a
// complete assembled call.
func TestResponsesStream_ArgumentsFallbackFromDoneItem(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"fn","arguments":""},"sequence_number":1}`),
		frame(`{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":0,"arguments":"{\"k\":1}","sequence_number":2}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"fn","arguments":"{\"k\":1}"},"sequence_number":3}`),
		completedFrame(`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"fn","arguments":"{\"k\":1}"}`),
	)))
	done := mustDone(t, events)
	calls := done.Response.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].Function.Arguments != `{"k":1}` {
		t.Errorf("assembled call = %+v, want arguments from the done item", calls)
	}
	// function_call_arguments.done itself emits nothing.
	if got := len(eventsOfType(events, "tool_call")); got != 1 {
		t.Errorf("len(tool_call events) = %d, want 1 (the intro only): %s", got, summarizeEvents(events))
	}
}

// TestResponsesStream_EncryptedOnly_NilSafe: a stream whose only model
// output is an encrypted reasoning item still produces a done response with
// a non-nil Choices[0].Message carrying the blob — the shape the executor's
// done arm reads (its nil-guard never trips on responses-lane events).
func TestResponsesStream_EncryptedOnly_NilSafe(t *testing.T) {
	for name, output := range map[string]string{
		"encrypted reasoning only": `{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc-only"}`,
		"usage only (no output)":   ``,
	} {
		t.Run(name, func(t *testing.T) {
			var frames []string
			frames = append(frames, createdFrame())
			if output != "" {
				frames = append(frames,
					frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]},"sequence_number":1}`),
					frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc-only"},"sequence_number":2}`),
				)
			}
			frames = append(frames, frame(`{"type":"response.completed","response":{`+respIDFields+`,"status":"completed","output":[`+output+`],`+usagePlain+`},"sequence_number":90}`))
			done := mustDone(t, collectStream(t, responsesStreamServer(t, sseBody(frames...))))

			// The executor's D-3 nil-guard expression, evaluated verbatim.
			guard := done.Response != nil && len(done.Response.Choices) > 0 && done.Response.Choices[0].Message != nil && len(done.Response.Choices[0].Message.ReasoningDetails) > 0
			if done.Response.Usage != (Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7}) {
				t.Errorf("usage = %+v, want the terminal usage", done.Response.Usage)
			}
			if output == "" && guard {
				t.Errorf("a usage-only stream must not carry reasoning details")
			}
			if output != "" && !guard {
				t.Errorf("encrypted-only stream: the D-3 guard must be true, got %+v", done.Response)
			}
			if output != "" && done.FinishReason != "stop" {
				t.Errorf("finish = %q, want stop", done.FinishReason)
			}
		})
	}
}

// TestResponsesStream_EncryptedOnly_CountsAsModelContent pins the facts the
// coordinator's winner gate consumes: the done response's
// ReasoningDetails is non-empty (the codebase counts reasoning details as
// usable model output), and a no-details twin marshals WITHOUT the
// reasoning_details key — so the two streams are distinguishable exactly by
// that entry and nothing else.
func TestResponsesStream_EncryptedOnly_CountsAsModelContent(t *testing.T) {
	encrypted := mustDone(t, collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc-only"},"sequence_number":2}`),
		completedFrame(`{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc-only"}`),
	))))
	plain := mustDone(t, collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		completedFrame(``),
	))))

	if len(encrypted.Response.Choices[0].Message.ReasoningDetails) != 1 {
		t.Fatalf("ReasoningDetails = %+v, want one entry (usableModelOutput counts it as model content)", encrypted.Response.Choices[0].Message.ReasoningDetails)
	}
	encWire, _ := json.Marshal(encrypted.Response)
	plainWire, _ := json.Marshal(plain.Response)
	if !strings.Contains(string(encWire), `"reasoning_details":[{"type":"reasoning.encrypted","id":"rs_1","data":"enc-only"}]`) {
		t.Errorf("encrypted stream wire lacks the entry: %s", encWire)
	}
	if strings.Contains(string(plainWire), "reasoning_details") {
		t.Errorf("no-details twin must not carry a reasoning_details key: %s", plainWire)
	}
	// usagePlain carries the (zero-valued) detail objects, so the
	// presence-based mapping emits them here too — identical on both twins.
	const wantPlain = `{"id":"resp_1","object":"chat.completion","created":1700000000,"model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`
	if string(plainWire) != wantPlain {
		t.Errorf("no-details twin wire mismatch:\n got %s\nwant %s", plainWire, wantPlain)
	}
}

// TestResponsesStream_ReasoningChunk_MaskedBytePin: the payload the
// executor's dedicated reasoning_details chunk is built from — the done
// response's Message.ReasoningDetails — marshals to exactly the ruled entry
// shape. The full done response is compared as a MASKED structure (id and
// created normalized), because those two fields are upstream-volatile.
func TestResponsesStream_ReasoningChunk_MaskedBytePin(t *testing.T) {
	done := mustDone(t, collectStream(t, responsesStreamServer(t, sseBody(toolLoopFrames()...))))
	msg := done.Response.Choices[0].Message

	entryWire, err := json.Marshal(msg.ReasoningDetails)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const wantEntry = `[{"type":"reasoning.encrypted","id":"rs_1","data":"blob-rs-1"}]`
	if string(entryWire) != wantEntry {
		t.Errorf("reasoning_details entry wire = %s, want %s", entryWire, wantEntry)
	}

	masked := *done.Response
	masked.ID = "MASKED"
	masked.Created = 0
	maskedWire, err := json.Marshal(masked)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const wantMasked = `{"id":"MASKED","object":"chat.completion","created":0,"model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"location\":\"Tokyo\"}"}}],"reasoning_content":"I should call the tool","reasoning_details":[{"type":"reasoning.encrypted","id":"rs_1","data":"blob-rs-1"}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`
	if string(maskedWire) != wantMasked {
		t.Errorf("masked done response mismatch:\n got %s\nwant %s", maskedWire, wantMasked)
	}
}

// TestResponsesStream_UsageOnTerminalChunk: usage — and only usage carried
// by the terminal event — rides the done event. No per-delta event carries a
// response or a finish reason.
func TestResponsesStream_UsageOnTerminalChunk(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hi","sequence_number":1}`),
		// A non-terminal lifecycle frame carrying a usage object must NOT
		// surface usage.
		frame(`{"type":"response.in_progress","response":{`+respIDFields+`,"status":"in_progress","output":[],`+usageFull+`},"sequence_number":2}`),
		frame(`{"type":"response.completed","response":{`+respIDFields+`,"status":"completed","output":[],`+usageFull+`},"sequence_number":3}`),
	)))
	for i, ev := range events[:len(events)-1] {
		if ev.Response != nil || ev.FinishReason != "" {
			t.Errorf("event %d (%s) carries Response/FinishReason — usage must ride the terminal chunk only: %+v", i, ev.Type, ev)
		}
	}
	done := mustDone(t, events)
	if done.Response.Usage != (Usage{PromptTokens: 9, CompletionTokens: 4, TotalTokens: 13}) {
		t.Errorf("usage = %+v, want 9/4/13", done.Response.Usage)
	}
	if done.Response.UsageDetails == nil || done.Response.UsageDetails.PromptTokensDetails.CachedTokens != 3 || done.Response.UsageDetails.CompletionTokensDetails.ReasoningTokens != 1 {
		t.Errorf("UsageDetails = %+v, want cached 3 / reasoning 1 (the executor's terminal usage chunk reads these)", done.Response.UsageDetails)
	}
}

// TestResponsesStream_EmitsPerDelta_NoBatch (NFR-11): one StreamEvent per
// upstream delta — never batched or coalesced across data: frames.
func TestResponsesStream_EmitsPerDelta_NoBatch(t *testing.T) {
	deltas := []string{"O", "ne", " t", "wo", "!"}
	frames := []string{createdFrame()}
	for i, d := range deltas {
		frames = append(frames, frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"`+d+`","sequence_number":`+strconv.Itoa(i+1)+`}`))
	}
	frames = append(frames, completedFrame(``))
	events := collectStream(t, responsesStreamServer(t, sseBody(frames...)))

	content := eventsOfType(events, "content")
	if len(content) != len(deltas) {
		t.Fatalf("len(content events) = %d, want %d (one per delta): %s", len(content), len(deltas), summarizeEvents(events))
	}
	for i, d := range deltas {
		if content[i].Content != d {
			t.Errorf("content[%d] = %q, want %q (deltas must not be merged)", i, content[i].Content, d)
		}
	}
	if len(events) != len(deltas)+1 {
		t.Errorf("len(events) = %d, want %d (%d deltas + done)", len(events), len(deltas)+1, len(deltas))
	}
}

// TestResponsesStream_UnknownTypeSkipWarnOnce (AC-SSE-1): unknown event
// types are skipped without disturbing the stream, and logged exactly once
// per stream (the first one), naming the first unknown type.
func TestResponsesStream_UnknownTypeSkipWarnOnce(t *testing.T) {
	var logs bytes.Buffer
	priorOut, priorFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(priorOut)
		log.SetFlags(priorFlags)
	})

	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.web_search_call.searching","item_id":"ws_1","output_index":0,"sequence_number":1}`),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":1,"content_index":0,"delta":"Hi","sequence_number":2}`),
		frame(`{"type":"response.output_text.annotation.added","item_id":"msg_1","output_index":1,"content_index":0,"annotation_index":0,"annotation":{"type":"url_citation","url":"https://x","title":"x","start_index":0,"end_index":1},"sequence_number":3}`),
		frame(`{"type":"response.image_generation_call.partial_image","item_id":"ig_1","output_index":2,"partial_image_index":0,"sequence_number":4}`),
		completedFrame(``),
	)))

	if got := summarizeEvents(events); got != "content(Hi) done(stop)" {
		t.Errorf("unknown types must be skipped: %s", got)
	}
	warns := strings.Count(logs.String(), "unrecognized event type")
	if warns != 1 {
		t.Errorf("WARN count = %d, want exactly 1 (WARN-once per stream):\n%s", warns, logs.String())
	}
	if !strings.Contains(logs.String(), `"response.web_search_call.searching"`) {
		t.Errorf("the WARN must name the first unknown type: %s", logs.String())
	}
}

// TestResponsesStream_NothingRecognizedLoudError (AC-SSE-1, S7): the
// dispatch-trap signature. Bytes arrive, but not one frame carries a known
// type — here chat-completions chunks, which decode cleanly into the event
// struct with an EMPTY type. The stream must fail LOUDLY with the protocol
// mismatch error instead of ending as a quiet empty stream.
//
// The second arm makes THIS test sensitive to a parser keyed on SSE event:
// names: the frames carry Responses-looking event: lines, but the payloads
// are not Responses events. The loud guard counts recognized PAYLOAD types,
// so it must still fire.
func TestResponsesStream_NothingRecognizedLoudError(t *testing.T) {
	ccChunk := func(i int) string {
		return `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"Hi"}}],"unused":` + strconv.Itoa(i) + `}`
	}
	cases := map[string]string{
		"data-only chat-completions chunks": sseBody(
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`,
			ccChunk(1),
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`data: [DONE]`,
		),
		"responses-looking event: names on non-responses payloads": strings.Join([]string{
			"event: response.created",
			ccChunk(2),
			"event: response.output_text.delta",
			ccChunk(3),
			"event: response.completed",
			ccChunk(4),
		}, "\n\n") + "\n\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			events := collectStream(t, responsesStreamServer(t, body))
			if len(events) != 1 || events[0].Type != "error" {
				t.Fatalf("events = %s, want a single error event", summarizeEvents(events))
			}
			msg := events[0].Error.Error()
			if !strings.Contains(msg, "protocol mismatch") || !strings.Contains(msg, "dispatch must key on the JSON type field") {
				t.Errorf("error = %q, want the loud protocol-mismatch message", msg)
			}
		})
	}
}

// TestResponsesStream_DispatchOnJSONTypeNotEventName (N3/N4): dispatch keys
// on the JSON type field ONLY. A frame whose SSE event: name disagrees with
// its payload follows the payload; a frame with the right event: name but a
// different payload type does nothing; and pure data:-only framing works.
func TestResponsesStream_DispatchOnJSONTypeNotEventName(t *testing.T) {
	body := strings.Join([]string{
		// event: says "created", payload says a text delta ⇒ emit the text.
		"event: response.created",
		`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"A","sequence_number":1}`,
		// event: says "text delta", payload says lifecycle ⇒ nothing.
		"event: response.output_text.delta",
		`data: {"type":"response.in_progress","response":{` + respIDFields + `,"status":"in_progress","output":[]},"sequence_number":2}`,
		// No event: line at all.
		`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"B","sequence_number":3}`,
		// Comments and blank keep-alives are ignored.
		": keep-alive",
		`data: {"type":"response.completed","response":{` + respIDFields + `,"status":"completed","output":[],` + usagePlain + `},"sequence_number":4}`,
	}, "\n\n") + "\n\n"

	events := collectStream(t, responsesStreamServer(t, body))
	if got := summarizeEvents(events); got != "content(A) content(B) done(stop)" {
		t.Errorf("dispatch must follow the JSON type, not the event: name — got %s", got)
	}
}

// TestResponsesStream_CancelledIsErrorNotStop (AC-SSE-1 / AR B8): a
// cancelled upstream response is an ERROR event, never done/stop.
func TestResponsesStream_CancelledIsErrorNotStop(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"par","sequence_number":1}`),
		frame(`{"type":"response.cancelled","response":{`+respIDFields+`,"status":"cancelled","error":null,"output":[]},"sequence_number":2}`),
	)))
	if len(eventsOfType(events, "done")) != 0 {
		t.Fatalf("response.cancelled must not produce a done event: %s", summarizeEvents(events))
	}
	last := events[len(events)-1]
	if last.Type != "error" {
		t.Fatalf("last event = %q, want error: %s", last.Type, summarizeEvents(events))
	}
	var providerErr *ProviderError
	if !asProviderError(last.Error, &providerErr) {
		t.Fatalf("error = %v (%T), want *ProviderError", last.Error, last.Error)
	}
	if providerErr.Message == "" {
		t.Errorf("cancelled error must carry a readable message: %+v", providerErr)
	}
}

// TestResponsesStream_CompletedStopsReading: the terminal latch — nothing
// after response.completed is parsed or emitted (no trailing-byte exposure).
func TestResponsesStream_CompletedStopsReading(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.completed","response":{`+respIDFields+`,"status":"completed","output":[],`+usagePlain+`},"sequence_number":1}`),
		`data: this is not json and would be a parse error if read`,
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"late","sequence_number":2}`),
	)))
	if got := summarizeEvents(events); got != "done(stop)" {
		t.Errorf("events after the terminal event leaked: %s", got)
	}
}

// TestResponsesStream_IncompleteIsDoneNotError: response.incomplete is
// semantic success — done with finish_reason length when the response ran
// out of output tokens, keeping the partial content and the usage.
func TestResponsesStream_IncompleteIsDoneNotError(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"trunca","sequence_number":1}`),
		frame(`{"type":"response.incomplete","response":{`+respIDFields+`,"status":"incomplete","error":null,"incomplete_details":{"reason":"max_output_tokens"},"output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"trunca","annotations":[]}]}],`+usagePlain+`},"sequence_number":2}`),
	)))
	if len(eventsOfType(events, "error")) != 0 {
		t.Fatalf("response.incomplete is NOT an error: %s", summarizeEvents(events))
	}
	done := mustDone(t, events)
	if done.FinishReason != "length" {
		t.Errorf("finish = %q, want length (incomplete due to max_output_tokens)", done.FinishReason)
	}
	if done.Response.Choices[0].Message.Content != "trunca" {
		t.Errorf("partial content lost: %v", done.Response.Choices[0].Message.Content)
	}
}

// TestResponsesStream_IncompleteOtherReasonIsStop records the known
// limitation shared with the non-stream path: only max_output_tokens maps to
// length; any other (or missing) incomplete reason is reported as stop.
func TestResponsesStream_IncompleteOtherReasonIsStop(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.incomplete","response":{`+respIDFields+`,"status":"incomplete","error":null,"incomplete_details":{"reason":"content_filter"},"output":[],`+usagePlain+`},"sequence_number":1}`),
	)))
	if done := mustDone(t, events); done.FinishReason != "stop" {
		t.Errorf("finish = %q, want stop (known limitation: only max_output_tokens maps to length)", done.FinishReason)
	}
}

// TestResponsesStream_TruncatedStreamErrors: a stream that ends without a
// terminal event is an error (Responses has no [DONE]; an upstream that
// closes early or sends [DONE] instead of a terminal event failed).
func TestResponsesStream_TruncatedStreamErrors(t *testing.T) {
	cases := map[string]string{
		"eof after deltas": sseBody(
			createdFrame(),
			frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hi","sequence_number":1}`),
		),
		"done marker instead of a terminal event": sseBody(createdFrame(), `data: [DONE]`),
		"empty body": "",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			events := collectStream(t, responsesStreamServer(t, body))
			if len(events) == 0 {
				t.Fatal("no events: a truncated stream must surface an error")
			}
			last := events[len(events)-1]
			if last.Type != "error" || !strings.Contains(last.Error.Error(), "ended without a terminal event") {
				t.Errorf("last event = %+v, want the missing-terminal-event error", last)
			}
			if len(eventsOfType(events, "done")) != 0 {
				t.Errorf("a truncated stream must not emit done: %s", summarizeEvents(events))
			}
		})
	}
}

// TestResponsesStream_MalformedFrameIsAnError mirrors the base parser: a
// data: line that is not JSON yields an error event naming the parse failure.
func TestResponsesStream_MalformedFrameIsAnError(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(createdFrame(), `data: {not json`)))
	if len(events) == 0 || events[0].Type != "error" || !strings.Contains(events[0].Error.Error(), "failed to parse responses event") {
		t.Fatalf("events = %s, want a parse error event", summarizeEvents(events))
	}
}

// TestResponsesStream_RefusalDelta (the refusal edge): refusal deltas are
// verified published events (response.refusal.delta / .done). They stream as
// content — the CC delta vocabulary has no refusal channel and dropping the
// text would hand the client an empty answer — and they count as
// recognized, so a refusal stream no longer trips the mismatch guard. The
// .done event carries the full text and is suppressed like output_text.done.
func TestResponsesStream_RefusalDelta(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]},"sequence_number":1}`),
		frame(`{"type":"response.content_part.added","item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"refusal","refusal":""},"sequence_number":2}`),
		frame(`{"type":"response.refusal.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"I cannot ","sequence_number":3}`),
		frame(`{"type":"response.refusal.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"help with that.","sequence_number":4}`),
		frame(`{"type":"response.refusal.done","item_id":"msg_1","output_index":0,"content_index":0,"refusal":"I cannot help with that.","sequence_number":5}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"refusal","refusal":"I cannot help with that."}]},"sequence_number":6}`),
		frame(`{"type":"response.completed","response":{`+respIDFields+`,"status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"refusal","refusal":"I cannot help with that."}]}],`+usagePlain+`},"sequence_number":7}`),
	)))
	if got := summarizeEvents(eventsOfType(events, "content")); got != "content(I cannot ) content(help with that.)" {
		t.Errorf("refusal deltas must stream as content exactly once: %s", got)
	}
	done := mustDone(t, events)
	if done.Response.Choices[0].Message.Content != "I cannot help with that." {
		t.Errorf("assembled content = %v", done.Response.Choices[0].Message.Content)
	}
}

// TestResponsesStream_RefusalOnlyIsNotAMismatch: a refusal-ONLY stream (no
// text, no reasoning, no tool events) completes normally instead of tripping
// the loud protocol-mismatch guard.
func TestResponsesStream_RefusalOnlyIsNotAMismatch(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		frame(`{"type":"response.refusal.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"No.","sequence_number":1}`),
		frame(`{"type":"response.refusal.done","item_id":"msg_1","output_index":0,"content_index":0,"refusal":"No.","sequence_number":2}`),
		frame(`{"type":"response.completed","response":{`+respIDFields+`,"status":"completed","output":[],"usage":null},"sequence_number":3}`),
	)))
	if len(eventsOfType(events, "error")) != 0 {
		t.Fatalf("a refusal-only stream must not be a protocol mismatch: %s", summarizeEvents(events))
	}
	done := mustDone(t, events)
	if done.Response.Choices[0].Message.Content != "No." || done.FinishReason != "stop" {
		t.Errorf("done = %+v / %q", done.Response.Choices[0].Message, done.FinishReason)
	}
}

// TestResponsesStream_EmptyDeltasAreNotEmitted mirrors openai.go's
// processStream, which drops empty content deltas: an empty delta frame
// produces no event (the executor's content arm would otherwise render an
// empty content chunk).
func TestResponsesStream_EmptyDeltasAreNotEmitted(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"","sequence_number":1}`),
		frame(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":1,"summary_index":0,"delta":"","sequence_number":2}`),
		frame(`{"type":"response.refusal.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"","sequence_number":3}`),
		completedFrame(``),
	)))
	if got := summarizeEvents(events); got != "done(stop)" {
		t.Errorf("empty deltas must not emit events: %s", got)
	}
}

// TestResponsesStream_ThinkingFirstRoleOnce (GAP-1, provider half): on a
// reasoning-first stream the FIRST event the executor sees is a thinking
// event, so its thinking arm — not the content arm — owns the initial role
// line. The provider itself never emits a role: across the whole stream the
// only role is the single Message.Role of the assembled done response.
func TestResponsesStream_ThinkingFirstRoleOnce(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(toolLoopFrames()...)))
	if events[0].Type != "thinking" || events[0].ReasoningContent == "" {
		t.Fatalf("first event = %s, want a thinking event (the executor's thinking arm fires first)", summarizeEvents(events[:1]))
	}
	assertSingleRole(t, events)
}

// TestResponsesStream_ToolFirstRoleOnce (GAP-1, provider half): on a
// tool-first stream the first event is a tool_call whose first delta already
// carries the call id and name, so the executor's tool arm can emit the
// initial role line and a well-formed tool_calls chunk from that one event.
func TestResponsesStream_ToolFirstRoleOnce(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","status":"in_progress","call_id":"call_1","name":"get_weather","arguments":""},"sequence_number":1}`),
		frame(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{}","sequence_number":2}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_1","name":"get_weather","arguments":"{}"},"sequence_number":3}`),
		completedFrame(`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{}"}`),
	)))
	if events[0].Type != "tool_call" {
		t.Fatalf("first event = %s, want a tool_call event (the executor's tool arm fires first)", summarizeEvents(events[:1]))
	}
	first := events[0].ToolCalls[0]
	if first.Index != 0 || first.ID != "call_1" || first.Type != "function" || first.Function.Name != "get_weather" {
		t.Errorf("first tool_call delta = %+v, want index 0 + id + type + name on the first delta", first)
	}
	if len(eventsOfType(events, "tool_call")) != 2 {
		t.Errorf("the intro must be emitted exactly once (no duplicate late-name delta): %s", summarizeEvents(events))
	}
	assertSingleRole(t, events)
}

// assertSingleRole checks that no event carries a role carrier and that the
// done message carries the assistant role exactly once.
func assertSingleRole(t *testing.T, events []StreamEvent) {
	t.Helper()
	roles := 0
	for _, ev := range events {
		if ev.Type == "done" {
			continue
		}
		wire, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		if strings.Contains(string(wire), `"role"`) {
			t.Errorf("event %q carries a role — the provider must never emit one: %s", ev.Type, wire)
		}
	}
	done := mustDone(t, events)
	if msg := done.Response.Choices[0].Message; msg.Role == "assistant" {
		roles++
	}
	if roles != 1 {
		t.Errorf("role occurrences = %d, want exactly 1 (the assembled assistant message)", roles)
	}
}

// asProviderError reports whether err is (or wraps) a *ProviderError and
// stores it — the recovery contract the executor relies on.
func asProviderError(err error, target **ProviderError) bool {
	return errors.As(err, target)
}

// TestResponsesStream_IndexBindsByOutputIndexWhenItemIDIsMissing:
// FunctionToolCall.id is optional in the published schema. When an upstream
// omits it on output_item.added but sends item_id on the argument deltas,
// both must bind to the SAME call (the output_index is the secondary key) —
// not split across two positional indices.
func TestResponsesStream_IndexBindsByOutputIndexWhenItemIDIsMissing(t *testing.T) {
	events := collectStream(t, responsesStreamServer(t, sseBody(
		createdFrame(),
		frame(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"fn","arguments":""},"sequence_number":1}`),
		frame(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"a\":1}","sequence_number":2}`),
		frame(`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"fn","arguments":"{\"a\":1}"},"sequence_number":3}`),
		completedFrame(`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"fn","arguments":"{\"a\":1}"}`),
	)))
	toolEvents := eventsOfType(events, "tool_call")
	if len(toolEvents) != 2 {
		t.Fatalf("len(tool_call events) = %d, want 2 (intro + ONE args delta on the same index): %s", len(toolEvents), summarizeEvents(events))
	}
	for i, ev := range toolEvents {
		if ev.ToolCalls[0].Index != 0 {
			t.Errorf("tool_call[%d] index = %d, want 0 (one call, one index)", i, ev.ToolCalls[0].Index)
		}
	}
	done := mustDone(t, events)
	calls := done.Response.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Function.Arguments != `{"a":1}` {
		t.Errorf("assembled calls = %+v, want one complete call", calls)
	}
}
