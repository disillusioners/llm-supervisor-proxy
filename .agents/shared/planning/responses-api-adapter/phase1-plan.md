# Phase 1: Backend — `api_type` Flag End-to-End + `/v1/responses` Wire Adapter + Unit Tests

**Commission:** wi-ac82df5d · **Worktree:** `…-wt-responses-api-adapter` · **Base:** `latest@298d1c7a`
**Sources:** `research-backend-binding.md` (BB), `research-provider-reasoning.md` (PR), `research-frontend.md` (FE). Decisions by ID: `decisions.md` (D-1..D-11).

---

## Objective

Persist a per-model `api_type` on the **secondary upstream binding** and let that binding speak the OpenAI **`/v1/responses`** protocol — request translation, non-stream, SSE, errors, usage — entirely **inside** `pkg/providers` (D-2), selected at the executor construction seam (D-1) **only** when the secondary attempt is in play. With `api_type` absent or `chat_completions`, every existing path is byte-identical.

**This phase is the whole backend.** It is one lock-step unit: migration ↔ `ModelConfig` ↔ store (21→22 columns) ↔ admin DTO must move together, and the provider + executor seam are the new surface.

---

## Components (file:line in worktree)

### A. Flag persistence (backend-binding §1–§5, §8)

| Step | Component | Location | Change |
|------|-----------|----------|--------|
| A1 | **Migration 036 (sqlite up/down)** | new `pkg/store/database/migrations/sqlite/036_add_api_type.up.sql` / `.down.sql` | Up: `ALTER TABLE models ADD COLUMN api_type TEXT NOT NULL DEFAULT '';` (021 precedent, BB §2 lines 63-73). Down: `ALTER TABLE models DROP COLUMN api_type;` (031 down precedent — SQLite has no `IF EXISTS`, BB §2 line 68) |
| A2 | **Migration 036 (postgres up/down)** | new `pkg/store/database/migrations/postgres/036_add_api_type.up.sql` / `.down.sql` | Identical statements |
| A3 | **Migration registry (Amendment-1 trap)** | `pkg/store/database/migrate.go:24-109` (append after `:108`) | Append `{"036", "036_add_api_type.up"}` — **without this the SQL is silently inert** (BB §2 lines 58-61; 7 documented occurrences) |
| A4 | **`ModelConfig` field + constants** | `pkg/models/config.go:388-389` (sibling of `SecondaryUpstreamModel`); struct `:350-405` | Add `APIType string \`json:"api_type,omitempty"\``; consts `APITypeChatCompletions = "chat_completions"`, `APITypeResponses = "responses"`; helper `NormalizeAPIType(s) string` (""→chat_completions). Wire key `api_type` is binding (Go identifier per D-1/decisions.md) |
| A5 | **`Validate()` api_type gate** | `pkg/models/config.go:1129-1134` (adjacent to the secondary gate) | Rule (below) |
| A6 | **`ValidateKindRules` rejections** | `pkg/models/config.go:217`; image-gen `:260-261`, decision `:309-310`; group `pkg/models/group.go:78-79` | Reject any non-empty `api_type` on image-gen / decision / group (mirror the secondary-field rejections) |
| A7 | **Store-layer validation mirror** | `pkg/store/database/store.go:2089-2094` | Mirror A5 so direct store writes enforce the same rule (BB §3 line 104) |
| A8 | **`Copy()`** | `pkg/models/copy.go:140` (alongside `SecondaryUpstreamModel`) | Deep-copy carries `APIType` |

**Validation rule (D-1), stated once, cited everywhere:**
- Accepted values: `""` (absent / legacy), `"chat_completions"`, `"responses"`. **Unknown → reject.**
- `""` and `"chat_completions"` **normalize to chat-completions** (no wire change).
- `"responses"` **requires `secondary_upstream_model != ""`** → else reject `"api_type=responses requires secondary_upstream_model"`. (Because secondary already requires `internal=true`, the internal requirement is transitively enforced.)
- `"chat_completions"` with empty secondary is **accepted as harmless default** — required so the always-send FE (Phase 2) can save a plain chat model without a secondary.
- image-gen / decision / group: any non-empty `api_type` rejected (A6).

