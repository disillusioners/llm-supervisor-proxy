package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/bufferstore"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/toolrepair"
)

// =============================================================================
// ResponsesProvider — the OpenAI /v1/responses UPSTREAM wire adapter.
//
// It speaks the Responses API to the upstream while presenting the ordinary
// Provider interface (chat-completions in, chat-completions out) to the
// race executor: request translation, non-stream assembly, SSE translation,
// error translation and usage translation all live in this package, so the
// coordinator, the stream buffer and the client relay stay protocol-agnostic
// (design decision D-2, commission wi-ac82df5d).
//
// The provider EMBEDS the flavoured *OpenAIProvider that NewProvider builds
// for the provider type, so identity, base URL, HTTP client, header stamping
// (including the OpenCode session/User-Agent attribution) and the HTTP error
// decode stay single-sourced in the base (D-2 / B1).
//
// Wire reference: the published OpenAI API reference and its machine-readable
// OpenAPI description (github.com/openai/openai-openapi, spec version 2.3.0,
// consulted 2026-12-09) — schemas CreateResponse, Response, ResponseUsage,
// ResponseError, ReasoningItem, FunctionToolCall, FunctionCallOutput, the
// Response*Event family — and the streaming-events reference at
// developers.openai.com/api/reference/resources/responses/streaming-events.
// =============================================================================

const (
	// APITypeResponses is the api_type token that selects this wire. It is
	// the same literal pkg/models persists as models.APITypeResponses; it is
	// mirrored here (not imported) to keep pkg/providers self-contained.
	APITypeResponses = "responses"

	// ReasoningEncryptedType is the reasoning_details entry type that
	// carries an opaque encrypted reasoning blob in
	// ReasoningDetailEntry.Data. The Responses wire adapter emits such
	// entries on responses and replays them on requests; the executor
	// keys its non-responses strip (E8) on the same type.
	ReasoningEncryptedType = "reasoning.encrypted"

	// responsesPath is appended to the credential base URL exactly as
	// openai.go appends /chat/completions (baseURL conventionally ends in
	// /v1; the path is composed in-provider, never by the caller).
	responsesPath = "/responses"

	// responseStatusIncomplete / Failed are the Response.status values
	// this adapter acts on (a non-stream body or terminal event can be
	// incomplete or failed; "completed" needs no branch).
	responseStatusIncomplete = "incomplete"
	responseStatusFailed     = "failed"

	// incompleteReasonMaxOutputTokens is the incomplete_details.reason that
	// maps to the chat-completions finish_reason "length".
	incompleteReasonMaxOutputTokens = "max_output_tokens"

	// responsesIncludeEncryptedReasoning is sent UNCONDITIONALLY: without
	// it the upstream never returns encrypted reasoning items, and
	// stateless (store:false) multi-turn continuity would be dead from the
	// first turn.
	responsesIncludeEncryptedReasoning = "reasoning.encrypted_content"

	// responsesMaxBodyBytes bounds a non-stream response body read (10MB,
	// the same cap openai.go:handleError puts on an error body).
	responsesMaxBodyBytes = 10 * 1024 * 1024
)

// ResponsesProvider implements Provider over the OpenAI Responses API.
type ResponsesProvider struct {
	*OpenAIProvider

	// providerType is the provider identity NewProvider was called with
	// (for example "opencode-go"); Name returns it verbatim.
	providerType string
}

// compile-time proof that the adapter is a Provider.
var _ Provider = (*ResponsesProvider)(nil)

// Name returns the real provider type ("opencode-go", "zhipu", ...), not
// the base's generic "openai".
func (r *ResponsesProvider) Name() string { return r.providerType }

// =============================================================================
// Capability widening (B2)
//
// The proxy attaches debug/repair/attribution state to providers through
// kind-checked methods on *OpenAIProvider. An embedding type does not
// satisfy a concrete *OpenAIProvider type assertion, so the call sites
// assert capability interfaces instead (SessionAttributionSetter,
// DebugContextSetter, RepairerSetter — see capabilities.go). The explicit
// delegations below keep that
// contract visible even though method promotion would already provide it.
// =============================================================================

// SetSessionAttribution delegates to the embedded base's kind-checked
// method: a no-op unless the base is an OpenCode-flavoured provider.
func (r *ResponsesProvider) SetSessionAttribution(a SessionAttribution) {
	r.OpenAIProvider.SetSessionAttribution(a)
}

// SetDebugContext delegates to the embedded base.
func (r *ResponsesProvider) SetDebugContext(bufferStore *bufferstore.BufferStore, requestID string) {
	r.OpenAIProvider.SetDebugContext(bufferStore, requestID)
}

// SetRepairer delegates to the embedded base.
func (r *ResponsesProvider) SetRepairer(repairer *toolrepair.Repairer, callback toolrepair.RepairEventCallback) {
	r.OpenAIProvider.SetRepairer(repairer, callback)
}

