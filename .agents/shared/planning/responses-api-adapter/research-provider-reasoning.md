# Research: /v1/responses Upstream Protocol Adapter — Provider Wire Layer, Reasoning Machinery, Proxy Adapters, SSE/Error/Usage Seams

Commission: wi-ac82df5d (feature/responses-api-adapter). Base: `latest` @ 298d1c7 (worktree
`llm-supervisor-proxy-wt-responses-api-adapter`). All file:line citations verified against THIS worktree.
Scope of this document: provider wire layer, existing reasoning machinery, proxy adapters, SSE/error/usage seams.

Prior plans consulted (verified against code, noted inline):
- `.agents/shared/planning/minimax-reasoning-details/plan-overview.md` (D1 typed transport, D2 provider-level extraction, single-winner rule)
- `.agents/shared/planning/real-streaming-default/technical-analysis.md` (relay loop, thinkingSink invariant)
- `.agents/shared/planning/opencode-go-provider/design-note.md` (flavour-flag construction pattern)
- `.agents/shared/planning/secondary-upstream-model/plan-overview.md` (the "SECONDARY upstream binding" the `api_type` flag attaches to)

`.agents/shared/context.md` in this worktree is STALE (last updated 2026-08-28, db-cache-layer Phase 1).
Nothing in it is binding for this commission.

---

## 1. PROVIDER INTERFACE — `pkg/providers/interface.go`

The `Provider` interface (interface.go:13-26), 4 methods:

```go
type Provider interface {
    Name() string                                                                    // :15
    ChatCompletion(ctx, req *ChatCompletionRequest) (*ChatCompletionResponse, error) // :18
    StreamChatCompletion(ctx, req *ChatCompletionRequest) (<-chan StreamEvent, error)// :22
    IsRetryable(err error) bool                                                      // :25
}
```

ALL request/response types are defined in **`pkg/providers`** (NOT pkg/proxy):

| Type | Lines | Notes |
|---|---|---|
| `ChatCompletionRequest` | :29-50 | OpenAI-compatible; `Extra map[string]interface{}` :44; typed `ReasoningSplit *bool` :49 (D1, omitempty) |
| `ReasoningDetailEntry` | :59-65 | Local mirror of MiniMax `reasoning_details` entry (Type/ID/Format/Index/Text). Deliberately NOT imported from translator — R3 forbids pkg/providers depending on pkg/proxy/translator (comment :53-58); provider→translator import is HELPER-ONLY (openai.go:20-31) |
| `ChatMessage` | :68-82 | `Content interface{}` (string or []ContentPart) :70; `ToolCalls` :72; `ToolCallID` :73; `ReasoningContent string` :74 (DeepSeek-style); `ReasoningDetails []ReasoningDetailEntry` :81 (request-side carry, NOT on StreamEvent — D2, comment :76-80) |
| `Tool` / `ToolFunction` | :85-95 | function defs |
| `ToolCall` / `ToolCallFunction` | :98-109 | `Index int` :99 (streaming deltas), `ID`, `Type`, `Function.Name/Arguments` (Arguments is a JSON **string** :108) |
| `ContentPart` / `ImageURL` | :112-122 | multimodal |
| `ChatCompletionResponse` | :125-132 | ID/Object/Created/Model/Choices/Usage |
| `Choice` | :135-140 | `Message *ChatMessage` (non-stream) + `Delta *ChatMessage` (stream) in ONE struct |
| `Usage` | :143-147 | PromptTokens/CompletionTokens/TotalTokens — the ONLY internal usage shape |
| `StreamEvent` | :150-158 | Normalized stream event: `Type` ∈ {"content","tool_call","thinking","done","error"} :151; Content :152; ReasoningContent :153; ToolCalls :154; FinishReason :155; Error :156; full `Response *ChatCompletionResponse` for done :157 |
| `ProviderError` | :179-190 | Provider/StatusCode/Message/Retryable/BufferID + additive RetryAfter/ErrorType/ErrorCode :187-189 (fed by handleError; consumed by classifiers) |

Classifiers delegating to pkg/credclass (leaf package): `IsRateLimitError` :233-247, `IsQuotaError` :460-477, `ClassifyQuotaBody` :357-366. Retryability is a **status-set** decision (see §7).

A `responses` api_type can ride the SAME interface: a Responses-speaking provider would still emit `ChatCompletionRequest`→`StreamEvent`/`ChatCompletionResponse` — translation happens **inside** the provider impl (D2 precedent).

---

## 2. OPENAI PROVIDER — `pkg/providers/openai.go` (1133 lines)

**URL composition — baseURL is used verbatim, path APPENDED in-code:**
- Non-stream: `http.NewRequestWithContext(ctx, "POST", p.baseURL+"/chat/completions", …)` — **openai.go:126**. The literal `"/chat/completions"` is hardcoded at the call site; `baseURL` is stored as-is (:37, default `https://api.openai.com/v1` when empty, :67-70). Credential `base_url` values must therefore already end in `/v1` (same convention as the imggen 9router POK note).
- Stream: identical append `p.baseURL+"/chat/completions"` — **openai.go:221**.
- A `/v1/responses` adapter appends a DIFFERENT literal path (e.g. `p.baseURL+"/responses"`) at the equivalent site; no path rewriting exists elsewhere.

