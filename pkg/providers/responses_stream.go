package providers

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
)

// =============================================================================
// Responses SSE → StreamEvent (D3 / D-10)
//
// Framing: the Responses API streams pure `data:` frames — there is no
// [DONE] marker and the stream ends on response.completed /
// response.incomplete / a failure event. This parser mirrors the structure
// of openai.go:processStream (10MB line cap, empty lines skipped, only
// `data:` lines read) but DISPATCHES ON THE JSON "type" FIELD ONLY. SSE
// `event:` lines are deliberately never consulted: a parser keyed on event
// names goes silently blind on data-only framing, and the resulting
// zero-event EOF is indistinguishable from truncation — so the post-loop
// guard below makes "nothing recognized" a loud error.
//
// Event names, field names and the refusal events are the published ones
// (developers.openai.com/api/reference/resources/responses/streaming-events
// and the OpenAI OpenAPI description, spec version 2.3.0, consulted
// 2026-12-09). response.cancelled is handled by plan ruling (AR B8): the
// published streaming-event union does not list it (it is a webhook event
// and a status value), so the row is defensive.
//
// The provider NEVER emits a role chunk: the executor owns the
// chat-completions role line (Stage B, GAP-1).
// =============================================================================

// Responses stream event types this adapter recognizes. Everything else is
// skipped with a one-time WARN and counted as unrecognized.
const (
	evResponseCreated               = "response.created"
	evResponseInProgress            = "response.in_progress"
	evResponseQueued                = "response.queued"
	evResponseOutputItemAdded       = "response.output_item.added"
	evResponseContentPartAdded      = "response.content_part.added"
	evResponseContentPartDone       = "response.content_part.done"
	evResponseOutputTextDelta       = "response.output_text.delta"
	evResponseOutputTextDone        = "response.output_text.done"
	evResponseRefusalDelta          = "response.refusal.delta"
	evResponseRefusalDone           = "response.refusal.done"
	evResponseSummaryPartAdded      = "response.reasoning_summary_part.added"
	evResponseSummaryPartDone       = "response.reasoning_summary_part.done"
	evResponseSummaryTextDelta      = "response.reasoning_summary_text.delta"
	evResponseSummaryTextDone       = "response.reasoning_summary_text.done"
	evResponseReasoningTextDelta    = "response.reasoning_text.delta"
	evResponseReasoningTextDone     = "response.reasoning_text.done"
	evResponseFunctionCallArgsDelta = "response.function_call_arguments.delta"
	evResponseFunctionCallArgsDone  = "response.function_call_arguments.done"
	evResponseOutputItemDone        = "response.output_item.done"
	evResponseCompleted             = "response.completed"
	evResponseIncomplete            = "response.incomplete"
	evResponseFailed                = "response.failed"
	evResponseCancelled             = "response.cancelled"
	evError                         = "error"
)

// responsesStreamEvent is the decode of ONE data: frame. The published event
// family is discriminated by "type"; this struct carries the union of the
// fields the handled events use. Unknown fields are ignored.
type responsesStreamEvent struct {
	Type        string                `json:"type"`
	Delta       string                `json:"delta"`
	ItemID      string                `json:"item_id"`
	OutputIndex *int                  `json:"output_index"`
	Text        string                `json:"text"`
	Refusal     string                `json:"refusal"`
	Arguments   string                `json:"arguments"`
	Item        *responsesOutputItem  `json:"item"`
	Response    *responsesResponse    `json:"response"`
	Code        any                   `json:"code"`
	Message     string                `json:"message"`
	Param       any                   `json:"param"`
	Error       *responsesErrorObject `json:"error"`
}

// responsesToolCallState tracks one function call across its events. The
// Responses wire keys a call by item_id (fc_...) and identifies it to the
// client by call_id; the chat-completions wire keys deltas by a positional
// index. Indices are assigned monotonically on first sight of an item_id.
type responsesToolCallState struct {
	itemID string
	callID string
	name   string

	// nameSent is true once a delta carrying the call id and/or name was
	// emitted; the output_item.done defensive row fires only when it is
	// still false (a name that was never streamed).
	nameSent bool

	args     strings.Builder
	doneArgs string
}