// attachOpenCodeAttribution delegates the OpenCode flavour dispatch to the
// embedded base, whose private factory-set flags decide what is stamped.
func (r *ResponsesProvider) attachOpenCodeAttribution(conversationKey, modelID, credentialID string) {
	r.OpenAIProvider.attachOpenCodeAttribution(conversationKey, modelID, credentialID)
}

// =============================================================================
// Request translation (D2) — an EXPLICIT ALLOWLIST builder
// =============================================================================

// responsesRequest is the outbound Responses request body. buildResponsesRequest
// is its only producer: every key below is a deliberate translation of a
// typed chat-completions field. Unknown client keys are never forwarded and
// store / previous_response_id are never taken from the client — this struct
// is the single statelessness enforcement point. Field order is wire order.
type responsesRequest struct {
	Model           string              `json:"model"`
	Input           []any               `json:"input"`
	Instructions    string              `json:"instructions,omitempty"`
	MaxOutputTokens *int                `json:"max_output_tokens,omitempty"`
	Metadata        map[string]any      `json:"metadata,omitempty"`
	Reasoning       *responsesReasoning `json:"reasoning,omitempty"`
	Include         []string            `json:"include,omitempty"`
	Store           bool                `json:"store"`
	Stream          bool                `json:"stream"`
	Temperature     *float64            `json:"temperature,omitempty"`
	TopP            *float64            `json:"top_p,omitempty"`
	ToolChoice      any                 `json:"tool_choice,omitempty"`
	Tools           []responsesTool     `json:"tools,omitempty"`
	User            string              `json:"user,omitempty"`
}

// responsesReasoning carries the reasoning controls (reasoning_effort →
// reasoning.effort).
type responsesReasoning struct {
	Effort string `json:"effort"`
}