**Headers — `setHeaders` (openai.go:288-299):** `Content-Type: application/json` :289; `Authorization: Bearer <apiKey>` :290; OpenCode attribution (kind-checked) :291-298 — `x-opencode-session` ONLY when `openCodeGo` flag + non-empty SessionID :292-294; `User-Agent` override :295-297. `SetSessionAttribution` :104-110 is a kind-checked no-op for non-OpenCode flavours. All other providers ship Go's default UA.

**Non-stream `ChatCompletion` (openai.go:118-210):** force `Stream=false` :119 → marshal :121 → POST :126 → headers :131 → `client.Do` :133 (client timeout 5min :74-76) → network err → `ProviderError{Retryable: isNetworkError(err)}` :140-144 → `resp.StatusCode >= 400` → `p.handleError(resp, req)` :150 → `json.NewDecoder(resp.Body).Decode(&result)` :153-156 → optional tool-call repair via `p.repairer.RepairToolCallsData` :158-188 → reasoning extraction loop over choices :202-207 calling `populateReasoningFromDetails` (:919, single-winner rule: details win, RC preserved when absent; ReasoningDetails nilled for omitempty — comment :190-201).

**Stream `StreamChatCompletion` (openai.go:213-256):** force `Stream=true` :214 → POST :221 → headers :226 → `>=400` → `handleError` :241-244 → `eventCh := make(chan StreamEvent, 100)` :246 → goroutine `p.processStream(resp.Body, eventCh)` :248-253.

**`processStream` (openai.go:379-712) — the SSE parser:**
- `bufio.Scanner` 10MB max line :380-381.
- State: `lastResponse *ChatCompletionResponse` :383; `lastStreamUsage Usage{}` :395 (F12 last-wins across ALL chunks — usage may ride finish chunk, trailing usage-only chunk with `choices:[]`, or both); `accumulatedToolCalls map[int]*ToolCall` :398; `argumentsBuilders map[int]*strings.Builder` :399; `streamReasoningLastIssued map[int]string` :411 (W4 cross-chunk dedup).
- `sendDoneEvent` :415-515: applies last-wins usage :420-422; assembles accumulated tool calls into `Message.ToolCalls` (sorted slice by index) :424-453; runs stream-side tool repair :456-482; emits `StreamEvent{Type:"done", Response, FinishReason}` :490-494; degenerate usage-only done (nil Choices, synthetic `{Object:"chat.completion",Usage}`) :495-509; bare done :510-514.
- Loop :517-685: skip empty :520-523; ONLY `data:` lines processed :525-532 (**no `event:` field parsing — the OpenAI lane ignores SSE event names entirely**); `[DONE]` → sendDoneEvent+return :534-538; chunk unmarshal → error event on failure :540-547; F12 usage capture :549-556; content delta (`choice.Delta.Content.(string)`) :559-568; reasoning_details path :569-625 (`extractReasoningDetailsByChoiceForStream` :584 → ONE thinking event per entry, presence-based single-winner, cross-chunk suffix dedup :598-625); DeepSeek `reasoning_content` fallback :626-631 (`extractReasoningContent` :757-772 re-parses raw chunk JSON); tool_call deltas accumulate :632-665 + immediate `StreamEvent{Type:"tool_call", ToolCalls: choice.Delta.ToolCalls}` passthrough :661-664; finish_reason chunk → `lastResponse = &chunk` :667-683.
- Post-loop: scanner error → error event :687-693; **stream without `[DONE]` but with finish_reason → treated complete** (MiniMax tolerance) :695-703; neither → `error "stream ended without [DONE] marker"` :705-711.

**`handleError` (openai.go:310-367):** body limit 10MB :312; decodes `{error:{message,type,code}}` :314-321 (json.Unmarshal best-effort :321); message fallback = raw body :323-326; retryable = **429 or 500/502/503/504 only** :329-335; ErrorType/ErrorCode wired :337-345; 429 path parses `Retry-After` header (`parseRetryAfter` :730-753, negatives clamped to 0) :352-354; optional buffer-save of the request JSON :356-364.

A Responses upstream's failure shapes (`response.failed` event payloads; non-stream `{"error": {...}}` / 4xx with `{"error":{"code","message"}}`) must be decoded into this same `*ProviderError` — the classification layer (§7) and the observability envelope both consume `ProviderError` fields, never raw bodies.

---

## 3. FACTORY — `pkg/providers/factory.go`

`NewProvider(providerType, apiKey, baseURL string)` — **factory.go:52-166**. Every OpenAI-compatible provider constructs the SAME `OpenAIProvider` with only a default-baseURL difference and optional flavour flags:

- openai :54-55, azure :85-88 (no default), zhipu :62-67, zai :68-73, minimax :74-79, grok :89-94, deepseek :95-100 (default `https://api.deepseek.com` — note NO `/v1`, appended paths still work), lightllm :136-146 (`http://localhost:4001`), openrouter :147-154.
- **Flavour-flag precedent (the direct template for an `api_type` variant):** `ProviderOpencode` :101-119 sets `p.openCodeZen = true`; `ProviderOpencodeGo` :120-135 sets `p.openCodeGo = true` (default `OpenCodeGoDefaultBaseURL` :130-132). Flags are struct fields read only by the kind-checked attribution seam (openai.go:44-63, :104-110).
- Not-implemented identities (errors): anthropic :56-58, gemini :59-61, 9router :80-84, typesafe :155-162 — each carries a scope rationale comment.
- `IsProviderSupported` :169-176; FE metadata `providerMetadataMap` :195-314; `GetProviderTypes` :334-366 (the GET /fe/api/providers dropdown list).

**Where `api_type='responses'` slots in:**
1. Config side: the flag belongs on the **secondary upstream binding** — `ModelConfig.SecondaryUpstreamModel` exists today at pkg/models/config.go:389 (sibling fields: `Internal` :358, `InternalBaseURL` :359, `InternalModel` :360; `Kind` discriminator :403). A new `SecondaryUpstreamAPIType string` sibling (default `"chat_completions"`) follows the `Kind`/`SecondaryUpstreamModel` additive pattern.
2. Runtime: the internal executor builds the provider at the **`newProviderClient` seam — race_executor.go:45** (`var newProviderClient = providers.NewProvider`; package-global var, stubbed by ~10 test files). The seam is called with `(resolved.Provider, resolved.APIKey, resolved.BaseURL)` at **race_executor.go:614** (race path) and `providers.NewProvider` directly at **internal_handler.go:378** (Anthropic-internal retry lane). The secondary-model branch resolves `internalModel = modelConfig.SecondaryUpstreamModel` at **race_executor.go:539-564** (event `race_secondary_model_used` :551-560) — an `api_type` read of `modelConfig.SecondaryUpstreamAPIType` slots right there, passed into provider construction/consumption.
3. Alternative: a factory branch `ProviderOpenAIResponses` returning a provider that speaks `/responses` while keeping the `Provider` interface (D2) — zero coordinator changes, because the coordinator only knows `Provider`.

---

## 4. REASONING MACHINERY

### Internal message-type representation (typed)
- Request-side: `providers.ChatMessage.ReasoningContent string` (interface.go:74) + `ReasoningDetails []ReasoningDetailEntry` (interface.go:81) + top-level `ChatCompletionRequest.ReasoningSplit *bool` (interface.go:49). `StreamEvent` deliberately carries ONLY `ReasoningContent` (interface.go:153; D2 — details are unfolded to per-entry thinking events by the parser, interface.go:76-80).
- Store-side: `store.Message.Thinking string` (pkg/store/memory.go:99-104, field :103 "For reasoning_content"); `store.ToolCall` :93-97; `store.Usage` :107-111. Accumulation: `ResponseState.thinkingBuilder` (adapter.go:100-121) → `ToAssistantMessage` :139-149; race path accumulates via `extractStreamChunkContent` (handler_helpers.go:500-543: `reasoning_content` > `reasoning` > `thinking` priority) and persists in `finalizeSuccess` (handler_finalize.go:15-44, assistant msg :20-24).

### Client→upstream (request side)
- **Anthropic lane:** `translator/request.go` `TranslateRequest` :14 → `translateContentBlock` — **`case "thinking": return nil` — thinking blocks are DROPPED** on the OpenAI request conversion (request.go:554-556; block-type allowlist "text|tool_result|thinking" at :188, :233). `ThinkingConfig` (`{"type":"enabled","budget_tokens":N}`, types.go:32-35) is parsed but not forwarded as any OpenAI field.
- **MiniMax lane (the reasoning-translation precedent):** gate at race_executor.go:650-664 — `(interleaved || translator.HasReasoningContent(bodyMap)) && raceIntProviderIsMiniMax(cfg, req.modelID)` (provider check :82) → `translator.TranslateRequestBody(bodyMap)` :661 → typed setter `providerReq.ReasoningSplit = &t` :687-690 (REQUIRED because `convertToProviderRequest` does not propagate top-level reasoning_split, :676-681). Translator (minimax.go): `ReasoningDetail` struct :27-33; wire consts `ReasoningTextType="reasoning.text"` :39, format :43, id prefix :48; `TranslateMessagesReasoning` :105-133 (strip-and-replace `messages[i].reasoning_content` → one-entry `reasoning_details`, monotonic per-message counter); `InjectReasoningSplit` :163; `HasReasoningContent` :188. Map→struct hydration carries details through `ChatMessage.ReasoningDetails` (D1; pinned by interface_test.go:71 TestChatMessage_MiniMaxShapeRoundTrip).