### B. Store plumbing — 21 → 22 columns (backend-binding §3, §10.2)

| Step | Component | Location | Change |
|------|-----------|----------|--------|
| B1 | `dbModelRow` | `store.go:522-556` (`SecondaryUpstreamModel` :543-544) | Add `APIType string` |
| B2 | `scanModelsContext` | `store.go:997-1072` (scan :1025, map :1048) | Add scan target + mapping |
| B3 | `dbModelRowToConfig` | `store.go:1371-1405` (:1388) | Map `APIType` |
| B4 | `getModelStrict` | `store.go:1411-1446` (:1434) | Add scan target |
| B5 | Full-row scans | `GetTruncateParams` / `GetFallbackChain` `store.go:1490+` | Grow scan list (not dummy scans — real rows) |
| B6 | `AddModel` | `store.go:1605-1702` (INSERT bind :1674; duplicate-check dummy scan :1636) | Bind `model.APIType`; **dummy scan 21 → 22** |
| B7 | `UpdateModel` | `store.go:1746-1844` (UPDATE exec :1820; exists-check dummy scan :1784) | Bind `model.APIType`; **dummy scan 21 → 22** |
| B8 | `RemoveModel` | `store.go:1854-1882+` (exists dummy scan :1862) | **Dummy scan 21 → 22** |
| B9 | Query builder | `querybuilder.go`: `InsertModel:92-126` (col list :97, `EXCLUDED` :115, sqlite :124); `UpdateModel:134-181` (`$16` :152 / `?` :175); selects `GetModelByID:192-213`, `GetModelByName:216-237`, `GetAllModels:240-261`, `GetEnabledModels:264-285` | Add `api_type` column to INSERT/UPDATE + wrap in `coalesce(api_type, '')` in all 4 selects (coalesce sites :200/:210/:224/:234/:248/:258/:272/:282) |
| B10 | Cache decorator | `pkg/modelscache/models.go` (BB §3 line 108) | **No change** — stores whole `ModelConfig` values; must not break strict-fill (BB §3 line 234) |

> **Failure mode to guard:** the THREE dummy scans (B6/B7/B8) are the single most error-prone touchpoint (BB §10.2). They must all grow to 22 together or AddModel/UpdateModel/RemoveModel fail at runtime with a scan/arg mismatch.

### C. Admin API (backend-binding §5)

| Step | Component | Location | Change |
|------|-----------|----------|--------|
| C1 | DTO `Model` | `pkg/ui/server.go:47-79` (`SecondaryUpstreamModel` :73) | Add `APIType string \`json:"api_type,omitempty"\`` |
| C2 | Decode hazard | `server.go:1067-1077` (POST), `:1611-1621` (PUT) | **No `DisallowUnknownFields`** — an absent DTO field silently drops the FE write (BB §5 lines 139-141). C1 is the fix |
| C3 | POST gate | `server.go:1259-1267` (secondary-requires-internal gate) | Add api_type gate (A5 rule) beside it |
| C4 | POST mapping | `server.go:1511-1531` (`SecondaryUpstreamModel` :1528) | Map `APIType: newModel.APIType` |
| C5 | PUT gate | `server.go:1817-1825` (updatedModel twin) | Add api_type gate |
| C6 | PUT mapping | `server.go:2037` | Map `APIType: updatedModel.APIType` |
| C7 | Copy mapping | `server.go:2303` | Carry `APIType` |
| C8 | `modelConfigToDTO` | `server.go:2285-2307` | Emit `APIType: mc.APIType` |
| C9 | GET | `server.go:1006-1065` (maps via `modelConfigToDTO` :1061) | No change once C8 emits |