// responsesInputMessage is a message input item. Content is either a string
// or an array of typed content parts.
type responsesInputMessage struct {
	Type    string `json:"type"` // "message"
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// responsesInputContent is a user/system/developer content part:
// input_text or input_image (image_url is a STRING on this wire — the
// chat-completions {url, detail} object is not forwarded).
type responsesInputContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

// responsesOutputContent is an assistant content part (output_text).
type responsesOutputContent struct {
	Type string `json:"type"` // "output_text"
	Text string `json:"text"`
}

// responsesReasoningItem replays an encrypted reasoning item. summary is
// REQUIRED on a reasoning input item by the published schema, so an empty
// array is always sent.
type responsesReasoningItem struct {
	Type             string `json:"type"` // "reasoning"
	ID               string `json:"id,omitempty"`
	EncryptedContent string `json:"encrypted_content,omitempty"`
	Summary          []any  `json:"summary"`
}

// responsesFunctionCall replays an assistant tool call. call_id is the id
// the client echoes on the matching tool message.
type responsesFunctionCall struct {
	Type      string `json:"type"` // "function_call"
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// responsesFunctionCallOutput replays a tool-role message.
type responsesFunctionCallOutput struct {
	Type   string `json:"type"` // "function_call_output"
	CallID string `json:"call_id"`
	Output any    `json:"output"`
}

// responsesTool is a flattened function tool: the chat-completions
// {type, function:{name, description, parameters, strict}} nesting is
// lifted to the top level and strict is carried (R2).
type responsesTool struct {
	Type        string         `json:"type"` // "function"
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	Strict      *bool          `json:"strict,omitempty"`
}

// responsesToolChoiceFunction is the named-function tool choice
// ({type:"function", name}).
type responsesToolChoiceFunction struct {
	Type string `json:"type"` // "function"
	Name string `json:"name"`
}

// buildResponsesRequest translates a typed chat-completions request into the
// Responses request body (D2 table, binding):
//
//	leading role:"system" messages      → instructions (joined "\n\n", in order)
//	non-leading system / developer      → message input items, in position
//	text content                         → string, or input_text parts
//	image_url part                       → {type:"input_image", image_url:<string>}
//	assistant text                       → message item with output_text parts
//	assistant reasoning.encrypted        → reasoning item BEFORE the assistant
//	                                       and function_call items it precedes
//	assistant tool_calls[]               → one function_call item each
//	role:"tool"                          → function_call_output
//	tools[]                              → flattened function tools, strict carried
//	tool_choice                          → "auto" | "none" | "required" | {function,name}
//	max_tokens                           → max_output_tokens
//	reasoning_effort                     → reasoning.effort
//	temperature / top_p / metadata / user → same keys
//
// Always: store:false and include:["reasoning.encrypted_content"]. Never:
// previous_response_id, and the chat-completions-only parameters n, logprobs,
// stream_options, stop, presence_penalty, frequency_penalty, logit_bias and
// seed are not Responses parameters and are dropped. Full history rides in
// input on every turn.
func buildResponsesRequest(req *ChatCompletionRequest) *responsesRequest {
	out := &responsesRequest{
		Model: req.Model,
		// Input is always emitted, as an empty array at minimum. Upstream
		// rejects a request with no input in practice, and a nil slice
		// marshals to the invalid "input":null (neither a string nor an array
		// on this wire) — so an initialized empty slice marshals to the
		// minimal well-typed value "input":[] for a request whose messages all
		// fold into instructions (system-only) or that carries no messages.
		// Empty-array ACCEPTANCE is not documented in the published API
		// reference (the OpenAPI schema sets it only as a requestBody-level
		// requirement, not a per-field one) and is not yet confirmed against a
		// real upstream (Leg B, P3 — pending); [] is the minimal well-typed
		// value and null is never valid on this wire. Every message that maps
		// to an item still appends, so non-empty histories are byte-identical.
		Input:           []any{},
		MaxOutputTokens: req.MaxTokens,
		Metadata:        req.Metadata,
		Include:         []string{responsesIncludeEncryptedReasoning},
		Store:           false,
		Stream:          req.Stream,
		Temperature:     req.Temperature,
		TopP:            req.TopP,
		User:            req.User,
	}
	if req.ReasoningEffort != "" {
		out.Reasoning = &responsesReasoning{Effort: req.ReasoningEffort}
	}

	// The leading run of system messages becomes instructions. Every
	// other message — including system messages that appear later in the
	// conversation and developer messages — becomes input items in place.
	msgs := req.Messages
	i := 0
	var instructions []string
	for ; i < len(msgs) && msgs[i].Role == "system"; i++ {
		if text := responsesMessageText(msgs[i].Content); text != "" {
			instructions = append(instructions, text)
		}
	}
	out.Instructions = strings.Join(instructions, "\n\n")
	for ; i < len(msgs); i++ {
		out.Input = append(out.Input, responsesItemsForMessage(&msgs[i])...)
	}

	out.Tools = responsesTools(req.Tools)
	if len(out.Tools) > 0 {
		out.ToolChoice = responsesToolChoice(req.ToolChoice)
	}
	return out
}

// responsesItemsForMessage maps one chat message to its input items, in
// output order. It returns nothing for a message with no translatable
// payload (an assistant message with empty content and no tool calls, or a
// non-tool message whose content is absent).
func responsesItemsForMessage(msg *ChatMessage) []any {
	switch msg.Role {
	case "tool":
		return []any{responsesFunctionCallOutput{
			Type:   "function_call_output",
			CallID: ToolCallIDValue(msg.ToolCallID),
			Output: responsesMapToolOutput(msg.Content),
		}}
	case "assistant":
		var items []any
		// D-3: the reasoning item is emitted BEFORE the assistant output
		// and tool-call items it precedes (first encrypted entry wins).
		if item := responsesEncryptedReasoningItem(msg.ReasoningDetails); item != nil {
			items = append(items, *item)
		}
		if content, ok := responsesMapAssistantContent(msg.Content); ok {
			items = append(items, responsesInputMessage{Type: "message", Role: "assistant", Content: content})
		}
		for _, tc := range msg.ToolCalls {
			if tc.Function.Name == "" {
				continue // a call without a name cannot be expressed
			}
			args := tc.Function.Arguments
			if strings.TrimSpace(args) == "" {
				args = "{}" // arguments is a required JSON string on this wire
			}
			items = append(items, responsesFunctionCall{
				Type:      "function_call",
				CallID:    tc.ID,
				Name:      tc.Function.Name,
				Arguments: args,
			})
		}
		return items
	default:
		content, ok := responsesMapInputContent(msg.Content)
		if !ok {
			return nil
		}
		return []any{responsesInputMessage{Type: "message", Role: msg.Role, Content: content}}
	}
}

// responsesEncryptedReasoningItem selects the FIRST reasoning.encrypted
// entry that carries a blob and returns the reasoning item that replays it.
// reasoning_content text is deliberately not mapped: this wire has no
// plain-text reasoning input channel. Nil when there is nothing to replay.
func responsesEncryptedReasoningItem(details []ReasoningDetailEntry) *responsesReasoningItem {
	for _, d := range details {
		if d.Type == ReasoningEncryptedType && d.Data != "" {
			return &responsesReasoningItem{
				Type:             "reasoning",
				ID:               d.ID,
				EncryptedContent: d.Data,
				Summary:          []any{},
			}
		}
	}
	return nil
}

// responsesMessageText returns the text carried by a message content of
// any supported shape (string, typed parts, decoded parts), or "".
func responsesMessageText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	parts, ok := responsesContentParts(content)
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// responsesContentParts normalizes the array shapes a ChatMessage.Content
// can carry into typed parts: []ContentPart (what the race executor's
// converter builds) and []interface{} of decoded part maps (what a direct
// JSON decode of the typed request yields). ok is false for non-arrays.
func responsesContentParts(content any) ([]ContentPart, bool) {
	switch c := content.(type) {
	case []ContentPart:
		return c, true
	case []interface{}:
		out := make([]ContentPart, 0, len(c))
		for _, raw := range c {
			switch part := raw.(type) {
			case ContentPart:
				out = append(out, part)
			case map[string]interface{}:
				cp := ContentPart{}
				cp.Type, _ = part["type"].(string)
				cp.Text, _ = part["text"].(string)
				if imageURL, ok := part["image_url"].(map[string]interface{}); ok {
					cp.ImageURL = &ImageURL{}
					cp.ImageURL.URL, _ = imageURL["url"].(string)
				}
				out = append(out, cp)
			}
		}
		return out, true
	}
	return nil, false
}

// responsesMapInputContent maps a user/system/developer message content to the
// message item's content: a string stays a string; content parts become
// input_text / input_image parts (string image URL, no detail key). ok is
// false when the content is absent, of an unsupported shape, or maps to no
// part at all (the caller then drops the item rather than emitting a
// message with an empty content).
func responsesMapInputContent(content any) (any, bool) {
	if s, ok := content.(string); ok {
		return s, true
	}
	parts, ok := responsesContentParts(content)
	if !ok {
		return nil, false
	}
	mapped := make([]responsesInputContent, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "text":
			// Text carries omitempty, so an empty part would arrive
			// with its required text key missing: drop it instead.
			if p.Text == "" {
				continue
			}
			mapped = append(mapped, responsesInputContent{Type: "input_text", Text: p.Text})
		case "image_url":
			if p.ImageURL != nil && p.ImageURL.URL != "" {
				mapped = append(mapped, responsesInputContent{Type: "input_image", ImageURL: p.ImageURL.URL})
			}
		}
		// any other part type has no counterpart on this wire and is dropped
	}
	if len(mapped) == 0 {
		// Nothing translatable: signal "not present" so the caller drops
		// the item instead of sending an empty-string content.
		return nil, false
	}
	return mapped, true
}

// responsesMapAssistantContent maps an assistant message content to output_text
// parts. ok is false for empty content (the message item is then skipped so
// no empty output_text item is emitted).
func responsesMapAssistantContent(content any) (any, bool) {
	if s, ok := content.(string); ok {
		if s == "" {
			return nil, false
		}
		return []responsesOutputContent{{Type: "output_text", Text: s}}, true
	}
	parts, ok := responsesContentParts(content)
	if !ok {
		return nil, false
	}
	mapped := make([]responsesOutputContent, 0, len(parts))
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			mapped = append(mapped, responsesOutputContent{Type: "output_text", Text: p.Text})
		}
	}
	if len(mapped) == 0 {
		return nil, false
	}
	return mapped, true
}

