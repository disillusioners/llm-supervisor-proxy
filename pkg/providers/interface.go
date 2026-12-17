package providers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/credclass"
)

// Provider defines the interface for AI providers
type Provider interface {
	// Name returns the provider name (e.g., "openai", "anthropic")
	Name() string

	// ChatCompletion sends a non-streaming chat completion request
	ChatCompletion(ctx context.Context, req *ChatCompletionRequest) (*ChatCompletionResponse, error)

	// StreamChatCompletion sends a streaming chat completion request
	// Returns a channel of normalized StreamEvent
	StreamChatCompletion(ctx context.Context, req *ChatCompletionRequest) (<-chan StreamEvent, error)

	// IsRetryable returns true if the error should trigger a retry
	IsRetryable(err error) bool
}

// ChatCompletionRequest represents a chat completion request (OpenAI-compatible format)
type ChatCompletionRequest struct {
	Model            string                 `json:"model"`
	Messages         []ChatMessage          `json:"messages"`
	MaxTokens        *int                   `json:"max_tokens,omitempty"`
	Temperature      *float64               `json:"temperature,omitempty"`
	TopP             *float64               `json:"top_p,omitempty"`
	N                *int                   `json:"n,omitempty"`
	Stream           bool                   `json:"stream"`
	Stop             interface{}            `json:"stop,omitempty"` // string or []string
	PresencePenalty  *float64               `json:"presence_penalty,omitempty"`
	FrequencyPenalty *float64               `json:"frequency_penalty,omitempty"`
	LogitBias        map[string]float64     `json:"logit_bias,omitempty"`
	User             string                 `json:"user,omitempty"`
	Tools            []Tool                 `json:"tools,omitempty"`
	ToolChoice       interface{}            `json:"tool_choice,omitempty"` // "none", "auto", "required", or specific tool
	Extra            map[string]interface{} `json:"-"`                     // Provider-specific extra fields

	// ReasoningSplit is the typed transport for the MiniMax top-level
	// reasoning_split flag (D1). Pointer type so absent-vs-false stays
	// distinguishable; omitempty drops the wire key when nil.
	ReasoningSplit *bool `json:"reasoning_split,omitempty"`

	// ReasoningEffort is the typed carrier for the chat-completions
	// top-level reasoning_effort knob (B4 — ruled additive widening).
	// The Responses wire adapter maps it to reasoning.effort; it is
	// populated ONLY by the responses lane's gated post-conversion
	// setter. Empty (every existing lane) ⇒ omitempty drops the key, so
	// the marshaled chat-completions body is byte-identical to before
	// this field existed.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`

	// Metadata is the typed carrier for the chat-completions top-level
	// metadata object (B4 — ruled additive widening, same acceptance as
	// ReasoningEffort: nil ⇒ byte-identical by construction). The
	// Responses wire adapter forwards it under the same key.
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}

// ReasoningDetailEntry mirrors the wire shape of a single MiniMax
// reasoning_details entry on internal request paths. It is defined here
// (not imported from pkg/proxy/translator) because R3 forbids pkg/providers
// from depending on pkg/proxy/translator types — the translator→providers
// direction is the allowed one. The boundary code (convertRequest,
// extractReasoningContent) is responsible for translating between this
// local type and the translator's ReasoningDetail when needed. Besides
// the MiniMax text entries it also carries the Responses wire's
// encrypted-reasoning entries (type "reasoning.encrypted"), whose blob
// rides in Data (D-3/B5).
type ReasoningDetailEntry struct {
	Type   string `json:"type,omitempty"`
	ID     string `json:"id,omitempty"`
	Format string `json:"format,omitempty"`
	Index  int    `json:"index,omitempty"`
	Text   string `json:"text,omitempty"`

	// Data is the opaque encrypted-reasoning blob of a
	// "reasoning.encrypted" entry: the proxy puts it on a response's
	// assistant message, the client echoes it back on the next turn,
	// and the Responses wire adapter replays it as a reasoning input
	// item. omitempty keeps every existing entry shape — including the
	// MiniMax reasoning.text entries, which never carry data —
	// byte-identical on the wire.
	Data string `json:"data,omitempty"`
}