### D. Responses provider — provider-internal translation (provider-reasoning §1–§9; D-2)

New files in `pkg/providers/` (no coordinator/executor/buffer/relay change — D-2):

| Step | File | Content |
|------|------|---------|
| D1 | new `responses.go` | `ResponsesProvider` implementing `Provider` (`interface.go:13-26`: `Name`, `ChatCompletion`, `StreamChatCompletion`, `IsRetryable`). Endpoint POST `{baseURL}/responses` — baseURL ends in `/v1` per credential convention (PR §2 line 56); path appended in-provider exactly as `openai.go:126`/`:221` append `/chat/completions` |
| D2 | new `responses.go` | **Request translation CC → Responses** (`buildResponsesRequest(req *ChatCompletionRequest)`, explicit allowlist body — do NOT forward the whole client map; the imagegen forced-field lesson) |
| D3 | new `responses_stream.go` | **SSE translation** Responses → `StreamEvent` (mirror `processStream` structure `openai.go:379-712`) |
| D4 | new `responses.go` | **Non-stream translation** Responses JSON → `ChatCompletionResponse` |
| D5 | new `responses.go` | **Error translation** → `*ProviderError` (D-9) |
| D6 | new `responses.go` | **Usage translation** → `providers.Usage` (D-6) |

**D2 — request translation, exact mapping (binding):**

| CC input | Responses output | Note |
|----------|------------------|------|
| leading `role:"system"` message(s) | `instructions` (joined `"\n\n"`, order preserved) | system+developer ordering: system → `instructions`; `developer`-role messages → `input` items `{role:"developer"}`, in position |
| `model` (= `req.Model`, the secondary model name) | `model` | `internalModel` already flows via `convertToProviderRequest` (`race_executor.go:666-670`) |
| text content part | `{type:"input_text", text}` | within a `message` item |
| `image_url` part | `{type:"input_image", image_url}` | `ContentPart`/`ImageURL` `interface.go:112-122` |
| assistant message text | `{type:"message", role:"assistant", content:[{type:"output_text", text}]}` | |
| **reasoning before assistant output (D-3)** | `{type:"reasoning", ...}` item emitted **BEFORE** the assistant output item it precedes | ordering is binding; encrypted_content carried when echoed |
| assistant `tool_calls[]` | `{type:"function_call", call_id, name, arguments}` items | |
| `role:"tool"` message with `ToolCallID` | `{type:"function_call_output", call_id, output}` | `ToolCallID` `interface.go:73` |
| `tools[{type:"function",function:{name,description,parameters}}]` | `[{type:"function", name, description, parameters}]` | **flatten** function fields to top level |
| `tool_choice` `"auto"|"none"|"required"` | same literal | |
| `tool_choice {type:"function",function:{name}}` | `{type:"function", name}` | flatten |
| `max_tokens` / `max_completion_tokens` | `max_output_tokens` | pick whichever present |
| `reasoning_effort` (in `Extra`, `interface.go:44` / `ReasoningSplit` precedent `:49`) | `reasoning:{effort:<v>}` **and** `include:["reasoning.encrypted_content"]` ("reasoning active" = effort present) | D-3 |
| `temperature`, `top_p`, `stream`, `metadata` (when present) | same keys | pass through |
| `store` | **`false` ALWAYS** | never `previous_response_id` |
| `n`, `logprobs`, `stream_options` (incl. `include_usage`) | **stripped** | usage still arrives on the terminal Responses event → mapped to the final CC chunk (D-6) |
| any other unknown top-level key | **not forwarded** (allowlist body) | avoid Responses 400s on junk |

**D3 — SSE translation, dispatch on the JSON `type` field (never on `event:` names — Responses is pure `data:` framing, PR cross-cutting note 6):**