// responsesMapToolOutput maps a tool-role message content to the
// function_call_output output. FR-R6 (requirements.md:34) binds output to
// <stringified content> and this upstream's validation union rejects the
// spec-legal parts ARRAY at input/N/output, so the field is ALWAYS a Go
// string here: a string stays a string, a parts array is flattened in order
// (rendered parts join with "\n"; any surviving non-text part renders as its
// single-line Responses-wire JSON), and anything else is carried as its JSON
// text. A parts array that maps to no part at all becomes the empty string.
// Unknown part types are dropped (pre-existing behaviour, preserved).
// The inline per-part JSON is a DELIBERATE OPAQUE CONTRACT: fixed key order
// (type then image_url, NO detail) — the blob is an opaque string payload on
// this wire, NOT re-parsed downstream; do not "fix" or reorder it.
func responsesMapToolOutput(content any) string {
	switch c := content.(type) {
	case nil:
		return ""
	case string:
		return c
	}
	parts, ok := responsesContentParts(content)
	if !ok {
		if encoded, err := json.Marshal(content); err == nil {
			return string(encoded)
		}
		return ""
	}
	rendered := make([]string, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "text":
			// Skip empty text: keeping it would add an empty segment and a
			// stray "\n" to the joined string.
			if p.Text == "" {
				continue
			}
			rendered = append(rendered, p.Text)
		case "image_url":
			if p.ImageURL != nil && p.ImageURL.URL != "" {
				// A non-text part cannot ride a string: render the part
				// the adapter would otherwise have put on the wire
				// (input_image, URL only — no detail key, FR-R2 parity)
				// as deterministic single-line JSON.
				// json.Marshal cannot fail here: every field is a string.
				encoded, _ := json.Marshal(responsesInputContent{Type: "input_image", ImageURL: p.ImageURL.URL})
				rendered = append(rendered, string(encoded))
			}
		}
	}
	if len(rendered) == 0 {
		return ""
	}
	return strings.Join(rendered, "\n")
}