// ChatMessage represents a single message in a chat
type ChatMessage struct {
	Role             string      `json:"role"`
	Content          interface{} `json:"content"` // string or []ContentPart for multimodal
	Name             string      `json:"name,omitempty"`
	ToolCalls        []ToolCall  `json:"tool_calls,omitempty"`
	ReasoningContent string      `json:"reasoning_content,omitempty"` // For DeepSeek R1-style thinking models

	// ToolCallID carries the id of the tool call a tool-role message
	// answers (required for tool role messages).
	//
	// It is a POINTER so that "absent" and "present but EMPTY" stay
	// distinguishable on the wire. With a plain string + omitempty an
	// empty id is SILENTLY DROPPED, so a malformed conversation is
	// forwarded as a DIFFERENT malformed conversation (a tool result
	// with no id at all) and the upstream answers
	// `tool call result does not follow tool call (2013)` instead of the
	// proxy naming the actual defect.
	//
	//   nil   → the key is absent from the JSON (byte-identical to the
	//           pre-fix behaviour for every well-formed request)
	//   &""   → the key is present and EXPLICITLY empty
	//   &"id" → the key is present with the id
	//
	// The pointer (rather than dropping `omitempty` outright) is
	// deliberate: removing `omitempty` from a plain string would put
	// `"tool_call_id":""` on EVERY message of EVERY request — an
	// unbounded wire-shape change on the substrate the whole ensemble
	// depends on, with no guarantee that MiniMax/GLM tolerate a
	// tool_call_id on non-tool roles.
	ToolCallID *string `json:"tool_call_id,omitempty"`

	// ReasoningDetails carries MiniMax-format per-message reasoning_details
	// on request-side map→struct hydration (D1), and — on the Responses
	// wire — the encrypted-reasoning entries (type "reasoning.encrypted",
	// blob in Data) a client echoes back for replay (D-3). It is
	// intentionally NOT exported on StreamEvent (D2: openai.go's stream
	// parser emits one thinking StreamEvent per entry directly, making
	// the field dead surface on the stream type). omitempty drops the
	// key when nil.
	ReasoningDetails []ReasoningDetailEntry `json:"reasoning_details,omitempty"`
}

// ToolCallIDPtr returns a pointer to the given tool-call id.
//
// The carrier for the "present but empty" case on the wire: ToolCallIDPtr("")
// is a NON-NIL pointer to an empty string, so the `tool_call_id` key is
// emitted explicitly instead of being dropped.
func ToolCallIDPtr(id string) *string {
	return &id
}

// ToolCallIDValue flattens a (possibly nil) tool-call id back to a
// string — the nil-safe read side of the ToolCallID pointer.
func ToolCallIDValue(id *string) string {
	if id == nil {
		return ""
	}
	return *id
}

// HydrateToolCallID converts a RAW tool_call_id value coming from a
// request body into the typed *string carrier, mirroring what the
// request-side hydration has always done:
//
//	nil                -> nil  (key absent OR present-but-null)
//	string             -> a non-nil pointer to that string (incl. "")
//	anything else      -> nil  (present-but-non-string: discarded; the
//	                           caller is responsible for logging the
//	                           discarded shape — role + index + %T)
//
// The pointer (not the string) is what keeps "absent" and "present but
// empty" apart on the wire — see the ToolCallID field above. The
// observability log for a discarded present-but-non-string value lives
// at the hydration site (the caller has the role and index); this
// helper stays side-effect-free so both lanes share one definition.
func HydrateToolCallID(raw interface{}) *string {
	switch v := raw.(type) {
	case nil:
		return nil
	case string:
		return ToolCallIDPtr(v)
	default:
		return nil
	}
}

// Tool represents a tool definition
type Tool struct {
	Type     string       `json:"type"` // "function"
	Function ToolFunction `json:"function"`
}