// responsesStreamState is the per-stream accumulator. All fields are
// confined to the goroutine that runs processStream.
type responsesStreamState struct {
	provider *ResponsesProvider

	content          strings.Builder
	summary          strings.Builder
	reasoningDetails []ReasoningDetailEntry

	// toolIndexByItem keys a call by item_id; toolIndexByOutput keys it by
	// output_index (the fallback when an upstream omits the item id).
	toolIndexByItem   map[string]int
	toolIndexByOutput map[int]int
	tools             map[int]*responsesToolCallState
	nextToolIndex     int

	// summarySeen flips on the first reasoning_summary_text.delta: from
	// then on reasoning_text.delta is ignored (summary-deltas-wins), so a
	// model that emits both channels yields ONE thinking channel.
	summarySeen bool

	id      string
	model   string
	created int64

	dataLines     int
	recognized    int
	unknownWarned bool
}

// toolIndex resolves the positional index of a function call, assigning the
// next monotonic index on first sight (the defensive row for an arguments
// delta whose item was never announced by output_item.added).
//
// The primary key is the item_id carried by the item and by its argument
// deltas. The output_index — present on both event families and stable for
// an item — is the secondary key: FunctionToolCall.id is OPTIONAL in the
// published schema, and without the fallback an upstream that omits it on
// output_item.added would bind the call's deltas to a different index.
func (s *responsesStreamState) toolIndex(itemID string, outputIndex *int) int {
	if itemID != "" {
		if idx, ok := s.toolIndexByItem[itemID]; ok {
			return idx
		}
	}
	if outputIndex != nil {
		if idx, ok := s.toolIndexByOutput[*outputIndex]; ok {
			if itemID != "" {
				s.toolIndexByItem[itemID] = idx
			}
			return idx
		}
	}
	idx := s.nextToolIndex
	s.nextToolIndex++
	if itemID != "" {
		s.toolIndexByItem[itemID] = idx
	}
	if outputIndex != nil {
		s.toolIndexByOutput[*outputIndex] = idx
	}
	s.tools[idx] = &responsesToolCallState{itemID: itemID}
	return idx
}

// toolCallEvent emits one tool_call delta carrying a single call.
func toolCallEvent(call ToolCall) StreamEvent {
	return StreamEvent{Type: "tool_call", ToolCalls: []ToolCall{call}}
}

// emitToolCallIntro emits the FIRST delta of a call — id and name ride it,
// as the chat-completions accumulator expects.
func (s *responsesStreamState) emitToolCallIntro(eventCh chan<- StreamEvent, state *responsesToolCallState, idx int) {
	call := ToolCall{Index: idx, Type: "function", Function: ToolCallFunction{Arguments: ""}}
	call.ID = state.callID
	call.Function.Name = state.name
	if call.ID == "" && call.Function.Name == "" {
		return // nothing to announce yet; output_item.done supplies it late
	}
	eventCh <- toolCallEvent(call)
	if call.Function.Name != "" {
		state.nameSent = true
	}
}

// captureResponseIdentity records the response identity carried by the
// lifecycle events, so the done response has id / model / created even if
// the terminal event omits them.
func (s *responsesStreamState) captureResponseIdentity(resp *responsesResponse) {
	if resp == nil {
		return
	}
	if resp.ID != "" {
		s.id = resp.ID
	}
	if resp.Model != "" {
		s.model = resp.Model
	}
	if resp.CreatedAt != 0 {
		s.created = resp.CreatedAt
	}
}