// NormalizeChatToolOutput renders a tool-role message's content for an
// upstream that reaches the Responses API through a chat→Responses
// conversion (D5, dual-wire-upstream). Such an upstream rejects the
// spec-legal parts ARRAY in a tool message's content on the CHAT wire
// (input/N/output-shaped validation), so the executor stringifies the
// content before it leaves — the SAME rendering the Responses wire
// itself uses (responsesMapToolOutput: a string stays a string, text
// parts join in order with "\n", a surviving image part renders as its
// single-line Responses-wire JSON, a parts array that maps to no part
// at all becomes the empty string, anything else rides as its JSON
// text — but that object/other branch is reachable ONLY from DIRECT
// callers of this helper: the production chat path calls here after
// convertToProviderRequest, which has already collapsed object/number
// tool content to nil (rendered ""), so the sole call site sees only
// nil, string and []ContentPart content).
//
// converter=false is the byte-identical pass-through: the content is
// returned untouched, so a chat lane without a proven converter keeps
// today's wire bytes exactly (flagged per provider, not
// always-stringify — a pure-chat upstream receiving an image-bearing
// parts array must NOT lose the part silently).
//
// The one call site is the race executor's D5 site (race_executor.go,
// gated !useResponses + ChatToResponsesConverter); the /v1/messages
// route needs none (its convertRequest already flattens tool content to
// text), and the Responses wire needs none (the adapter stringifies
// inherently — that lane reports norm=wire_stringify).
func NormalizeChatToolOutput(content any, converter bool) any {
	if !converter {
		return content
	}
	return responsesMapToolOutput(content)
}

// responsesTools flattens chat-completions tools. Only function tools with
// a name are expressible on this wire; anything else is dropped.
func responsesTools(tools []Tool) []responsesTool {
	var out []responsesTool
	for _, t := range tools {
		if t.Type != "function" || t.Function.Name == "" {
			continue
		}
		out = append(out, responsesTool{
			Type:        "function",
			Name:        t.Function.Name,
			Description: t.Function.Description,
			Parameters:  t.Function.Parameters,
			Strict:      t.Function.Strict,
		})
	}
	return out
}

// responsesToolChoice maps tool_choice in its chat-completions-native
// domain: the literals "auto" / "none" / "required" pass through and a named
// choice {type:"function", function:{name}} becomes {type:"function", name}.
// Any other shape yields nil, which omits the key (the upstream default).
func responsesToolChoice(toolChoice any) any {
	switch tc := toolChoice.(type) {
	case string:
		switch tc {
		case "auto", "none", "required":
			return tc
		}
	case map[string]interface{}:
		if typ, _ := tc["type"].(string); typ == "function" {
			name, _ := tc["name"].(string)
			if fn, ok := tc["function"].(map[string]interface{}); ok {
				if n, _ := fn["name"].(string); n != "" {
					name = n
				}
			}
			if name != "" {
				return responsesToolChoiceFunction{Type: "function", Name: name}
			}
		}
	}
	return nil
}

// =============================================================================
// Response types (Responses-scoped decode)
// =============================================================================

// responsesResponse is the Responses API response object, decoded only by
// this adapter. It is deliberately a separate type from
// ChatCompletionResponse: nothing here flows through the shared
// chat-completions decode.
type responsesResponse struct {
	ID                string                      `json:"id"`
	Object            string                      `json:"object"`
	CreatedAt         int64                       `json:"created_at"`
	Model             string                      `json:"model"`
	Status            string                      `json:"status"`
	Output            []responsesOutputItem       `json:"output"`
	Error             *responsesErrorObject       `json:"error"`
	IncompleteDetails *responsesIncompleteDetails `json:"incomplete_details"`
	Usage             *responsesUsage             `json:"usage"`
}

// responsesOutputItem is one entry of the output array. The published
// output item union is discriminated by type; this struct carries the
// fields of the three item kinds this adapter consumes (message, reasoning,
// function_call) and ignores the rest.
type responsesOutputItem struct {
	Type             string                        `json:"type"`
	ID               string                        `json:"id"`
	Role             string                        `json:"role"`
	CallID           string                        `json:"call_id"`
	Name             string                        `json:"name"`
	Arguments        string                        `json:"arguments"`
	EncryptedContent string                        `json:"encrypted_content"`
	Summary          []responsesSummaryPart        `json:"summary"`
	Content          []responsesMessageContentPart `json:"content"`
}

// responsesSummaryPart is one reasoning summary part ({type:"summary_text"}).
type responsesSummaryPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// responsesMessageContentPart is one output message content part:
// output_text carries text, refusal carries the refusal text.
type responsesMessageContentPart struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Refusal string `json:"refusal"`
}

// responsesIncompleteDetails carries why a response is incomplete.
type responsesIncompleteDetails struct {
	Reason string `json:"reason"`
}