// ToolFunction represents a function definition
type ToolFunction struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`

	// Strict is the chat-completions tools[].function.strict flag
	// (R2 — ruled additive widening). The Responses wire adapter
	// flattens it onto the function tool entry; nil (every existing
	// lane — the converter never populated strict before this field)
	// ⇒ omitempty drops the key, so the marshaled chat-completions
	// body is byte-identical to before this field existed.
	Strict *bool `json:"strict,omitempty"`
}

// ToolCall represents a tool call in a message
type ToolCall struct {
	Index    int              `json:"index,omitempty"` // Used in streaming deltas
	ID       string           `json:"id"`
	Type     string           `json:"type"` // "function"
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction represents the function details in a tool call
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON string
}

// ContentPart represents a content part in multimodal messages
type ContentPart struct {
	Type     string    `json:"type"` // "text" or "image_url"
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ImageURL represents an image URL in multimodal content
type ImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"` // "auto", "low", "high"
}

// ChatCompletionResponse represents a chat completion response (OpenAI-compatible format)
type ChatCompletionResponse struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   Usage    `json:"usage"`

	// UsageDetails carries the chat-completions-keyed token breakdowns
	// (prompt_tokens_details.cached_tokens /
	// completion_tokens_details.reasoning_tokens) that the Responses
	// wire adapter maps from the upstream usage object (T1.14a, ruling
	// R1). It is the RESPONSES-SCOPED carrier: tagged json:"-" so the
	// default encoder never emits it and — more importantly — the
	// shared chat-completions decode can never hydrate it (Issue 4). A
	// nil value (every non-responses lane, by construction) marshals to
	// exactly the pre-widening bytes; MarshalJSON below splices the
	// breakdowns into the usage object only when it is non-nil.
	//
	// On the streaming wire the done StreamEvent's Response carries it
	// so the executor can render the breakdowns on the terminal usage
	// chunk (Stage B touch #3). Usage itself still rides the terminal
	// chunk only — never a per-delta event.
	UsageDetails *UsageDetails `json:"-"`
}

// PromptTokensDetails is the chat-completions prompt-token breakdown. It
// mirrors the object OpenAI's own chat-completions API emits under
// usage.prompt_tokens_details.
type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

// CompletionTokensDetails is the chat-completions completion-token
// breakdown. It mirrors the object OpenAI's own chat-completions API
// emits under usage.completion_tokens_details.
type CompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

// UsageDetails is the Responses-scoped token-usage breakdown carrier
// (T1.14a). Each sub-object is nil unless the upstream usage object
// carried the corresponding detail, so "mapped when present /
// byte-identical when absent" is expressed structurally: a nil
// UsageDetails or a nil sub-object simply never reaches the wire.
type UsageDetails struct {
	PromptTokensDetails     *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
}

// chatCompletionResponseAlias is ChatCompletionResponse without its
// methods. Converting to it yields the DEFAULT encoder output for the
// response (UsageDetails is json:"-" and is skipped), which is exactly
// the pre-widening wire shape.
type chatCompletionResponseAlias ChatCompletionResponse

// chatCompletionResponseWithUsageDetails is the wire shape used ONLY when
// UsageDetails is non-nil: identical to ChatCompletionResponse except the
// usage object embeds the three shared counters and appends the breakdowns
// after them, in CC key form.
type chatCompletionResponseWithUsageDetails struct {
	ID      string           `json:"id"`
	Object  string           `json:"object"`
	Created int64            `json:"created"`
	Model   string           `json:"model"`
	Choices []Choice         `json:"choices"`
	Usage   usageWithDetails `json:"usage"`
}

// usageWithDetails is the usage object with the breakdowns appended. The
// embedded Usage keeps the three counters first and in their existing
// order, so a reader of the flat keys sees exactly the old object.
type usageWithDetails struct {
	Usage
	PromptTokensDetails     *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
}