// assembleToolCalls returns the accumulated calls sorted by positional
// index. Arguments are the verbatim delta concatenation the client saw;
// the done event's full arguments string is the fallback for an upstream
// that skipped the deltas.
func (s *responsesStreamState) assembleToolCalls() []ToolCall {
	calls := make([]ToolCall, 0, len(s.tools))
	for idx := 0; idx < s.nextToolIndex; idx++ {
		state := s.tools[idx]
		if state == nil {
			continue
		}
		if state.callID == "" && state.name == "" && state.args.Len() == 0 && state.doneArgs == "" {
			continue
		}
		args := state.args.String()
		if args == "" {
			args = state.doneArgs
		}
		calls = append(calls, ToolCall{
			ID:   state.callID,
			Type: "function",
			Function: ToolCallFunction{
				Name:      state.name,
				Arguments: args,
			},
		})
	}
	return calls
}

// emitDone assembles and emits the terminal done event. Usage rides THIS
// event only (never a per-delta event), together with the typed breakdowns
// for the executor's terminal usage chunk.
func (s *responsesStreamState) emitDone(eventCh chan<- StreamEvent, resp *responsesResponse, eventIsIncomplete bool) {
	s.captureResponseIdentity(resp)
	var (
		usage        Usage
		details      *UsageDetails
		incomplete   *responsesIncompleteDetails
		hasCallInOut bool
	)
	if resp != nil {
		usage = resp.Usage.toUsage()
		details = resp.Usage.toDetails()
		incomplete = resp.IncompleteDetails
		hasCallInOut = responsesHasFunctionCall(resp.Output)
	}

	msg := &ChatMessage{
		Role:             "assistant",
		Content:          s.content.String(),
		ReasoningContent: s.summary.String(),
		ReasoningDetails: s.reasoningDetails,
		ToolCalls:        s.assembleToolCalls(),
	}
	msg.ToolCalls = s.provider.repairResponsesToolCalls(msg.ToolCalls)

	finish := responsesFinishReason(statusOf(resp), eventIsIncomplete, incomplete, hasCallInOut || len(msg.ToolCalls) > 0)

	eventCh <- StreamEvent{
		Type:         "done",
		Response:     &ChatCompletionResponse{ID: s.id, Object: "chat.completion", Created: s.created, Model: s.model, Choices: []Choice{{Index: 0, Message: msg, FinishReason: finish}}, Usage: usage, UsageDetails: details},
		FinishReason: finish,
	}
}

// statusOf is a nil-safe accessor for the embedded response status.
func statusOf(resp *responsesResponse) string {
	if resp == nil {
		return ""
	}
	return resp.Status
}

// emitError emits the terminal error event. StreamEvent.Error IS the typed
// *ProviderError (not a wrapped string): the executor recovers it with a
// direct type assertion or errors.As, and its StatusCode / Message /
// ErrorType / ErrorCode reach the failure classifiers intact.
//
// Error sources, in priority order: response.error (response.failed /
// response.cancelled), a nested error object, then the flat code / message
// of an error event. The upstream message stays in Message, with the raw
// event JSON as the fallback, so message-carried classification keeps
// working. In-stream status is event-implied: 502 unless a published
// code/type pairing maps it (see responsesErrorStatusByCode).
func (s *responsesStreamState) emitError(eventCh chan<- StreamEvent, ev *responsesStreamEvent, raw []byte) {
	var errObj *responsesErrorObject
	switch {
	case ev.Response != nil && ev.Response.Error != nil:
		errObj = ev.Response.Error
	case ev.Error != nil:
		errObj = ev.Error
	case ev.Code != nil || ev.Message != "":
		errObj = &responsesErrorObject{Code: ev.Code, Message: ev.Message, Param: ev.Param}
	}
	providerErr := responsesErrorFromObject(s.provider.Name(), errObj, raw)
	if ev.Type == evResponseCancelled && (errObj == nil || errObj.Message == "") {
		// A cancelled upstream response is a failure, never a completion:
		// say so in words instead of echoing the event JSON alone.
		providerErr.Message = "upstream cancelled the response"
		if detail := strings.TrimSpace(string(raw)); detail != "" {
			providerErr.Message += ": " + detail
		}
	}
	eventCh <- StreamEvent{Type: "error", Error: providerErr}
}