| Responses event (`data` JSON `.type`) | Emit `StreamEvent` |
|---------------------------------------|--------------------|
| `response.output_text.delta` | `{Type:"content", Content:<delta>}` (first content event → the executor emits the CC role chunk, `race_executor.go:930-947`; provider must not double-emit role) |
| `response.reasoning_summary_text.delta` / `response.reasoning_text.delta` | `{Type:"thinking", ReasoningContent:<delta>}` |
| `response.output_item.added` (item.type `function_call`) | assign monotonic positional `index` by `item_id`; `{Type:"tool_call", ToolCalls:[{Index,ID:call_id,Type:"function",Function:{Name:name,Arguments:""}}]}` — **id+name on the FIRST delta** (openai.go accumulates id only when non-empty :645-647, name :650-652) |
| `response.function_call_arguments.delta` | `{Type:"tool_call", ToolCalls:[{Index, Function:{Arguments:<delta>}}]}` (verbatim concat, JSON string) |
| `response.output_item.done` (reasoning item) | capture `encrypted_content` into the typed additive carrier (D-3) |
| `response.completed` | `{Type:"done", Response:<assembled ChatCompletionResponse>, FinishReason:"stop", Usage}` |
| `response.incomplete` | `{Type:"done", ..., FinishReason:"length"}` (or mapped reason) |
| `response.failed` / `response.error` | `{Type:"error", Error:<message>}` (D-9); before first byte → return a Go error from `StreamChatCompletion` (HTTP-status path) |

- Scanner mirrors `openai.go:380-381` (10MB), skip empty, only `data:` lines. **No `[DONE]` terminal** — Responses ends on `response.completed`/`incomplete`/`failed`; post-loop: terminal seen ⇒ done, else error `"responses stream ended without a terminal event"`.

**D4 — non-stream translation:**
- `output[]` items: `message` (concatenate `output_text` → `choices[0].message.content`), `reasoning` (summary text → `reasoning_content`; `encrypted_content` → typed carrier), `function_call` (→ `tool_calls` with positional index).
- `finish_reason`: any `function_call` ⇒ `"tool_calls"`; `status:"incomplete"` w/ `max_output_tokens` ⇒ `"length"`; else `"stop"`.
- **Emit CC-keyed usage** `prompt_tokens`/`completion_tokens`/`total_tokens` (not Responses keys) — `handleNonStreamResult` reads those keys only (`handler.go:2167-2175`, PR §8 line 186).
- Surface `id`/`model`/`created`.

**D5 — errors (D-9):**
- Non-stream HTTP `>=400`: decode Responses error envelope `{error:{message,type,code}}` → `ProviderError{StatusCode, Message, ErrorType, ErrorCode}` (PR §2 lines 73-75). Retryable = `429` or `500/502/503/504` (mirror `openai.go:329-335`); 429 parse `Retry-After` (reuse `parseRetryAfter` `openai.go:730-753`).
- In-stream `response.failed`/`response.error`: map `response.error.{code,message}` → error event; **keep `ProviderError.Message` populated with the upstream message** so `isModelNotInPlanBody` (`cred_failover_class.go:233-244`) and the model-not-in-plan vocabulary stay reachable (PR §7 line 172). Preserve status so `memberAdvanceBlocked` (`:202-210`) still classifies 400/413/415/422 as client-attributable.

**D6 — usage (D-6):** `input_tokens`→PromptTokens, `output_tokens`→CompletionTokens, `total_tokens`→TotalTokens. `*_tokens_details` dropped by default (single `Usage` holds three ints, `interface.go:143-147`; additive extension noted, not built).

### E. Construction knob + executor read (D-1 / D-2; backend-binding §6 line 187, provider-reasoning §3 lines 88-91)