// MarshalJSON emits the chat-completions response wire shape.
//
// Contract (T1.14a / Issue 4, pinned by TestChatCompletionResponse_*
// in responses_usage_test.go): when UsageDetails is nil the output is
// byte-identical to the default struct encoding — the path every
// chat-completions lane takes, since only the Responses wire adapter ever
// sets UsageDetails. When it is non-nil the output is the same object with
// the breakdowns nested inside usage.
func (r ChatCompletionResponse) MarshalJSON() ([]byte, error) {
	if r.UsageDetails == nil {
		return json.Marshal(chatCompletionResponseAlias(r))
	}
	return json.Marshal(chatCompletionResponseWithUsageDetails{
		ID:      r.ID,
		Object:  r.Object,
		Created: r.Created,
		Model:   r.Model,
		Choices: r.Choices,
		Usage: usageWithDetails{
			Usage:                   r.Usage,
			PromptTokensDetails:     r.UsageDetails.PromptTokensDetails,
			CompletionTokensDetails: r.UsageDetails.CompletionTokensDetails,
		},
	})
}

// Choice represents a completion choice
type Choice struct {
	Index        int          `json:"index"`
	Message      *ChatMessage `json:"message,omitempty"`
	Delta        *ChatMessage `json:"delta,omitempty"`
	FinishReason string       `json:"finish_reason"`
}

// Usage represents token usage statistics
//
// This shared three-int shape is deliberately NOT widened with the
// token-detail breakdowns (cached / reasoning tokens). The chat-completions
// decode/re-marshal path (openai.go ChatCompletion decode, then
// json.Marshal(resp) in the race executor) must keep re-emitting exactly
// its pre-existing bytes for CC upstreams that already send
// prompt_tokens_details / completion_tokens_details: a shared widening
// would hydrate those on the CC lane and change bytes for traffic that
// never opted in. The breakdowns live on the Responses-scoped carrier
// ChatCompletionResponse.UsageDetails instead (T1.14a, ruling R1).
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// StreamEvent represents a normalized streaming event
type StreamEvent struct {
	Type             string                  // "content", "tool_call", "thinking", "done", "error"
	Content          string                  // Text content delta
	ReasoningContent string                  // Reasoning content delta (DeepSeek-style)
	ToolCalls        []ToolCall              // Tool call deltas for "tool_call" event
	FinishReason     string                  // Finish reason if type is "done"
	Error            error                   // Error if type is "error"
	Response         *ChatCompletionResponse // Full response for "done" event
}

// ProviderError wraps provider-specific errors with retry information.
//
// Round 3 (R3-1) ADDITIVE extension — RetryAfter + ErrorType + ErrorCode
// (Round 3c — W2). No existing field is renamed, removed, or reordered;
// the new fields are appended at the tail so existing error-comparison
// code paths and tests keep compiling.
//
// RetryAfter is captured from the Retry-After response header on the
// 429 path (openai.go:handleError wire-up) so ExcludeAndReselect can
// seed the per-credential cooldown. Zero when the header is absent
// or unparseable; the F.2 caller treats RetryAfter=0 as the "caller
// applies default cooldown (60s)" signal — NEVER "no cooldown".
//
// ErrorType + ErrorCode mirror the unmarshaled anonymous-local
// {Error:{Message,Type,Code}} body shape (openai.go:handleError wire-up).
// They make the Round-3b classifier matrix row 11 (503 + rate-limit
// body) implementable and the W1 /v1/messages anthropic-passthrough
// classifier readable without re-parsing raw response bodies on the
// hook site.
type ProviderError struct {
	Provider   string
	StatusCode int
	Message    string
	Retryable  bool
	BufferID   string // Optional: ID of saved request buffer for debugging

	// Round 3 — R3-1 (additive). See struct doc-comment above.
	RetryAfter time.Duration
	ErrorType  string
	ErrorCode  string
}

func (e *ProviderError) Error() string {
	return e.Provider + ": " + e.Message
}

// IsRetryable implements Provider interface check
func (e *ProviderError) IsRetryable() bool {
	return e.Retryable
}