### Upstream→client (response side)
- **Typed internal paths (D2):** `pkg/providers/openai.go` extracts at the parser (stream: per-entry `thinking` events openai.go:569-631; non-stream: `populateReasoningFromDetails` :919 via :202-207). Single-winner rule: `reasoning_details` present ⇒ wins over `reasoning_content` (openai.go:190-201; W4 cross-chunk dedup :598-625 mirroring the external translator `minimax_stream.go` `StreamTranslator.lastIssued`).
- **Anthropic clients:** `translator/response.go` `extractContentFromOpenAIMessage` :114-136 — `reasoning_content` (and `provider_specific_fields.reasoning_content` :124-128) becomes a `{"type":"thinking","thinking":...}` ContentBlock; tool_calls → `tool_use` blocks :172-193; `TranslateNonStreamResponse` :11 assembles `AnthropicResponse`. Streaming: `IncrementalStreamTranslator` (incremental_stream.go:68 `NewIncrementalStreamTranslator`, :82 `newStreamState`) — delta `reasoning_content`/`thinking` keys → `thinking_delta` (incremental_stream.go:235-242); emits the full Anthropic event set (`formatMessageStartEvent` :450, message_delta :479, message_stop :494); Finalize always emits message_stop (:1811-1815 call site handler_anthropic.go).
- **thinkingSink invariant** (internal handler): thinking bytes must NEVER be written to the client ResponseWriter on the internal lane — declared internal_handler.go:32-41, capture-only side channel :98-100, enforced at the `case "thinking"` arm :379-396 (verified via real-streaming-default technical-analysis.md §Context items 4; the file still carries the same structure).

### Multi-turn survival today
Reasoning continuity across turns is **client-owned, not proxy-owned**:
- OpenAI lane: a client that echoes `reasoning_content` back inside `messages` gets it parsed into the STORE (adapter_helpers.go:69-71 in `parseOpenAIMessages`) and, on MiniMax, re-translated upstream by the gate above (race_executor.go:650). The proxy itself never re-injects reasoning into a fresh upstream request; there is no reasoning cache/key store.
- Anthropic lane: returned `thinking` blocks that the client sends back are **silently dropped** on request conversion (request.go:554-556) — Anthropic interleaved-thinking continuity across tool loops does NOT survive today (each request reaches upstream thinking-less).
- Implication for `/v1/responses`: Responses carries reasoning via encrypted/`reasoning` output items and `previous_response_id` continuity. Today's machinery preserves only the text channel (`reasoning_content`/`thinking` strings); any item-id or encrypted-content continuity has NO existing carrier — the adapter must either drop it (match current thinking-block-drop behavior) or add a typed field on the model of `ReasoningSplit` (interface.go:49 precedent).

---

## 5. PROXY ADAPTERS — `pkg/proxy/adapter.go`

`ProtocolAdapter` interface (**adapter.go:26-56**): `Protocol()` :28, `ParseRequest(r) (body map, meta *RequestMetadata, err)` :34, `ToUpstreamRequest(body) ([]byte, error)` :38, `ToStoreMessages(body) []store.Message` :41, `ExtractUpstreamModel(body) string` :44, `IsStream(body) bool` :47, plus embedded `ResponseWriter` :52 and `ErrorWriter` :55. `ResponseWriter` (:67-81): `WriteNonStreamResponse(w, openaiResponse []byte)` :70 (input is OpenAI-format bytes), `WriteStreamEvent(w, openaiChunk []byte)` :74, `WriteStreamDone` :77, `SetStreamHeaders` :80. `ErrorWriter` (:84-90): `WriteError(w, errorType, message, statusCode)` :86, `WriteStreamError` :89. `RequestMetadata` :59-64. `ResponseState` :100-136 + `ResponseExtractor` :157-220 (ExtractFromNonStream :160-205; ExtractFromStreamDelta :208-220).

**OpenAIAdapter** (adapter_openai.go:18-176): pure passthrough — `ToUpstreamRequest` = `json.Marshal(body)` :63-66; `WriteStreamEvent` emits `data: %s\n` + flush :95-102; `WriteStreamDone` `data: [DONE]\n\n` :104-110; `SetStreamHeaders` text/event-stream + `Cache-Control: no-cache, no-transform` (Cloudflare 524 defense) :112-120; `WriteError` :126-136 (OpenAI envelope: `{"error":{"type","message"}}`, NO root-level type); `WriteStreamErrorWithCode` :143-159; `WriteErrorWithCode` :162+.

**AnthropicAdapter** (adapter_anthropic.go:27-334): `ToUpstreamRequest` :85-101 re-hydrates `translator.AnthropicRequest` and calls `translator.TranslateRequest` :98; `ToStoreMessages` :103-123 (+ system message prepend :115-120); `WriteNonStreamResponse` :141-152 → `translator.TranslateNonStreamResponse` :143; `WriteStreamEvent` :154-162 is BUFFERED-ONLY (returns error "streaming requires buffered translation"); `WriteStreamEventLive` :179-187 forwards pre-translated Anthropic events (the handler owns the translator); `WriteStreamDone` :189-196 (`event: message_stop`); `WriteError` :212, `WriteStreamErrorWithCode` :234, `validateAnthropicAdapterRequest` :288.