// responsesErrorObject is the error object of a failed response
// (response.error) or of an error event. code / type / param are decoded
// loosely (string or number) because gateway upstreams emit numeric codes.
type responsesErrorObject struct {
	Code    any    `json:"code"`
	Message string `json:"message"`
	Type    any    `json:"type"`
	Param   any    `json:"param"`
}

// responsesUsage is the RESPONSES-SCOPED usage decode (ruling R1 / Issue 4).
// The detail sub-objects are decoded HERE and nowhere else: the shared
// providers.Usage that the chat-completions decode hydrates has no detail
// fields, so CC upstreams that already send *_tokens_details can never have
// them picked up and re-emitted on the chat-completions lane.
type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens        int `json:"output_tokens"`
	OutputTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	TotalTokens int `json:"total_tokens"`
}

// toUsage maps the Responses token counters onto the CC-keyed triple.
func (u *responsesUsage) toUsage() Usage {
	if u == nil {
		return Usage{}
	}
	return Usage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      u.TotalTokens,
	}
}

// toDetails maps the Responses detail sub-objects onto the CC-keyed
// breakdowns. Each sub-object is mapped only when the upstream carried it
// (pointer non-nil), so an upstream that omits both yields nil.
func (u *responsesUsage) toDetails() *UsageDetails {
	if u == nil {
		return nil
	}
	if u.InputTokensDetails == nil && u.OutputTokensDetails == nil {
		return nil
	}
	details := &UsageDetails{}
	if u.InputTokensDetails != nil {
		details.PromptTokensDetails = &PromptTokensDetails{CachedTokens: u.InputTokensDetails.CachedTokens}
	}
	if u.OutputTokensDetails != nil {
		details.CompletionTokensDetails = &CompletionTokensDetails{ReasoningTokens: u.OutputTokensDetails.ReasoningTokens}
	}
	return details
}

// responsesFinishReason applies the binding precedence: tool_calls (any
// function call in the output) > length (incomplete due to max_output_tokens)
// > stop. incomplete is the terminal event's status; eventIsIncomplete lets a
// response.incomplete event count as incomplete even if its embedded status
// is missing.
func responsesFinishReason(status string, eventIsIncomplete bool, incomplete *responsesIncompleteDetails, hasToolCalls bool) string {
	if hasToolCalls {
		return "tool_calls"
	}
	if (status == responseStatusIncomplete || eventIsIncomplete) && incomplete != nil && incomplete.Reason == incompleteReasonMaxOutputTokens {
		return "length"
	}
	return "stop"
}

// responsesHasFunctionCall reports whether the output array carries a
// function_call item (the assembly source for finish precedence).
func responsesHasFunctionCall(items []responsesOutputItem) bool {
	for _, item := range items {
		if item.Type == "function_call" {
			return true
		}
	}
	return false
}

// responsesMessageFromOutput assembles the assistant message from the
// output array. The provider builds it itself and never calls
// populateReasoningFromDetails: that helper NILS ReasoningDetails, which
// would drop the encrypted reasoning blob instead of surfacing it.
//
//	content            → concatenated output_text (and refusal) text
//	reasoning summary  → reasoning_content
//	reasoning items    → one reasoning.encrypted entry per item carrying a blob
//	function_call      → tool_calls, positional order preserved (Index stays
//	                    zero: the non-stream wire has no per-call index key)
func responsesMessageFromOutput(items []responsesOutputItem) *ChatMessage {
	msg := &ChatMessage{Role: "assistant"}
	var content, summary strings.Builder
	for _, item := range items {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					content.WriteString(part.Text)
				case "refusal":
					// Refusal text is surfaced as content on this lane (the
					// chat-completions delta vocabulary has no refusal
					// channel); the streaming twin does the same.
					content.WriteString(part.Refusal)
				}
			}
		case "reasoning":
			for _, part := range item.Summary {
				summary.WriteString(part.Text)
			}
			if item.EncryptedContent != "" {
				msg.ReasoningDetails = append(msg.ReasoningDetails, ReasoningDetailEntry{
					Type: ReasoningEncryptedType,
					ID:   item.ID,
					Data: item.EncryptedContent,
				})
			}
		case "function_call":
			msg.ToolCalls = append(msg.ToolCalls, ToolCall{
				ID:   item.CallID,
				Type: "function",
				Function: ToolCallFunction{
					Name:      item.Name,
					Arguments: item.Arguments,
				},
			})
		}
	}
	msg.Content = content.String()
	msg.ReasoningContent = summary.String()
	return msg
}