// IsRateLimitError (Round 3 — R3-1) classifies an error as a 429-style
// rate-limit condition.
//
// True when the error wraps a *ProviderError whose:
//   - HTTP status is 429, OR
//   - error-body code matches the rate-limit vocabulary
//     (equality on {rate_limit, rate_limit_error, rate_limit_exceeded}),
//     OR whose:
//   - error-body type contains the substring "rate_limit"
//     (case-insensitive; covers `rate_limit`, `rate_limit_error`,
//     `rate_limit_exceeded` and any `-`/no-underscore variant the
//     upstream brand emits).
//
// Vocabulary (Round 3b pinned; Round 3c — S1 adds rate_limit_exceeded):
//   - type-substring match on "rate_limit" (the ONLY vocabulary
//     check on the type field)
//   - code-equality set = {rate_limit, rate_limit_error, rate_limit_exceeded}
//   - status == 429
//
// Classifier returns true when ANY of the three match. The error
// body's `code` and `type` fields are read from the extended
// ProviderError.ErrorCode / ErrorType (Round 3c — W2), not from a raw
// body re-parse — the API path already decoded them in handleError.
//
// Returns false for nil errors and for non-*ProviderError errors.
// Safe to call from any goroutine.
//
// DELEGATION (credclass extraction): the vocabulary and the field-level
// rules live in the leaf package pkg/credclass (stdlib-only) so a lane
// that cannot import this package classifies with the SAME vocabulary.
// This wrapper keeps the exported signature and the errors.As unwrap,
// extracts the four facts, and delegates. Zero behaviour change.
func IsRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	// errors.As (not a direct type assertion): callers up the stack may
	// wrap the *ProviderError with fmt.Errorf("%w", ...) — the Task 18
	// coordinator reads latestReq.GetError() which can be wrapped; the
	// classifier must see through the wrapping (Task 21 uses the same
	// errors.As form for the ultimate guard).
	var pe *ProviderError
	if !errors.As(err, &pe) || pe == nil {
		return false
	}
	return credclass.IsRateLimit(pe.StatusCode, pe.ErrorType, pe.ErrorCode, pe.Message)
}

// ─────────────────────────────────────────────────────────────────────────────
// THE CANONICAL QUOTA-CLASS VOCABULARY (wi-4b8d21e7, review S-1 / S-4).
//
// WHERE THE VOCABULARY LIVES (merge note — wi-4b8d21e7):
//
//	The TABLES moved to the leaf package pkg/credclass (the upstream
//	credclass extraction) — ONE vocabulary, two lanes, no drift: the
//	chat lane reaches them through IsQuotaError, the decision lane
//	consumes them directly. This file keeps the CANONICAL FACADE
//	(the kind-aware classifier below) over those SAME tables, so the
//	chat lane, the Anthropic lane and the mint-scope layer all reach
//	ONE decision. The narrowed token set and its provenance live with
//	the tables in pkg/credclass.
//
// WHY THE CLASS LIST IS TIGHT (the asymmetry that matters):
//
//	over-breadth in the SCOPE list resolves to the SAFE narrow scope
//	(a model mark is simply not minted);
//	over-breadth in the CLASS list benches a HEALTHY credential for
//	15m instead of 60s — the "cooldown trap" this commission exists to
//	close (a walled account that returns to the pool after a minute).
//
// Every token in the class list is EVIDENCE-BACKED: a body in the
// corpus (a live upstream body or a test pin of one) carries it.
// Tokens without an observed instance were DROPPED (the shipped v197
// list carried a few; the Anthropic lane's local list carried three
// more, one of them INVENTED — "insufficient_parameters" is a CLIENT
// error, not a quota).
//
// PROVENANCE per token (the observed instance) and the RUNTIME-
// CONSEQUENCE ladder live with the tables in pkg/credclass.
//
// DROPPED (no observed instance — the class list is the narrow, safe
// side; the SCOPE vocabulary in pkg/modelcache keeps the
// account-subject knowledge so the mint scope stays correct):
//
//	"insufficient_quota" / "insufficient_balance" (message spellings),
//	"insufficient_credits", "exceeded your quota", "credit exhausted",
//	"credits exhausted", "out of credit",
//	"billing" (message spelling; the TYPE/CODE token above stays),
//	"credit_exhausted", "insufficient_balance" (type spelling),
//	"insufficient_parameters" (INVENTED — a client-side parameter
//	complaint, never a quota), "credit_balance_too_low" and
//	"billing_error" (Anthropic-lane-only, no corpus instance).
//
// RUNTIME CONSEQUENCE of the drops (operator-facing — a body carrying a
// dropped spelling now falls through the classifier ladder instead of
// matching quota):
//
//	an HTTP 429 carrying one → RATE-LIMIT class (the body carries no
//	  quota vocabulary, so the fallback ladder lands on the 429
//	  status) → 60s / Retry-After cooldown, NOT the 15m quota
//	  cooldown;
//	any OTHER status carrying one (e.g. a 400) → not limit-class at
//	  all → NO rotation and NO cooldown (a client-attributable 4xx
//	  must never rotate or bench a credential — commission S-3);
//	cosmetic: "insufficient credits" (space, plural) is still MATCHED —
//	  the retained "insufficient credit" hits it via Contains. Only
//	  the underscore spelling "insufficient_credits" is truly gone.
//
// The retained set is PINNED by TestQuotaVocabulary_IsLocked
// (interface_quota_test.go): any future widen or narrow of the class
// vocabulary must update that pin in the same change, so the policy
// move is always deliberate.
// ─────────────────────────────────────────────────────────────────────────────