**Selection point — there is NO adapter registry.** Grep-verified: `NewOpenAIAdapter()`/`NewAnthropicAdapter()` have ZERO production construction sites. The two client lanes are selected by ROUTE, not by adapter:
- `/v1/chat/completions` → `Handler.HandleChatCompletions` (**handler.go:661**): OpenAI clients are proxied raw (the race coordinator ships the raw body; upstream OpenAI SSE is relayed verbatim by `streamResult`).
- `/v1/messages` → `Handler.HandleAnthropicMessages` (**handler_anthropic.go:91**): the handler + translator package do the translation inline; `doAnthropicInternalRequest` drives typed internal requests.
- The only production `ProtocolAdapter` use is store-message parsing: `NewOpenAIAdapter().ToStoreMessages(requestBody)` (handler_functions.go:107; convention comment handler_helpers.go:327-336 — production MUST call it rather than re-implement).

**Where a ResponsesAdapter is selected / what it implements:** the natural selection point is a THIRD route/dispatch branch (by `api_type` on the resolved secondary binding), because the existing two lanes are route-keyed, not interface-keyed. A `ResponsesAdapter` would implement `ProtocolAdapter` (ParseRequest for Chat-Completions clients is passthrough-identical to OpenAIAdapter; ToUpstreamRequest becomes the CC→Responses request translation) **plus** the response side: WriteNonStreamResponse (Responses JSON → CC JSON), WriteStreamEvent/WriteStreamDone (Responses SSE → CC SSE), WriteError/WriteStreamError (Responses `response.failed`/`error` → CC envelope). If the D2 provider-internal route is chosen instead (§3 option 3), the adapter-level work shrinks to response-shape only, because `StreamEvent`/`ChatCompletionResponse` are already CC-shaped.

---

## 6. SSE SEAM

**Upstream parse → internal buffer (typed path):** `handleInternalStream` (race_executor.go:863-1196) consumes `Provider.StreamChatCompletion` events and BUILDS OpenAI SSE lines into the winner's `streamBuffer`:
- content chunks :925-975 (first chunk carries `role:"assistant"` :930-947; later chunks omit role entirely :948-965); every line runs the normalizer registry `normalizers.NormalizeWithContextAndName` :968-971 before buffering.
- tool_call chunks :977-1052 — deltas re-emitted with the provider's own `index` (:984-992, with a position-based fallback for index-0-no-id), then processed through `toolcall.ToolCallBuffer.ProcessChunk` :1040-1044 (integrated repair).
- thinking chunks :1054-1080 — `delta.reasoning_content` only.
- done :1082-1156 — flushes tool buffer :1084-1098; emits the finish_reason chunk (`delta:{}` + `finish_reason`, validated against {stop,tool_calls,length,content_filter} :1109-1113) :1115-1128; **injects `usage` into the final chunk** :1130-1145; writes `data: [DONE]\n` :1153-1156; tokenizer fallback when no usage :1158-1180.
- error event :1184-1190 → returned as Go error (buffer closed with error by the caller).

**Buffer:** `pkg/proxy/stream_buffer.go` — `Add` :113 / `AddContent` :161 / `GetChunksFrom` :248 / `Prune` :298 / `NotifyCh` :352 / `Done` :362 / `Err` :372 / `GetAllRawBytesOnce` :213. Chunks are RAW `data: {...}\n` strings — the buffer is protocol-opaque but the content is CC-shaped by construction.

**Client-facing relay (OpenAI lane):** `Handler.streamResult` (**handler.go:1619+**) — no SSE re-parsing at all: it writes buffered chunks verbatim under `rc.writeMu` (:1664-1691 first pass, :1722-1737 live loop on `buffer.NotifyCh()`), applies the group `sseMasker` (model-field masking, per-complete-event :1651-1660), extracts client-visible content for the request log (`extractStreamChunkContent` :1671-1674), sets `streamingNonRetryable` on first successful write :1676-1687. **There is NO event-name routing on this lane** — `[DONE]` and everything else is just bytes.