// responsesToChatCompletion builds the chat-completions response from a
// decoded Responses body. id / model / created are the upstream's own
// values (the group masker handles model masking downstream, as on the
// chat-completions lane).
func responsesToChatCompletion(resp *responsesResponse) *ChatCompletionResponse {
	msg := responsesMessageFromOutput(resp.Output)
	return &ChatCompletionResponse{
		ID:      resp.ID,
		Object:  "chat.completion",
		Created: resp.CreatedAt,
		Model:   resp.Model,
		Choices: []Choice{{
			Index:        0,
			Message:      msg,
			FinishReason: responsesFinishReason(resp.Status, false, resp.IncompleteDetails, len(msg.ToolCalls) > 0),
		}},
		Usage:        resp.Usage.toUsage(),
		UsageDetails: resp.Usage.toDetails(),
	}
}

// =============================================================================
// Errors (D5 / D-9)
// =============================================================================

// responsesErrorStatusByCode maps an error CODE that OpenAI's published
// error documentation pairs with an HTTP status to that status. It is used
// for in-stream failures, which carry no HTTP status of their own.
// Sources, verified 2026-12-09:
//
//   - developers.openai.com/api/docs/guides/rate-limits, "HTTP status /
//     Error type / Error code" table: 429 rate_limit_error slow_down and
//     503 service_unavailable_error server_is_overloaded.
//   - developers.openai.com/api/docs/guides/error-codes, "API errors" table:
//     the 429 rows credit_balance_exhausted, slow_down,
//     organization_spend_limit_exceeded, project_spend_limit_exceeded,
//     api_key_spend_limit_exceeded, organization_usage_limit_exceeded and
//     the 503 row server_is_overloaded.
//
// No other code is listed on purpose. The Responses-specific
// ResponseErrorCode values (server_error, rate_limit_exceeded, invalid_prompt,
// the invalid_image family, ...) are published WITHOUT an HTTP status, so
// they are not mapped here: inventing a pairing would fabricate
// classification (a wrong 4xx would advance-block client traffic). They
// keep the 502 event-implied default below. rate_limit_exceeded is still
// classified as a rate limit by IsRateLimitError through the code
// vocabulary, independent of the status.
var responsesErrorStatusByCode = map[string]int{
	"slow_down":                         http.StatusTooManyRequests,
	"credit_balance_exhausted":          http.StatusTooManyRequests,
	"organization_spend_limit_exceeded": http.StatusTooManyRequests,
	"project_spend_limit_exceeded":      http.StatusTooManyRequests,
	"api_key_spend_limit_exceeded":      http.StatusTooManyRequests,
	"organization_usage_limit_exceeded": http.StatusTooManyRequests,
	"server_is_overloaded":              http.StatusServiceUnavailable,
}

// responsesErrorStatusByType maps an error TYPE the same published tables
// pair with a status. ResponseError.type is documented as "the original
// error type, or null if it was not recorded".
var responsesErrorStatusByType = map[string]int{
	"rate_limit_error":          http.StatusTooManyRequests,
	"service_unavailable_error": http.StatusServiceUnavailable,
}

// responsesImpliedStatus resolves the HTTP status an in-stream failure
// implies: the published code pairing first, then the published type
// pairing, else 502 Bad Gateway (an upstream failure inside an already
// successful HTTP exchange).
func responsesImpliedStatus(code, errType string) int {
	if status, ok := responsesErrorStatusByCode[code]; ok {
		return status
	}
	if status, ok := responsesErrorStatusByType[errType]; ok {
		return status
	}
	return http.StatusBadGateway
}