// QuotaBodyKind — WHICH part of an upstream error body carried the
// quota classification. The Anthropic lane needs the distinction: its
// MESSAGE-driven path is gated on a credential-attributable status
// (review S-3), while its type/code-driven path is pre-existing
// behavior and is not re-gated.
type QuotaBodyKind int

const (
	// QuotaBodyNone — no quota vocabulary in any field.
	QuotaBodyNone QuotaBodyKind = iota
	// QuotaBodyStructured — the error type or code carried the quota
	// vocabulary (the precise, structured signal).
	QuotaBodyStructured
	// QuotaBodyMessage — only the free-text message carried it.
	QuotaBodyMessage
)

// String renders the kind for the operator-facing log lines.
func (k QuotaBodyKind) String() string {
	switch k {
	case QuotaBodyStructured:
		return "structured"
	case QuotaBodyMessage:
		return "message"
	default:
		return "none"
	}
}

// ClassifyQuotaBody is the CANONICAL quota-body classifier: it reads
// the three fields of an upstream error body and reports WHICH of them
// carried the quota vocabulary.
//
// The structured fields (type / code) are matched against the shared
// structured vocabulary (substring-safe, low noise); the free-text
// message is matched against the bounded message vocabulary. The
// structured signal wins the tie: a body whose type says quota is
// classified structured even when its message also matches.
//
// This is the ONE classifier both protocol lanes use — the chat lane
// through IsQuotaError, the Anthropic lane through
// ClassifyQuotaBody (it no longer carries a local list).
func ClassifyQuotaBody(errorType, errorCode, message string) QuotaBodyKind {
	if credclass.ContainsAny(strings.ToLower(errorType), credclass.QuotaTypeVocabulary) ||
		credclass.ContainsAny(strings.ToLower(errorCode), credclass.QuotaCodeVocabulary) {
		return QuotaBodyStructured
	}
	if IsQuotaMessage(message) {
		return QuotaBodyMessage
	}
	return QuotaBodyNone
}

// IsQuotaBody is the boolean form of ClassifyQuotaBody: true when any
// field of the upstream error body carries the quota vocabulary.
//
// The canonical entry point for a caller that holds the body's fields
// separately (the Anthropic lane); a caller that holds a raw body uses
// IsQuotaMessage.
func IsQuotaBody(errorType, errorCode, message string) bool {
	return ClassifyQuotaBody(errorType, errorCode, message) != QuotaBodyNone
}

// QuotaVocabularyTokens returns a COPY of the canonical quota-class
// tokens (the structured set + the message set).
//
// It exists for the MINT-SCOPE subset invariant: the class vocabulary
// decides the cooldown policy, the scope vocabulary decides whether a
// model mark is minted — and every class token must be covered by the
// scope vocabulary, or a body the class layer treats as an account
// quota could be scoped as model-scoped and mint a model mark.
//
// Read-only: the returned slice is a copy, so a caller cannot mutate
// the canonical vocabulary.
func QuotaVocabularyTokens() []string {
	out := make([]string, 0, len(credclass.QuotaTypeVocabulary)+len(credclass.QuotaMessageVocabulary))
	out = append(out, credclass.QuotaTypeVocabulary...)
	out = append(out, credclass.QuotaMessageVocabulary...)
	return out
}