// handle dispatches ONE decoded event. It returns true when the event was
// terminal (the caller must stop reading).
func (s *responsesStreamState) handle(eventCh chan<- StreamEvent, ev *responsesStreamEvent, raw []byte) bool {
	switch ev.Type {
	case evResponseCreated, evResponseInProgress, evResponseQueued:
		s.recognized++
		s.captureResponseIdentity(ev.Response)
		return false

	case evResponseOutputTextDelta:
		s.recognized++
		if ev.Delta != "" {
			s.content.WriteString(ev.Delta)
			eventCh <- StreamEvent{Type: "content", Content: ev.Delta}
		}
		return false

	case evResponseRefusalDelta:
		// Refusal text is streamed as content: the chat-completions delta
		// vocabulary has no refusal channel, and dropping it would hand the
		// client an empty answer.
		s.recognized++
		if ev.Delta != "" {
			s.content.WriteString(ev.Delta)
			eventCh <- StreamEvent{Type: "content", Content: ev.Delta}
		}
		return false

	case evResponseSummaryTextDelta:
		s.recognized++
		s.summarySeen = true
		if ev.Delta != "" {
			s.summary.WriteString(ev.Delta)
			eventCh <- StreamEvent{Type: "thinking", ReasoningContent: ev.Delta}
		}
		return false

	case evResponseReasoningTextDelta:
		s.recognized++
		if s.summarySeen {
			return false // summary-deltas-wins: one thinking channel
		}
		if ev.Delta != "" {
			s.summary.WriteString(ev.Delta)
			eventCh <- StreamEvent{Type: "thinking", ReasoningContent: ev.Delta}
		}
		return false

	case evResponseOutputItemAdded:
		s.recognized++
		if ev.Item != nil && ev.Item.Type == "function_call" {
			idx := s.toolIndex(ev.Item.ID, ev.OutputIndex)
			state := s.tools[idx]
			if state.itemID == "" {
				state.itemID = ev.Item.ID
			}
			if ev.Item.CallID != "" {
				state.callID = ev.Item.CallID
			}
			if ev.Item.Name != "" {
				state.name = ev.Item.Name
			}
			s.emitToolCallIntro(eventCh, state, idx)
		}
		// message and reasoning items carry nothing to emit here (text
		// flows through the deltas; the encrypted blob is captured on done)
		return false

	case evResponseFunctionCallArgsDelta:
		s.recognized++
		idx := s.toolIndex(ev.ItemID, ev.OutputIndex)
		state := s.tools[idx]
		if ev.Delta != "" {
			state.args.WriteString(ev.Delta)
			eventCh <- toolCallEvent(ToolCall{Index: idx, Function: ToolCallFunction{Arguments: ev.Delta}})
		}
		return false

	case evResponseFunctionCallArgsDone:
		s.recognized++
		// No emission — the deltas already carried the arguments to the
		// client. The full string is kept as the assembly fallback only.
		if state := s.tools[s.toolIndex(ev.ItemID, ev.OutputIndex)]; ev.Arguments != "" {
			state.doneArgs = ev.Arguments
		}
		return false

	case evResponseOutputItemDone:
		s.recognized++
		if ev.Item == nil {
			return false
		}
		switch ev.Item.Type {
		case "function_call":
			// Assembly source: the done item is authoritative for the call
			// identity. Defensive row (AR S9): a call whose id/name was
			// never streamed gets a late delta so the client can bind the
			// arguments it already received.
			idx := s.toolIndex(ev.Item.ID, ev.OutputIndex)
			state := s.tools[idx]
			if state.itemID == "" {
				state.itemID = ev.Item.ID
			}
			if ev.Item.CallID != "" {
				state.callID = ev.Item.CallID
			}
			if ev.Item.Name != "" {
				state.name = ev.Item.Name
			}
			if ev.Item.Arguments != "" {
				state.doneArgs = ev.Item.Arguments
			}
			if !state.nameSent {
				s.emitToolCallIntro(eventCh, state, idx)
			}
		case "reasoning":
			// The encrypted blob is captured here — never emitted as
			// thinking text (opaque bytes on the reasoning_content channel
			// would corrupt it) and never re-emitted as a summary.
			if ev.Item.EncryptedContent != "" {
				s.reasoningDetails = append(s.reasoningDetails, ReasoningDetailEntry{
					Type: ReasoningEncryptedType,
					ID:   ev.Item.ID,
					Data: ev.Item.EncryptedContent,
				})
			}
		}
		// message items: ignore (text flowed through the deltas)
		return false

	case evResponseCompleted:
		s.recognized++
		s.emitDone(eventCh, ev.Response, false)
		return true

	case evResponseIncomplete:
		// Semantic success, not an error: finish_reason length when the
		// response ran out of output tokens.
		s.recognized++
		s.emitDone(eventCh, ev.Response, true)
		return true

	case evResponseFailed, evResponseCancelled:
		s.recognized++
		s.emitError(eventCh, ev, raw)
		return true

	case evError:
		s.recognized++
		s.emitError(eventCh, ev, raw)
		return true

	// Suppress rows: these carry the FULL accumulated text; emitting them
	// would double the client's output.
	case evResponseOutputTextDone, evResponseRefusalDone, evResponseSummaryTextDone, evResponseReasoningTextDone:
		s.recognized++
		return false

	// Ignore rows: known lifecycle events with nothing to emit.
	case evResponseContentPartAdded, evResponseContentPartDone, evResponseSummaryPartAdded, evResponseSummaryPartDone:
		s.recognized++
		return false

	default:
		// Unknown type: forward-skip and WARN once per stream. It counts as
		// data but NOT as recognized, so an all-unknown stream trips the
		// loud post-loop guard instead of ending as a silent no-op.
		if !s.unknownWarned {
			s.unknownWarned = true
			log.Printf("[WARN] responses stream: unrecognized event type %q (skipped; later unknown types in this stream are not logged)", ev.Type)
		}
		return false
	}
}