| Step | Component | Location | Change |
|------|-----------|----------|--------|
| E1 | Typed factory | `pkg/providers/factory.go:52-166` | Add `NewProviderWithAPIType(providerType, apiKey, baseURL, apiType string) (Provider, error)`: `apiType == "responses"` → `NewResponsesProvider(apiKey, baseURL)`; else `return NewProvider(providerType, apiKey, baseURL)` **unchanged** |
| E2 | Executor seam var | `pkg/proxy/race_executor.go:45` (sibling of `newProviderClient`) | Add `var newProviderClientWithAPIType = providers.NewProviderWithAPIType` (test-seamable, same pattern) |
| E3 | Secondary-branch read | `race_executor.go:536-563` (already in branch; `modelConfig` from `directGetModel` `:540`) | Capture `apiType := models.NormalizeAPIType(modelConfig.APIType)`; extend the `[SECONDARY]` log (`:546-547`) and optionally the `race_secondary_model_used` event (`:549-561`) with `api_type` |
| E4 | Construction decision | `race_executor.go:606-617` (`providerClient, err := newProviderClient(...)` `:614`) | `useResponses := useSecondary && apiType == "responses"`; if true → `newProviderClientWithAPIType(provider, apiKey, baseURL, "responses")`; **else the existing `newProviderClient(...)` call verbatim** → primary + all non-responses secondaries byte-identical |
| E5 | MiniMax gate | `race_executor.go:642-690` | The Responses provider is a distinct impl; `raceIntProviderIsMiniMax` (`:82`) does not fire for it — reasoning translation is internal to the Responses provider. No change; noted to prevent a mistaken `ReasoningSplit` setter path |
| E6 | Provider call sites | `handleInternalStream` `race_executor.go:692-698`; `handleInternalNonStream` `:713-725` (`provider.ChatCompletion` `:717-725`) | **`handleInternalNonStream` unchanged.** `handleInternalStream` gets **one additive emission** in its done arm (`:1082-1156`): a dedicated `delta.reasoning_details` CC chunk emitted immediately **before** the finish chunk when `event.Response.Choices[0].Message.ReasoningDetails` is non-empty (D-3 streaming encrypted continuity); everything else unchanged. D2 pin intact (details ride inside `Response.Message`, no new `StreamEvent` field); `streamResult` untouched; `extractStreamChunkContent` ignores `delta.reasoning_details` ⇒ not persisted in the request log |

---

## Ordered Tasks with Dependencies