**Event-name routing exists ONLY on the Anthropic lane:** live mode `handleAnthropicLiveStreamResponse` (handler_anthropic.go:1696-1815) scans upstream lines, drops non-`data:` framing (review-fix #5 :1735-1758), feeds `data:` lines to `IncrementalStreamTranslator.ProcessChunk` :1760, and writes the emitted `event: message_start/content_block_*/...` events :1790-1802; Finalize emits block-stops + message_stop :1811-1815. The typed Anthropic event vocabulary lives in translator/types.go:113-157 (`EventMessageStart`… `ContentDelta{thinking_delta}` :146-157).

**Where a Responses-SSE→CC-SSE translator hooks in:**
- Provider-internal route (recommended by the D2 precedent): inside a Responses `processStream` equivalent — parse Responses events (`response.output_text.delta`, `response.output_item.added`, `response.function_call_arguments.delta`, `response.completed`, `response.failed`, `response.error`) and emit the SAME `StreamEvent` vocabulary (content/tool_call/thinking/done) that `handleInternalStream` already renders into CC SSE. Then `handleInternalStream`, the buffer, `streamResult`, the masker and the log accumulators all work unchanged.
- Line-level alternative: a new normalizer in `pkg/proxy/normalizers` (registry interface.go:19-36 — `Normalize(line []byte, ctx)` per data-line) — but normalizers are line-local shape-fixers (empty_role, split_concatenated, tool_call_index, tool_call_repair), not protocol translators; a CC↔Responses translation is too stateful for that seam except for tiny fixes.
- Client-side delta shapes the relay/accumulator already understands: `delta.content` (handler_helpers.go:518-524), `delta.reasoning_content|reasoning|thinking` (:525-543), `delta.tool_calls[].{index,id,type,function}` (:546-570). Any CC-facing output must use exactly these keys.

---

## 7. ERROR PATH

**Non-stream surface:** `handleNonStreamResult` (handler.go:2085-2214) — buffer error → **502** `models.NewOpenAIError(models.ErrorTypeUpstreamError, …)` :2096-2110; success → strip SSE prefixes from buffered chunks :2113-2129 → 200 + body (group model-field patch :2135-2146).

**The v208 upstream-error passthrough (2026-11-23 commission):**
- `sendErrorUpstream` (**handler.go:623-627**) — JSON error carrying the UPSTREAM's own `upstream_error_type`/`upstream_error_code` in addition to the proxy-derived type/code; built by `models.NewOpenAIErrorWithUpstream` (pkg/models/errors.go:104; plain `NewOpenAIError` :77). Fields omitted when no upstream envelope (comment :612-622).
- `sendSSEErrorUpstream` (**handler.go:650-658**) — the post-commit path: 200+SSE already sent, failure delivered INSIDE the stream as a `data: {error…}` event (comment :637-649 documents the 2026-11-23 incident shape).
- Pinned by upstream_error_observability_test.go: P1 upstream type/code carried :9-11/:393-395; P2 client wire byte-compat :12-14; P3 ASYNC error metering (row appears only after flush, with TRUE upstream status + MEMBER model id + fingerprint) :16-19; P4 fingerprint excludes message :20-21; P5 behavior preserved :22-24. Fault injection is local via the stub-provider seam :30-33.

**The advance-block rule (`memberAdvanceBlocked`):**
- `clientAttributableStatuses = {400, 413, 415, 422}` (**cred_failover_class.go:181-186**); 401/403 deliberately absent (rotate+advance per ruling #6 :178-180); 429 is limit-class (feeds skip cache).
- `memberAdvanceBlocked(fr failureReason)` (**cred_failover_class.go:202-210**): cancelled context → true :203-205; `reasonClassModelNotInPlan` → false :206-208 (the v209 carve-out); else status-in-set :209. NOT the complement of rotationEligible (5xx advances yet is rotation-ineligible — comment :137-141).
- Model-not-in-plan family: `notInPlanMarkers = {"isn't included in", "is not included in"}` :226; `isModelNotInPlanBody` (400-AND-gated) :233-244; error-shaped `isModelNotInPlanRejection` :251-264; byte-shaped adapter :266+. Classification vocabulary: `classifyCredFailure` :99-110 (quota BEFORE rate-limit), `rotationEligible` :167-169.
- Consumption sites: race_coordinator.go:891 (`hasAdvance && !memberAdvanceBlocked(failReason)`), handler.go:1367 (group re-entry gate), handler_anthropic.go:808/:863. Predicate split documented :113-141.

**Where Responses errors must map:** a Responses failure must arrive at classification as `*providers.ProviderError` with StatusCode + Message (+ ErrorType/ErrorCode when the body carries them, interface.go:187-189) — i.e., the Responses provider's `handleError`-equivalent must translate BOTH the non-stream `{"error":{...}}` body AND the in-stream `response.failed`/`response.error` event payloads (their `params.error`/`code`/`message`) into that struct. CAUTION: the OpenAI `handleError` decode branch (openai.go:314-321) reads the CC error shape only; the Responses decode needs its own branch, and the `isModelNotInPlanBody`/vocabulary checks run over `ProviderError.Message` (which for non-CC shapes is the RAW body, :246-250) so message-carried classification keeps working. In-stream `response.failed` after content started = the sendSSEErrorUpstream shape (200 already committed; error event inside the stream, handler.go:637-649); before first byte = normal HTTP status path.

> **CORRECTION (2026-12-09, Approver iteration 001, Issue 5 — dated annotation; the research text above is left as-written):** the in-stream error path loses the typed error BEFORE classification. `race_executor.go:1184-1190` handles the `StreamEvent{Type:"error"}` arm with `fmt.Errorf("provider stream error: %s", errMsg)` — **no `%w`, and the `*ProviderError` value itself is discarded** (only its `Error()` string survives). Downstream, `errors.As` fails, `classifyAttemptFailure` (`race_reason.go:179-230`) cannot recover the status, and `parseUpstreamReturnedStatus` (`:275-299`) parses 0 — so a 400-class in-stream failure is **neither advance-blocked nor rotation-eligible**. Fix (plan touch #4, T1.19b): preserve the typed `*ProviderError` on the responses lane — `%w` wrap or typed pass-through through the channel — pinned by `TestResponsesLane_InStream400_IsAdvanceBlocked`.

---

## 8. USAGE

**Internal shape:** `providers.Usage` {prompt_tokens/completion_tokens/total_tokens} (interface.go:143-147); race-side `TokenUsage` (race_request.go:34-38) held on `upstreamRequest.usage` :129 via `SetUsage`/`GetUsage` :334-347; store `store.Usage` (memory.go:107-111) onto `RequestLog.Usage`.

**Extraction sites:**
- Typed stream: done-event usage → final chunk `usage` key **race_executor.go:1130-1145** + `upstreamReq.SetUsage` :1140-1144; tokenizer fallback (prompt from rawBody, completion from buffered chunks) :1158-1180 (`token.FallbackEnabled()` gate).
- Typed non-stream: provider decodes into `ChatCompletionResponse.Usage` (openai.go:154); the race non-stream path re-extracts from the final JSON map — **handler.go:2162-2177** (`usage` map → prompt/completion/total) + tokenizer fallback :2180-2207.
- Raw-SSE extractor: `extractUsageFromSSEChunk` (**race_executor.go:1395-1450**) — the F12 twin referenced by openai.go:394 ("The raw-SSE twin of this guard lives in pkg/proxy/race_executor.go:extractUsageFromSSEChunk").
- Anthropic translation: `UsageInfo{input_tokens,output_tokens,cache_creation_input_tokens,cache_read_input_tokens}` (translator/types.go:99-104); `translateUsage` (response.go:97-112) maps OpenAI→Anthropic usage; streaming usage rides `message_delta` (incremental_stream_test.go:455 pins UsageInjection).

**Responses usage mapping:** Responses reports `input_tokens`/`output_tokens` (+ `input_tokens_details.cached_tokens`, `output_tokens_details.reasoning_tokens`, `total_tokens`). The minimal mapping is input→PromptTokens, output→CompletionTokens at the provider decode (the ONE internal Usage shape cannot hold the detail sub-objects — interface.go:143-147; the Anthropic lane's richer `UsageInfo` shows what an additive extension looks like if detail tokens must survive). Metering/persistence then flows through the existing sites unchanged (SetUsage / final-chunk injection / handleNonStreamResult map extraction / store.Usage) — but note handleNonStreamResult's map extraction reads `prompt_tokens`/`completion_tokens` keys only (handler.go:2167-2175), so the provider must emit CC-keyed usage in the translated response, not Responses keys.

---

## 9. TOOL CALLS

**Typed representation:** `providers.ToolCall{Index int, ID, Type, Function{Name, Arguments string}}` (interface.go:98-109; Arguments is a JSON-encoded STRING).

**Non-stream:** upstream tool_calls decoded into `Choice.Message.ToolCalls`; repair pass (openai.go:158-188); store extraction `ResponseExtractor.ExtractFromNonStream` (adapter.go:188-202) → `store.ToolCall` (memory.go:93-97).

**Streaming:** upstream emits index-keyed deltas; openai.go accumulates `accumulatedToolCalls` + `argumentsBuilders` keyed by index (:398-399, :632-665) and reassembles them into the final done-response `Message.ToolCalls` (sorted by index, :424-453). The executor forwards deltas verbatim as `delta.tool_calls` entries (race_executor.go:977-1052) — with the provider's OWN index preserved (:984-992) — and passes each normalized line through **`pkg/toolcall.ToolCallBuffer`** (buffer.go:46; `ProcessChunk` :102; per-call completion check `isCompleteLocked` :250; `emitToolCall` :267; `Flush` :320; integrated repair via `NewToolCallBufferWithRepair` :87; stats :357). Client-visible accumulation: `extractStreamChunkContent` (handler_helpers.go:546-570; missing index → WARN + default 0 :553-558; per-index `strings.Builder` args, memory-trap-safe). Stateful index normalization precedent: `normalizers.NormalizeContext.ToolCallIndex` / `SeenToolCallIDs` (normalizers/interface.go:6-16) + `tool_call_index.go` normalizer.

**What a Responses function_call stream must produce:** Responses streams `response.output_item.added` (item of `type:"function_call"`, carrying `item_id`/`call_id`/`name`), then `response.function_call_arguments.delta` events keyed by `item_id` (optionally `output_index`), then `.done` and `output_item.done`. To fit the existing pipeline the translator must:
1. assign a monotonic OpenAI positional `index` per item_id on first sight (OpenAI's index is positional; Responses keys by item_id — the normalizer `SeenToolCallIDs` map is the in-tree precedent for exactly this id→index assignment),
2. emit a CC delta `{"tool_calls":[{"index":N,"id":call_id,"type":"function","function":{"name":name,"arguments":""}}]}` on the added event (id+name must ride the FIRST delta — openai.go accumulates ID only when non-empty :645-647, name when non-empty :650-652),
3. emit subsequent `{"index":N,"function":{"arguments":<delta>}}` chunks (arguments concatenated verbatim; kept a JSON string),
4. ensure the done-response assembles `Message.ToolCalls` with the full argument string (openai.go:424-453 handles this once deltas flow; toolrepair runs at done :456-482 and via ToolCallBuffer.Flush :1084-1098).

---

## 10. TESTS — existing files & patterns to follow

**pkg/providers (unit, stdlib `testing` + `httptest`, no gomock):**
- factory_test.go:7-59 (construction + FE list), :140 ProviderError.
- interface_test.go:16 (CC shape round-trip byte-identical), :71 (MiniMax shape), :117 (ReasoningSplit nil-vs-false), :159 (StreamEvent carries no details — D2 pin).
- interface_quota_test.go:25/103/132/198 (quota vocabulary + `TestQuotaVocabulary_IsLocked` pin — vocabulary changes must update the pin in the same change, interface.go:309-312).
- lightllm_test.go:74/155/206 — the closest template for a NEW provider with httptest mock upstream (success :74, error-envelope :155, stream :206, metadata constant :304).
- openai_reasoning_test.go — httptest server returning a canned `ChatCompletionResponse` (:233-258), `NewOpenAIProvider("k", server.URL)` :260, assert typed fields (:268-273); stream variants :427/:457. THIS is the harness for Responses non-stream/SSE translation tests.

**pkg/proxy (integration via stub-provider seam):**
- The package-global **`newProviderClient` seam (race_executor.go:45)** is the primary mock point: tests override it with a stub provider returning scripted errors/events (cache_layer_separation_test.go:419-423, cred_failover_layered_test.go:140-147, quota_mint_scope_test.go:153-158, group_fallback_part2_test.go:366-370, race_coordinator_credfailover_test.go:155-157). A Responses-lane test can either stub the provider (if the translation lives inside the provider) or point `newProviderClient` at a real `OpenAIProvider` against an httptest server emitting Responses SSE (if the translation lives above).
- Adapter tests: adapter_test.go:605+ (OpenAIAdapter unit), adapter_anthropic_test.go (14+ unit tests over ParseRequest/ToUpstreamRequest/Write*).
- Race/coordinator: race_coordinator_test.go (spawn helpers :1126/:1234, secondary flag :1290-1300), handler_lb_phase5_test.go:837-968 (modelTypeSecond + fallback spawn matrix), race_executor_test.go, race_minimax_body_gate_test.go (translator-gate e2e), race_interleaved_*.go.
- Streaming golden/parity: real_streaming_golden_test.go, real_streaming_parity_test.go, real_streaming_firstbyte_test.go (the buffer→relay parity harness — the right place for SSE-shape pins of the new adapter).
- Error/observability: upstream_error_observability_test.go (envelope + async metering pins), model_not_in_plan_repro_test.go (:51-55 traces the full classification chain; :733-796 the memberAdvanceBlocked matrix), race_reason_test.go:676-714.
- Tool call: tool_repair_test.go, pkg/toolcall/buffer_test.go + buffer_minimax_test.go.
- Normalizers: pkg/proxy/normalizers/normalizers_test.go + registry_config_test.go.

Naming convention: table-driven `TestX_Scenario_Expectation`; pins assert exact wire bytes where protocol fidelity matters (interface_test.go:16, upstream_error_observability_test.go P2).

---

## Cross-cutting notes for the planner

1. **Two viable insertion depths.** (a) Provider-internal (D2 precedent): a Responses-speaking provider implementing the existing `Provider` interface — request translation, SSE→StreamEvent, error→ProviderError, usage→Usage all inside `pkg/providers`; coordinator/executor/buffer/relay untouched; `api_type` read at the two construction seams (race_executor.go:614 via :45; internal_handler.go:378). (b) Adapter-level (`ProtocolAdapter`): heavier — must also replicate the raw-relay lane's behavior, and today's OpenAI lane never routes through `ProtocolAdapter` implementations in production (route-keyed lanes, §5), so a new registry/selection mechanism would be invented.
2. **Secondary binding is where the flag lives** (secondary-upstream-model plan; ModelConfig.SecondaryUpstreamModel config.go:389; consumed only when `req.UseSecondaryUpstream()` — race_coordinator.go:515-516 sets it on modelTypeSecond spawns, idle-triggered spawn at race_coordinator.go:971; resolution branch race_executor.go:539-564; primary path untouched).
3. **Reasoning continuity is the thinnest seam**: only string `reasoning_content`/`thinking` text survives today (§4); Anthropic thinking blocks are dropped client→upstream (request.go:554-556); no encrypted-content or item-id continuity carrier exists.
4. **Usage details**: the single internal `Usage` struct (interface.go:143-147) carries three ints — Responses' `*_tokens_details` sub-objects are dropped unless an additive typed extension is added (ReasoningSplit precedent shows the additive-field pattern is accepted).
5. **Error classification must stay reachable**: keep `ProviderError`-shaped errors (§7) or the whole failover/advance/metering machinery — quota vocabulary, memberAdvanceBlocked, upstream_error_type/code envelope, async meter — silently degrades to unclassified failures.
6. **SSE framing hygiene**: the OpenAI lane ignores `event:` lines upstream (openai.go:525-532) but Responses events are NAMED — the translation must be driven by the JSON `type` field of `data:` payloads (Responses has no `event:` lines; it is pure `data:` framing).