// processStream reads a Responses SSE body and emits normalized events.
func (r *ResponsesProvider) processStream(reader io.Reader, eventCh chan<- StreamEvent) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024) // 10MB max (openai.go:processStream mirror)

	s := &responsesStreamState{
		provider:          r,
		toolIndexByItem:   make(map[string]int),
		toolIndexByOutput: make(map[int]int),
		tools:             make(map[int]*responsesToolCallState),
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		// Only data: lines are read. event: lines, comments and any other
		// SSE field are skipped — dispatch below keys on the JSON type.
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if strings.HasPrefix(data, "[DONE]") {
			// Not part of this protocol. If an upstream ends the stream
			// this way instead of a terminal event, the post-loop guard
			// reports the missing terminal event.
			break
		}

		s.dataLines++

		var ev responsesStreamEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			eventCh <- StreamEvent{Type: "error", Error: fmt.Errorf("failed to parse responses event: %w", err)}
			continue
		}
		if s.handle(eventCh, &ev, []byte(data)) {
			return // terminal latch: never read past the terminal event
		}
	}

	if err := scanner.Err(); err != nil {
		eventCh <- StreamEvent{Type: "error", Error: err}
		return
	}

	// LOUD guard for the dispatch trap: bytes arrived, but not one frame
	// carried a type this adapter knows. That is a protocol mismatch, not
	// a truncation, and it must never pass as a quiet empty stream.
	if s.dataLines > 0 && s.recognized == 0 {
		eventCh <- StreamEvent{
			Type:  "error",
			Error: fmt.Errorf("responses stream protocol mismatch: %d data frame(s) received and none recognized (dispatch must key on the JSON type field)", s.dataLines),
		}
		return
	}

	eventCh <- StreamEvent{
		Type:  "error",
		Error: fmt.Errorf("responses stream ended without a terminal event (recognized %d of %d data frame(s))", s.recognized, s.dataLines),
	}
}