| # | Task | Depends on | Acceptance |
|---|------|------------|------------|
| **T1.1** | Create migration 036 SQL (sqlite+postgres up+down) + append registry entry | — | Files exist in both dialect dirs; `migrate.go` slice ends `{"036","036_add_api_type.up"}`; dev boot applies 036 |
| **T1.2** | Add `ModelConfig.APIType` + consts + `NormalizeAPIType` | — | Compiles; `NormalizeAPIType("")=="chat_completions"` |
| **T1.3** | Validation: `Validate()` gate + `ValidateKindRules` rejections + store mirror + `Copy()` | T1.2 | Rule (A5/A6/A7) enforced in all three sites; `Copy()` carries field |
| **T1.4** | Store plumbing 21→22 (B1–B8) | T1.2 | No scan/arg mismatch; round-trip works |
| **T1.5** | Query builder (B9) | T1.1 | INSERT/UPDATE/SELECT carry `api_type`; selects coalesce |
| **T1.6** | Admin DTO + decode field + gates + mappings + copy + `modelConfigToDTO` (C1–C9) | T1.2, T1.3 | FE write of `api_type` survives POST/PUT/copy; GET echoes it |
| **T1.7** | `pkg/models` tests: validation + absent default | T1.3 | `config_apitype_test.go` green |
| **T1.8** | `pkg/store/database` tests: round-trip + absent→default + 22-col matrix | T1.4, T1.5 | Matrix green; dummy scans proven 22 |
| **T1.9** | `pkg/ui/server` tests: DTO round-trip + silent-drop regression | T1.6 | Malformed/absent field behaviour pinned |
| **T1.10** | Responses provider: struct + `buildResponsesRequest` (D1/D2) | — | Request-body golden passes |
| **T1.11** | Non-stream `ChatCompletion` (D4) | T1.10 | Canned Responses JSON → CC response |
| **T1.12** | SSE `StreamChatCompletion` (D3) | T1.10 | Golden SSE (tool loop + reasoning + encrypted) → `StreamEvent`s ending done |
| **T1.13** | Errors (D5) | T1.10 | 400/413/429/500 + in-stream `response.failed` → `ProviderError` |
| **T1.14** | Usage (D6) | T1.11, T1.12 | Non-stream + stream usage mapped, CC-keyed |
| **T1.15** | Factory `NewProviderWithAPIType` (E1) | T1.10 | `"responses"`→Responses provider; else `NewProvider` identity |
| **T1.16** | Executor read + seam wiring (E2–E4) | T1.15, T1.2 | `useResponses` only when secondary+responses; primary call verbatim |
| **T1.17** | `pkg/providers` tests (D: request/non-stream/SSE/error/usage) | T1.11–T1.14 | All provider tests green |
| **T1.18** | `pkg/proxy` tests: secondary-branch via seam + primary byte-identical pin | T1.16, T1.15 | Responses provider constructed only when `UseSecondaryUpstream` and `api_type=responses`; primary outbound bytes unchanged |
| **T1.18b** | `handleInternalStream` done-arm additive emission (E6, D-3): when `event.Response.Choices[0].Message.ReasoningDetails` is non-empty, emit the dedicated `{"choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.encrypted","id","data"}]},"finish_reason":null}]}` chunk immediately before the finish chunk, then finish chunk, then `data: [DONE]` | T1.12 (provider SSE must populate `Response.Message.ReasoningDetails` from `response.output_item.done`), T1.16 | Dedicated chunk precedes the finish chunk; absent when no details ⇒ byte-identical to today |
| **T1.19** | `go build ./cmd`, `go vet ./...`, `go test ./...` on the worktree | all | Green (expected-fail set = quarantined mcp pair only) |

---

## Tests & Verification (test matrix)

> **The imagegen forced-field lesson:** assert the **actual OUTBOUND request body**, not merely that a call happened. Every request test captures the `httptest` server's received body and asserts exact keys/absence.

| Test file (pkg) | Asserts | AC ref |
|-----------------|---------|--------|
| `pkg/providers/responses_request_test.go` | Body golden: `store:false` present; `include:["reasoning.encrypted_content"]` only when reasoning active; `tools` flattened (`name/description/parameters` top-level); reasoning item **before** assistant output; `input_text`/`input_image`/`output_text` item types; `function_call`/`function_call_output`; `max_output_tokens`; `tool_choice` map; `n`/`logprobs`/`stream_options` **absent**; no `previous_response_id` | SC7 |
| `pkg/providers/responses_nonstream_test.go` | Canned Responses JSON → `ChatCompletionResponse`: content, tool_calls, reasoning_content, encrypted passthrough, finish_reason (tool_calls/length/stop) | SC3 |
| `pkg/providers/responses_stream_test.go` | Golden SSE: content deltas; reasoning deltas; multi-turn tool-call (added→args deltas→done); encrypted capture on `output_item.done`; completed/incomplete→done; asserts dispatch on JSON `type`, not `event:` names | SC4 |
| `pkg/providers/responses_error_test.go` | 400/413/429/500 → `ProviderError` (status/message/type/code; 429 retryable + Retry-After); in-stream `response.failed` → error event; model-not-in-plan message reachable | SC5 |
| `pkg/providers/responses_usage_test.go` | input/output/total mapped; details dropped; CC-keyed usage emitted | SC6 |
| `pkg/models/config_apitype_test.go` | Valid values; `responses` requires secondary; unknown rejected; absent → chat_completions; kind rejections (image-gen/decision/group) | SC1 |
| `pkg/store/database/database_test.go` (extend `:1860-2140`) | add/get/update round-trip; absent → `''` → normalized default; 22-column matrix; three dummy scans proven 22 | SC1 |
| `pkg/ui/server` model tests (extend) | DTO round-trip POST/PUT/copy; **silent-drop regression** (a payload with `api_type` persists; the field appears in the echo) | SC1 |
| `pkg/proxy/race_responses_seam_test.go` (new) | Stub `newProviderClientWithAPIType`: `api_type=responses` + `UseSecondaryUpstream` → Responses provider; `api_type=responses` on PRIMARY → chat provider (byte-identical); `api_type` absent vs `chat_completions` → identical `newProviderClient` invocation and identical outbound | SC2, SC7 |
| `pkg/proxy/race_responses_encrypted_test.go` — `TestResponsesLane_Stream_EncryptedReasoningDetailsChunk` (new) | Done-arm additive emission (D-3): a done `StreamEvent` whose `Response.Choices[0].Message.ReasoningDetails` is non-empty produces the dedicated `delta.reasoning_details` chunk **immediately BEFORE** the finish chunk, then the finish chunk (`delta:{}` + `finish_reason` + optional `usage`), then `data: [DONE]`; with **no** details the buffered SSE is **byte-identical to today** | SC4 / **AC-3b** |