// IsQuotaMessage reports whether a free-text body carries the ACCOUNT
// quota vocabulary (the message half of credclass.QuotaMessageVocabulary).
//
// It is the exported twin of the message check IsQuotaError performs, so
// a caller that holds a RAW body (no *ProviderError to inspect — the
// Anthropic passthrough lane, which reads the upstream body directly)
// can classify a quota rejection with the SAME vocabulary the chat lane
// uses, instead of a second, drifting copy.
//
// Case-insensitive; an empty string is false.
func IsQuotaMessage(text string) bool {
	if text == "" {
		return false
	}
	return credclass.ContainsAny(strings.ToLower(text), credclass.QuotaMessageVocabulary)
}

// IsQuotaError (layered credential fallback — Fix 1) classifies an error
// as a QUOTA-class condition: the credential's credit / plan / balance is
// exhausted. This is the second credential-failover class, alongside
// IsRateLimitError (429-style "slow down").
//
// True when the error wraps a *ProviderError whose:
//   - HTTP status is 402 (Payment Required), OR
//   - error-body type contains the quota vocabulary substring
//     (case-insensitive), OR
//   - error-body code matches the quota vocabulary substring
//     (case-insensitive), OR
//   - error message carries one of the bounded quota phrases
//     (case-insensitive) — "insufficient credit", "quota exceeded",
//     "token plan usage limit", "token plan", "payment required", …
//     (dropped spellings such as "insufficient balance" no longer
//     match — see the RUNTIME CONSEQUENCE note at the vocabulary)
//
// Why a message vocabulary at all: quota rejections arrive in
// non-OpenAI body shapes from gateway upstreams, and the quota code is
// often numeric (code 2067) — invisible to the string-typed ErrorCode
// field. The message (or the raw-body fallback that lands in Message)
// is the only carrier that survives every shape (see
// credclass.QuotaMessageVocabulary).
//
// Precedence note for callers: a 429 whose BODY carries quota
// vocabulary classifies as QUOTA, not rate-limit — the account is out
// of credit, and the recovery is a TOP-UP (hours/days), not a 60s
// pause. This quota-FIRST precedence is INTENTIONAL: callers resolve
// the overlap by consulting this classifier BEFORE IsRateLimitError
// (pkg/proxy/classifyCredFailure does exactly that — pinned at
// interface_quota_test.go). A PLAIN 429 — one whose body carries no
// quota vocabulary — still classifies as rate-limit and keeps the
// 60s/Retry-After policy.
//
// Returns false for nil errors and for non-*ProviderError errors.
// 401/auth-class errors carry none of the vocabulary — the classifier
// is silent on them (auth stays terminal; eligibility is never widened
// to it). Safe to call from any goroutine.
//
// DELEGATION (credclass extraction): the vocabulary and the field-level
// rules live in the leaf package pkg/credclass (stdlib-only) so a lane
// that cannot import this package classifies with the SAME vocabulary.
// This wrapper keeps the exported signature and the errors.As unwrap,
// extracts the four facts, and delegates. The ONLY behaviour change is
// the DELIBERATE quota-CLASS narrowing (wi-4b8d21e7) documented with
// the tables in pkg/credclass — every lane that reaches this package
// inherits it, by design.
func IsQuotaError(err error) bool {
	if err == nil {
		return false
	}
	// errors.As (not a direct type assertion): callers up the stack may
	// wrap the *ProviderError — the classifier must see through the
	// wrapping (same discipline as IsRateLimitError above).
	var pe *ProviderError
	if !errors.As(err, &pe) || pe == nil {
		return false
	}
	// The CANONICAL classifier (review S-4) resolves the structured-vs-
	// message tie over the SAME tables pkg/credclass holds — one
	// vocabulary, one decision, shared with the Anthropic lane. The
	// boolean form below (402 on the status alone, then the three field
	// checks in order) is identical to it.
	return credclass.IsQuota(pe.StatusCode, pe.ErrorType, pe.ErrorCode, pe.Message)
}