// responsesRetryable mirrors openai.go:handleError: 429 and 500/502/503/504.
func responsesRetryable(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// responsesErrorFieldString renders a loosely decoded error field
// (string, number, bool or null) as a string for ProviderError.
func responsesErrorFieldString(v any) string {
	switch field := v.(type) {
	case string:
		return field
	case float64:
		return strconv.FormatFloat(field, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(field)
	}
	return ""
}

// responsesErrorFromObject builds the typed error from an upstream error
// object plus its raw JSON carrier (the event or body it arrived in). The
// upstream message stays in Message — with the raw carrier as the fallback —
// so message-carried classification (the model-not-in-plan vocabulary, the
// quota phrases) keeps working.
func responsesErrorFromObject(provider string, errObj *responsesErrorObject, raw []byte) *ProviderError {
	code, message, errType := "", "", ""
	if errObj != nil {
		code = responsesErrorFieldString(errObj.Code)
		message = errObj.Message
		errType = responsesErrorFieldString(errObj.Type)
	}
	if message == "" {
		message = strings.TrimSpace(string(raw))
	}
	status := responsesImpliedStatus(code, errType)
	return &ProviderError{
		Provider:   provider,
		StatusCode: status,
		Message:    message,
		Retryable:  responsesRetryable(status),
		ErrorType:  errType,
		ErrorCode:  code,
	}
}

// responsesFailureError returns a typed error for a non-stream body whose
// response.status is "failed" (an upstream may report a failed generation
// inside an HTTP 200), or nil.
func responsesFailureError(provider string, status string, errObj *responsesErrorObject, raw []byte) *ProviderError {
	if status != responseStatusFailed {
		return nil
	}
	return responsesErrorFromObject(provider, errObj, raw)
}

// handleHTTPError translates a non-2xx HTTP response. The decode, the
// retryable set and the Retry-After parsing are the embedded base's
// (openai.go:handleError) — the single source of that logic on every lane.
// This wrapper only re-labels the provider and saves the artifact that is
// actually useful here: the outbound RESPONSES wire body, under the same
// <requestID>_provider_request buffer id the base uses for its request.
func (r *ResponsesProvider) handleHTTPError(resp *http.Response, wireReq *responsesRequest) *ProviderError {
	providerErr := r.OpenAIProvider.handleError(resp, nil)
	providerErr.Provider = r.Name()
	if r.bufferStore != nil && r.requestID != "" && wireReq != nil {
		if requestJSON, err := json.MarshalIndent(wireReq, "", "  "); err == nil {
			bufferID := fmt.Sprintf("%s_provider_request", r.requestID)
			if saveErr := r.bufferStore.Save(bufferID, requestJSON); saveErr == nil {
				providerErr.BufferID = bufferID
			}
		}
	}
	return providerErr
}

// repairResponsesToolCalls runs the configured tool-call repairer over an
// assembled tool-call list (non-stream and stream-done assembly alike). It
// mirrors the base provider's repair pass so the responses lane keeps the
// same non-stream tool repair as the chat-completions lane.
func (r *ResponsesProvider) repairResponsesToolCalls(calls []ToolCall) []ToolCall {
	if r.repairer == nil || len(calls) == 0 {
		return calls
	}
	data := make([]toolrepair.ToolCallData, len(calls))
	for i, tc := range calls {
		data[i] = toolrepair.ToolCallData{
			ID:        tc.ID,
			Type:      tc.Type,
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		}
	}
	repaired, stats := r.repairer.RepairToolCallsData(data, r.eventCallback)
	if stats.Repaired > 0 || stats.Failed > 0 {
		log.Printf("[TOOL-REPAIR] total=%d repaired=%d failed=%d duration=%v",
			stats.TotalToolCalls, stats.Repaired, stats.Failed, stats.Duration)
	}
	out := make([]ToolCall, len(calls))
	copy(out, calls)
	for i, rc := range repaired {
		if i < len(out) {
			out[i].Function.Arguments = rc.Arguments
		}
	}
	return out
}

// =============================================================================
// Provider entry points
// =============================================================================

// ChatCompletion sends a non-streaming request to {baseURL}/responses and
// returns the assembled chat-completions response.
func (r *ResponsesProvider) ChatCompletion(ctx context.Context, req *ChatCompletionRequest) (*ChatCompletionResponse, error) {
	req.Stream = false

	wireReq := buildResponsesRequest(req)
	body, err := json.Marshal(wireReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+responsesPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	r.setHeaders(httpReq)

	resp, err := r.client.Do(httpReq)
	if err != nil {
		// Per Go's http.Client.Do docs: even on error, resp.Body may be
		// non-nil and must be closed.
		if resp != nil {
			resp.Body.Close()
		}
		return nil, &ProviderError{
			Provider:  r.Name(),
			Message:   err.Error(),
			Retryable: isNetworkError(err),
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return nil, r.handleHTTPError(resp, wireReq)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, responsesMaxBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	var parsed responsesResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	if providerErr := responsesFailureError(r.Name(), parsed.Status, parsed.Error, raw); providerErr != nil {
		return nil, providerErr
	}

	out := responsesToChatCompletion(&parsed)
	if len(out.Choices) > 0 && out.Choices[0].Message != nil {
		out.Choices[0].Message.ToolCalls = r.repairResponsesToolCalls(out.Choices[0].Message.ToolCalls)
	}
	return out, nil
}

// StreamChatCompletion sends a streaming request to {baseURL}/responses and
// returns the channel of normalized events. An HTTP-level failure (status
// >= 400, network error) is returned as a typed *ProviderError before any
// event exists; a failure inside the stream arrives as an error event whose
// Error is itself a *ProviderError (see responses_stream.go).
func (r *ResponsesProvider) StreamChatCompletion(ctx context.Context, req *ChatCompletionRequest) (<-chan StreamEvent, error) {
	req.Stream = true

	wireReq := buildResponsesRequest(req)
	body, err := json.Marshal(wireReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+responsesPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	r.setHeaders(httpReq)

	resp, err := r.client.Do(httpReq)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		return nil, &ProviderError{
			Provider:  r.Name(),
			Message:   err.Error(),
			Retryable: isNetworkError(err),
		}
	}

	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		return nil, r.handleHTTPError(resp, wireReq)
	}

	eventCh := make(chan StreamEvent, 100)

	go func() {
		defer close(eventCh)
		defer resp.Body.Close()

		r.processStream(resp.Body, eventCh)
	}()

	return eventCh, nil
}