Run from the worktree with the hermetic preamble (HOME quarantine, `GOPROXY=off`, Go 1.26 toolchain, `GOTOOLCHAIN=local`) — see Phase 3 §A and `phase2-gate.sh` preamble (FE §8 lines 118).

---

## Risks (phase-scoped)

| # | Risk | Impact | Mitigation |
|---|------|--------|------------|
| P1-R1 | One of the three dummy scans not grown to 22 → runtime scan/arg mismatch on writes | High | 22-col matrix test (T1.8); explicit B6/B7/B8 checklist |
| P1-R2 | Registry append forgotten → 036 inert | High | T1.1 acceptance includes registry assertion + dev boot |
| P1-R3 | Provider error bypasses `ProviderError` → failover/quota degradation | High | D5 unit tests + existing `upstream_error_observability_test.go` / `model_not_in_plan_repro_test.go` stay green |
| P1-R4 | SSE dispatch on `event:` names | High | Golden asserts JSON-`type` dispatch |
| P1-R5 | Forwarding client junk to `/responses` → 400s | Medium | Allowlist body builder; outbound-body goldens |
| P1-R6 | Primary path regressed by a stray api_type branch | High | E4 keeps primary call verbatim; primary byte-identical pin (T1.18) |
| P1-R7 | Reasoning replay ordering wrong | Medium | D2 ordering golden per D-3 |
| P1-R8 | Usage emitted with Responses keys → metering zero | Medium | D4/D6 emit CC-keyed usage; `handler.go:2167-2175` contract cited |

---

## Exit Criteria

- `go build ./cmd` succeeds (real entry, not root `test_load.go` stub).
- `go vet ./...` clean.
- `go test ./...` green (only the quarantined mcp pair may fail, per gate expected-fail-set).
- All provider request/response/SSE/error/usage goldens pass **with outbound-body assertions**.
- 22-column store matrix passes; three dummy scans proven at 22.
- Admin DTO silent-drop regression passes.
- Primary byte-identical pin passes: `api_type` absent ≡ `chat_completions`, and a responses flag on the primary does NOT alter the chat path.

---

## Rollback

- **Runtime:** flag absent / `""` / `chat_completions` ⇒ chat-completions wire (no behavior change). Removing the flag from a row instantly reverts to chat.
- **Schema:** migration 036 is additive (new `TEXT NOT NULL DEFAULT ''` column). The `.down.sql` drops the column; **Go fields untouched** (031 precedent, BB §2 line 70). Rollback is therefore **image-only** (store 035→036 additive) — a prior image ignores the extra column and every read is `coalesce`-protected.
- **Code:** the provider is additive; reverting the image restores the unmodified `NewProvider` path for every binding.
