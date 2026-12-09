# Architecture Recommendation — `/v1/responses` Upstream Protocol Adapter + FE `api_type` Selector

**Commission:** wi-ac82df5d · **Worktree:** `llm-supervisor-proxy-wt-responses-api-adapter` (branch `feature/responses-api-adapter`, plan corpus @ `7e3b8b8`, base `latest@298d1c7a`)
**Date:** 2026-12-09T15:14Z · **Author:** Architect (controller) · **Status:** Complete — all 8 analysis nodes reported; no gaps.
**Analysts (one skill per worker):** placement-A `2d9f543d` (structural-design) · placement-B `244f3b77` (structural-design) · placement-C `b4c961a9` (structural-design) · request+reasoning `68570a57` (data-flow-design) · SSE `e923af8c` (data-flow-design) · schema+ship `b2c995c6` (resilience-design) · FE `50ef527e` (structural-design) · test `c7171911` (structural-design).
**Binding rulings taken as given (not relitigated):** D-5 persisted key `api_type` (literal), secondary-only; D-3 dedicated `delta.reasoning_details` chunk immediately before the finish chunk, finish chunk byte-identical; real-upstream leg dev-only (READ primary / WRITE dev, no live smoke on primary).
**Evidence basis:** every `file:line` below was read by the cited worker in THIS worktree (never the stale main checkout). Where two workers converged independently, it is marked **[×2]**. Where I overruled one worker's recommendation, the adjudication is recorded in §11.

> **How to read this document.** This is an annotation layer over the existing corpus — it does NOT rewrite `plan-overview.md` or the phase plans. §10 is the consolidated Reviewer/Planner checklist; §1 is the requested 5-axis placement matrix; §2–§9 are the per-focus-area recommendations with evidence and corrections. **BLOCKING** = ship-stopper / silent wire corruption / data loss / live-traffic outage / a test or leg that cannot produce valid evidence. **SHOULD** = must-absorb before implementation. **NICE** = optional.

---

## 0. One-screen summary

**Verdict: the plan's core architecture is VALIDATED and wins the placement comparison decisively — but the plan is not implementable as written.** Fourteen BLOCKING corrections cluster into three themes:

1. **The request side is specified against CC-native shapes the executor never delivers.** `convertToProviderRequest` (`race_executor.go:1199-1341`) is the lossiest boundary in the path: it drops `reasoning_effort`, `top_p`, `metadata`, `max_completion_tokens` (and `response_format`, `parallel_tool_calls`, `user`, `seed`, …) before the provider is constructed; `ChatCompletionRequest.Extra` is `json:"-"` and populated only from a literal `body["extra"]` key (a dead wire surface); and `tool_choice` is **Anthropic-mangled** (`none→auto`, `required→any`, named→`{type:"tool",name}`) before any provider can see it **[×2]**. The D-2 mapping table's rows for these fields are unreachable as written.
2. **The reasoning replay is dead at hydration, not at parse.** `HydrateReasoningDetails` (`openai.go:997-1033`) extracts `type/id/format/index/text` and **no `data`**; `ReasoningDetailEntry` (`interface.go:59-65`) has no `Data` field; and no Phase-1 task adds either. The D-3 streaming chunk also has three defects: an unguarded `Choices[0]` read that panics on the degenerate usage-only done, emission through the wrong buffer method (drops encrypted-only streams at the winner gate), and missing suppress rows for `*.done` text events (double-emits client output).
3. **The persistence lock-step undercounts SELECT column-list literals by ten, and the ship premise is wrong.** There are **14** SELECT literals (not 4), including the shared strict-read consts `modelSelectColumnsPG/SQLite` (`store.go:1346-1358`) that feed the cache decorator's strict fill — grow the scans without them and every model-dependent request 503s. And daoduc is `strategy: Recreate`, `maxSurge: 0`, `replicas: 1` — there is **no old/new coexistence**; a failed boot migration is a full backup-host outage, not a stalled rollout.

Plus two construction defects that silently degrade the flagship opencode case (E1 drops `providerType` so flavour flags are unreachable; three concrete-type assertions skip a standalone `ResponsesProvider` and lose OpenCode attribution) and one evidence defect in Leg B (a DNS/connect failure would be misread as "upstream lacks `/responses`" → false parity downgrade).

**Confidence:** High on the A/B/C placement and on the three data-flow loss points (code-traced, cross-corroborated). Medium-High on the chart's `Recreate` shape (worktree-cited; confirm with a `helm template` render diff as the S5 entry condition — §9).

---

## 1. Placement — 5-axis trade-off matrix (Focus 1, contested decision)

| Approach | Complexity | Scalability | Maintainability | Risk | Cost | Recommendation |
|---|---|---|---|---|---|---|
| **A — provider-internal `ResponsesProvider`** (plan D-2; `Provider` interface, constructed at `race_executor.go:606-617` only for responses secondaries) | **Med** — one new provider file + Responses wire types; executor touch = one seam var + one guarded block | **Med** — the 4-method interface absorbs a third wire; the pre-finish `reasoning_details` rail is CC-specific | **Med** — embed the flavoured `*OpenAIProvider` for single-source header/error plumbing; residual risk in capability widening | **Med** — contained to the new path; primary byte-identical; two sharp edges (unenforced MiniMax exclusion, attribution loss) are fixable | **Med** — ~600-800 lines + factory fn + one executor block; zero coordinator/buffer/relay change | **✅ ADOPT (with E1/E2 corrections B1-B2, S1)** |
| **B — proxy-layer adapter** (plan's rejected option) | **High** — byte-exact bidirectional SSE re-framing shim + a registry with no callers | **Medium** — one shim serves OpenAI-compatible providers; each new protocol multiplies transport state machines | **Low** — two translation homes; framing contract split from `ProviderError`/usage ownership | **High** — riskiest placement: framing bugs are silent on live traffic | **High** — A's kernel + shim infra + registry + doubled fixture matrix | **❌ REFUTE** — the race lane is typed end-to-end; no proxy-layer bytes exist to intercept except *under* the provider's HTTP client |
| **C — new provider TYPE** (never evaluated by the plan) | **High** — ~8-surface vocabulary lock-step + credential-row edits; still cannot express secondary-only | **Low** — pool-homogeneity invariant blocks mixed chat/responses credentials; credential duplication for dual-wire vendors | **Med** — explicit identity *if* dedicated credentials are the norm | **High** — credential-borne type silently widens to the primary path (violates D-1) | **High** — no `models` column, but paid in vocabulary diff + schema it lacks for the actual scope | **❌ REFUTE** — provider identity is credential-borne and fixed before the secondary branch acts |

**Recommendation: A.** Dominant axis: **Risk** — A is the only approach whose failure surface is confined to the new path with the primary byte-identical by construction; B and C both relocate the change onto shared infrastructure (relay/transport; credential identity) where errors are silent or fleet-wide.

**Evidence for the refutations (so a future reader does not re-litigate cold):**
- **B:** the secondary attempt is dispatched into the TYPED path — `convertToProviderRequest` → `handleInternalStream` (`race_executor.go:692-698`), which *builds* CC SSE from `StreamEvent`s itself (`:925-1070`); the relay (`handler.go:1619+`) writes buffered bytes verbatim and `extractStreamChunkContent` guard-returns on non-CC shapes. The provider owns the URL (`openai.go:126/:221`) and the `ProviderError` vocabulary (`:310-367`). A proxy-layer translator therefore has no bytes to intercept anywhere except *below* the provider — i.e. it is A's kernel relocated one hop further from the vocabulary it translates, with split error/usage ownership. `ProtocolAdapter` (`adapter.go:26-56`) is client-facing-shaped (no upstream-response hook, no selection key, no construction site).
- **C:** `CredentialConfig.Provider` (`credential.go:86`) → `credential_resolution.go:33`; the secondary branch calls the same `ResolveInternalConfigWithAffinity` (`race_executor.go:543`) as the primary and overwrites **only** `internalModel` (`:545`). `resolved.Provider` is fixed before any secondary flag can act; `ValidateCredentialRefs` (`credential_group.go:145-160`) forces a provider-homogeneous pool; and one OpenAI key serves both wires, so a `responses` type forces credential duplication.

---

## 2. Focus 1 — Adapter placement (Approach A construction)

### Recommendation
Adopt A **with a corrected construction**: `type ResponsesProvider struct { *OpenAIProvider; … }` — build the flavoured base through the existing `NewProvider(providerType, apiKey, baseURL)` switch (single source of identity), then overlay the `/responses` wire. Override `Name()` to return the real `providerType`. The executor treats `api_type` as an opaque pass-through (one `useResponses` guard) — that is not a second source of truth because selection straddles executor (reads the flag) and factory (owns the type mapping) by necessity.

### Evidence
- `Provider` = 4 methods (`interface.go:13-26`); coordinator/executor know only `Provider` (`race_executor.go:614`, `:692-725`); no adapter registry exists. `StreamEvent` (`:150-158`) fits the Responses event set with zero new fields; `ToolCall.Index` (`:99`) can carry Responses `output_index`.
- Non-stream needs **no executor change** (`handleInternalNonStream` marshals the typed response, `race_executor.go:739-747`; `reasoning_details` rides via omitempty; `responseHasUsableContent` already counts `ReasoningDetails`, `:817`).
- Flavour flags are private and factory-set-only (`factory.go:118/:134`); attribution is kind-checked on `*OpenAIProvider` (`openai.go:104-110`).
- **E1 defect:** `NewProviderWithAPIType(...) → NewResponsesProvider(apiKey, baseURL)` (`phase1-plan.md:135`) drops `providerType`; the decisions' "flavour flags preserved" claim (`decisions.md:167-168`) is unimplementable in that shape.
- **Attribution defect:** `AttachOpenCodeGoAttribution` hard-asserts `providerClient.(*OpenAIProvider)` (`opencodego.go:334`) — a standalone `*ResponsesProvider` is silently skipped → `x-opencode-session`/UA lost on the responses wire (the flagship opencode secondary). Three more concrete-type assertions skip it too: `SetDebugContext`/`SetRepairer` (`internal_handler.go:392/:399`), non-stream repairer wiring (`race_executor.go:709`).
- **MiniMax gate is keyed on MODEL IDENTITY, not the constructed provider** (`raceIntProviderIsMiniMax(cfg, req.modelID)`, `race_executor.go:82`, `:91`): it gates `TranslateRequestBody` (`:648-652`) AND the `ReasoningSplit` setter (`:668-674`) independent of `api_type`. A MiniMax model with a `responses` secondary would get translator mutations AND a ResponsesProvider. `decisions.md:255-258` documents the exclusion; nothing enforces it.
- The D2 pin holds under D-3: `TestStreamEvent_NoReasoningDetails` (`interface_test.go:150-165`) marshals a `thinking` event with nil `Response` — details riding `Response.Message` never trip it.
- `apiType` must be hoisted out of the secondary block scope to survive to the `:614` call.

### Trade-offs considered
- **Standalone struct vs `openCodeGo`-style flavour flag on `OpenAIProvider`:** the flag route adds `if` branches inside the 1,133-line `openai.go`'s `ChatCompletion`/`StreamChatCompletion`/`processStream` — a god-provider anti-pattern with dual parsing paths. Embedding keeps dispatch whole-body at the entry methods and inherits `setHeaders`/`handleError`/client/timeouts for free. `processStream`/`sendDoneEvent` are NOT reusable (CC grammar; closure-local state) — they are the template, not the source.
- **The one executor emission IS a leak** of CC-rendering knowledge into the executor — and it is the smallest structurally available leak: the executor is the only CC-SSE renderer; a provider-side `thinking` event is forbidden (opaque bytes would corrupt `delta.reasoning_content`); a new `StreamEvent` field violates the D2 pin. Keep it to ONE guarded block.

### Plan corrections
- **BLOCKING B1 — E1 signature (`phase1-plan.md:135`, E1/E2).** `NewProviderWithAPIType` must call `NewProvider(providerType, apiKey, baseURL)`, type-assert `*OpenAIProvider`, and return `&ResponsesProvider{OpenAIProvider: base, …}`; override `Name()`.
- **BLOCKING B2 — capability widening (`decisions.md:167-168`; targets `opencodego.go:334`, `internal_handler.go:392/:399`, `race_executor.go:709`).** Add capability-interface fallbacks (`interface{ SetSessionAttribution(SessionAttribution) }`, `SetDebugContext`, `SetRepairer`); `ResponsesProvider` delegates to the embedded base's kind-checked methods. Without this the responses lane silently loses OpenCode attribution, debug-buffer saving, and non-stream tool repair.
- **SHOULD S1 — enforce the MiniMax exclusion at the factory** (`providerType==minimax && apiType=="responses"` → error, mirroring the typesafe/9router not-implemented posture `factory.go:84/:162`) **and** skip the executor's MiniMax translation gate when `useResponses`. Do **not** add a general provider allowlist at validation (§6, S-validation).
- **NICE N-seam — one call at `:614`:** `newProviderClientWithAPIType`'s empty-`apiType` path must route through the `newProviderClient` **var** (not `providers.NewProvider`) so the ~14-16 existing test stubs keep applying on the shared call site; prefer ONE call over E4's two-call branch.
- **SHOULD S21a — sharpen the D-2 rejection record.** "No precedent" (`decisions.md:130`) is over-stated: the MiniMax gate *is* a production proxy-layer body mutation in the race lane (`race_executor.go:642-690`) — precedent covers request-body *flavour* only, not URL/SSE/error/framing swaps. "Replicate the raw-relay lane" (`:152-153`) describes only B's weakest variant; the strongest (transport shim) leaves the relay untouched but is a strictly worse A. Record the transport-shim variant by name as examined.
- **NICE N-opt — record the R3 option-value asymmetry:** a future client-facing `/v1/responses` inbound lane could not import A's kernel (`interface.go:53-58`); extraction is mechanical and deferred — option value does not justify the shim now.

---

## 3. Focus 2 — Request translation architecture

### Recommendation
Keep the provider-internal translation and the allowlist body builder, but **re-specify the D-2 table against the real input domain of the typed request**, and fix the lossy boundary with **gated typed setters in `executeInternalRequest`**, fired only when `useResponses` (the proven `ReasoningSplit` pattern, `race_executor.go:682-690`). This keeps every non-responses lane byte-identical (nil ⇒ omitempty) and keeps the allowlist as the single statelessness enforcement point.

### Evidence — field survival through `convertToProviderRequest` (`race_executor.go:1199-1341`)
| CC field | Fate | Evidence |
|---|---|---|
| model, messages (role/content/tool_calls/tool_call_id/reasoning_content/name) | propagated | `:1203-1293` |
| per-message `reasoning_details` | `type/id/format/index/text` hydrated — **`data` DROPPED** | `:1283` → `openai.go:1018-1033` |
| image part | url only — **`detail` DROPPED**; `image_url`-as-string silently lost | `:1225-1232` |
| temperature, max_tokens, stream | propagated (**`max_completion_tokens` NOT read**) | `:1295-1306` |
| tools | type/name/description/parameters — **`strict` DROPPED** (no field, `interface.go:85-95`) | `:1307-1330` |
| **tool_choice** | **MANGLED** via `TranslateOpenAIToolChoiceToAnthropic`: `none→auto`, `required/any→any`, `{function:{name}}→{type:"tool",name}` | `:1331-1334` → `translator/tools.go:67-103` **[×2]** |
| top_p, n, stop, penalties, logit_bias, user, seed, metadata, response_format, reasoning_effort, parallel_tool_calls, stream_options, logprobs, service_tier | **ALL DROPPED** — zero read sites | grep of the function body |
| `Extra` | populated ONLY from a literal `body["extra"]` key; `json:"-"` ⇒ never marshalled | `:1336-1338`; `interface.go:44` |

The Anthropic-internal lane's `convertRequest` DOES propagate `top_p/n/stop/penalties/logit_bias/user` and stashes unknown keys into `Extra` (`internal_handler.go:1262-1298`) — the race lane is the deficient twin. The MiniMax `ReasoningSplit` had to be set manually for exactly this reason; **`reasoning_effort` is the identical case**.

### Ordering, mapping, and coverage findings
- `ChatMessage` carries `ReasoningDetails` AND `ToolCalls` on the same message (`interface.go:68-82`; hydration is per-message) — the "reasoning item before assistant + its function_calls" rule is representable. Gaps: mid-conversation `system` messages are unspecified (Responses accepts `{role:"system"}` input items); assistant tool-loop messages with `content:null` would emit an empty `output_text` item (a skip-empty rule is missing); first-encrypted-wins lives only in D-3 prose, not the D-2 table.
- **`tool_choice`:** `none→auto` is lossy *before* the provider (semantics already changed) — the only complete fix is to gate the Anthropic translation off on the responses branch (the decision is known at `:536-563`, BEFORE conversion at `:667`) and natively map `auto/none/required/{type:"function",function:{name}}`.
- **Image parts:** `ImageURL{URL,Detail}` (`interface.go:112-122`); Responses `input_image.image_url` is a STRING with `detail` as a sibling — the D-2 row handles neither the object→string conversion nor detail.
- **Parameter coverage:** `stop`, `presence_penalty`, `frequency_penalty`, `logprobs`, `logit_bias`, `seed`, `n` are NOT Responses parameters — the strip is correct and parity-preserving (the CC lane drops them today too). Responses ACCEPTS `text.format` (the `response_format` home), `user`, `service_tier`, `parallel_tool_calls`, `metadata`, `tools[].strict` — those omissions are client-intent loss, not 400 risk.
- **`include` trigger:** the D-2 row ("effort present") contradicts the D-3 prose ("reasoning field present, or the interleaved-thinking header") — and both are invisible at the provider layer. Under a replay-only rule a *fresh* conversation never receives `encrypted_content` (there is no prior reasoning to carry), so continuity breaks from turn 1. **Send `include:["reasoning.encrypted_content"]` + `store:false` unconditionally** (adjudicated §11).
- **Statelessness:** client `store`/`previous_response_id` never reach the typed struct; enforcement is the allowlist builder. Add a malicious-client golden (input `store:true` + `previous_response_id` ⇒ outbound `store:false`, absent).

### Plan corrections
- **BLOCKING B3 — `tool_choice` (`phase1-plan.md` D2 table + golden).** Gate `TranslateOpenAIToolChoiceToAnthropic` off when `useResponses`; map the CC-native domain; update the table and golden to the real input domain.
- **BLOCKING B4 — typed-request starvation (`phase1-plan.md` D2 rows `reasoning_effort (in Extra)`, `top_p`, `metadata`, `max_tokens/max_completion_tokens`).** Add gated post-conversion setters when `useResponses`: `ReasoningEffort` (new typed field), `TopP` (existing, never set on this lane), `Metadata` (new), `max_completion_tokens → req.MaxTokens` fallback. `Extra` cannot carry them (`json:"-"`).
- **SHOULD S4 — D-2 table completeness:** propagate image `detail` (`:1228-1232`) and emit `input_image{image_url:<string>, detail}`; skip assistant messages with empty content and no tool_calls; define non-leading `system` messages; restate first-encrypted-wins in the table.
- **SHOULD S22 — malicious-client statelessness golden** in `responses_request_test.go`.
- **NICE N2 —** map `response_format → text.format`; pass through `parallel_tool_calls`/`user`/`service_tier`; carry `tools[].strict` (new field on `Tool`).

---

## 4. Focus 3 — SSE translation architecture

### Recommendation
The provider-local parser design is sound: `data:`-only line scanning (10 MB cap, `openai.go:380-381` mirror), dispatch on the JSON `.type` exclusively, a terminal latch, forward-skip + WARN-once for unknown types, and a **loud post-loop guard**. The D-10 event table must gain explicit suppress/ignore rows, and the D-3 emission needs three fixes.

### Evidence
- **Dispatch-trap failure signature (R5):** a CC struct unmarshals every Responses `data:` frame into a zero-value `ChatCompletionResponse` (no `id/object/choices/usage`) → zero content/tool/thinking events → EOF → `"stream ended without [DONE]"` — indistinguishable from truncation, zero protocol-mismatch signal.
- **Executor done arm (`race_executor.go:1082-1156`):** tool flush `:1084-1098` → finish_reason validation `:1109-1113` → finish chunk `:1115-1128` → usage injection `:1130-1145` (guarded only by `event.Response != nil`, **no Choices/Message guard**) → `data: [DONE]` `:1153-1156`. Error arm `:1184-1190`. The degenerate usage-only done (`openai.go:495-509`) has **nil `Choices`** and flows through this shared arm for ALL providers.
- **Buffer semantics (`stream_buffer.go`):** `Add` `:113` is FIFO chunks+notify; `AddContent`/`HasModelContent` `:159-175` track `contentN`. The coordinator's empty-response guard (`race_coordinator.go:1333-1335`, winner eligibility `:675/:679`) checks `HasModelContent`; `usableModelOutput` already counts `reasoningDetails` (`race_executor.go:806-813`) **[×2]**.
- **Tool-call compatibility:** provider emits `ToolCall{Index, ID:call_id, Type:"function", Function:{Name,Arguments}}` on first sight; `handleInternalStream` passes the index through (`:984-992`); `ToolCallBuffer` keys builders by index and accumulates id/name when non-empty (`buffer.go:171-206`). `call_id` (not `item_id fc_…`) is the echoed `tool_call_id` ✓.
- **Error propagation (post-commit):** `StreamEvent{error}` → `:1184-1190` returns a Go error → coordinator `MarkFailed` (`:1349/:1338`) → `buffer.Close(err)` (`race_request.go:184`) → `streamResult` Done-case writes `data: {"error":…}` inline (`handler.go:1804-1815`) — content-so-far + one error event + **no `[DONE]`**. Pre-first-byte: real HTTP status via `sendErrorUpstream` (`:600-608`). No swallow path. Goroutine "leak" is bounded, not permanent (ctx cancel fails the body read; `defer close`/`Body.Close` run, `openai.go:248-252`).
- **Non-stream twin survives:** `json.Marshal(resp)` (`race_executor.go:739-744`) → buffer → `handleNonStreamResult` writes `finalBody` VERBATIM (`handler.go:2121-2123`; the map unmarshal `:2150` is usage-only; `patchTopLevelModelField` is byte-preserving). Hazard: `populateReasoningFromDetails` NILS `ReasoningDetails` (`openai.go:960`) — the Responses provider must not reuse it.

### Event → action table (◆ = delta vs the plan's D-10)
| Responses event | Action |
|---|---|
| `response.created` / `in_progress` / `queued` | ignore-known ◆ omitted |
| `response.output_item.added` (message / reasoning) | ignore ◆ (reasoning row omitted) |
| `response.content_part.added` / `.done` | ignore ◆ omitted |
| `response.output_text.delta` | emit `content` |
| `response.output_text.done` | **SUPPRESS** ◆ — carries the FULL text; naive emission doubles output |
| `response.reasoning_summary_part.added` | ignore ◆ |
| `response.reasoning_summary_text.delta` / `reasoning_text.delta` | emit `thinking`; double-emit rule ◆ (summary-deltas-wins) |
| `response.reasoning_summary_text.done` / `reasoning_text.done` | **SUPPRESS** ◆ |
| `response.output_item.done` (message) | ignore ◆ |
| `response.output_item.done` (function_call) | assembly source; defensive late-name delta ◆ |
| `response.output_item.done` (reasoning) | capture `encrypted_content`+`id` → `ReasoningDetails`; NO summary re-emit |
| `response.function_call_arguments.delta` | emit `tool_call` delta index-N (synthesize index for unseen `item_id` ◆) |
| `response.function_call_arguments.done` | no-op |
| `response.completed` | done, finish `stop`, usage; **return immediately** ◆ |
| `response.incomplete` | done, finish `length` |
| `response.failed` / `response.error` | error event |
| `response.cancelled` | **error event** ◆ — must NOT map to done/stop |
| unknown `type` | forward-skip + WARN-once; loud error only if NOTHING was recognized ◆ |

### Plan corrections
- **BLOCKING B6 — T1.18b nil-guard (`phase1-plan.md` E6/T1.18b).** Guard `event.Response != nil && len(Choices) > 0 && Choices[0].Message != nil && len(Message.ReasoningDetails) > 0` — unguarded code panics production streams on the degenerate usage-only done.
- **BLOCKING B7 — T1.18b emission method.** Emit the D-3 chunk via `buf.AddContent`, **not `Add`** (adjudicated §11): an encrypted-reasoning-only stream must pass `HasModelContent` at the winner gate, mirroring `usableModelOutput`. Insert after `toolCallBuffer.Flush()` and before the final-chunk `buf.Add`.
- **BLOCKING B8 — D-10 table (`decisions.md:671-716`).** Add explicit suppress rows (`output_text.done`, `reasoning_summary_text.done`, `reasoning_text.done`), ignore rows (`created/in_progress/queued`, `content_part.*`, `output_item.added(reasoning)`, `output_item.done(message)`), and `response.cancelled → error`.
- **SHOULD S5 — non-stream assembly:** the Responses provider constructs `Choices[0].Message` itself and must NOT call `populateReasoningFromDetails` (nils details) — build `reasoning_content` from summary text and keep the encrypted entry in `ReasoningDetails`.
- **SHOULD S6 — double-emit rule:** after the first `reasoning_summary_text.delta`, ignore `reasoning_text.delta` for the stream; golden that emits both.
- **SHOULD S7 — termination + loud failure:** return on the terminal latch (no trailing-byte exposure); `dataLines > 0 && recognized == 0 ⇒ error "protocol mismatch — dispatch on JSON .type?"`; WARN-once on first unknown type.
- **SHOULD S8 — D-9 attribution (`decisions.md:652-656`):** post-commit errors surface via the `streamResult` Done-case inline envelope (`handler.go:1804-1815`), not `sendSSEErrorUpstream` (`:650-658`) — same wire shape, but upstream type/code passthrough differs (pre-existing, shared with all providers; correct the record, don't change the path).
- **SHOULD S9 — defensive rows:** arguments-delta for an unseen `item_id` ⇒ synthesize index + emit; `output_item.done(function_call)` with a never-streamed name ⇒ emit a late `{index,id,function:{name}}` delta.
- **NICE N3/N4 —** mismatched `event:`/`type` golden; note that final-chunk usage injection is unconditional (matches existing internal-provider behaviour).

---

## 5. Focus 4 — Reasoning continuity

### Recommendation
Keep the typed carrier (`Data string json:"data,omitempty"` on `ReasoningDetailEntry`, entry `type:"reasoning.encrypted"`), keep non-persistence, keep single-winner — but **add the missing `Data` field + `data` extraction as an explicit Phase-1 task**, and strip encrypted entries from non-responses lanes so the blob never re-marshals into outbound CC bodies.

### Evidence
- **Replay path:** `rawBody` → `bodyMap` (`race_executor.go:627-630`) → `convertToProviderRequest` `:667` → `HydrateReasoningDetails` `:1283` → **`data` silently dropped** (`openai.go:997-1033`). `parseOpenAIMessages` (`adapter_helpers.go:46-96`, via `ToStoreMessages` `handler_functions.go:107`) feeds the **request log only** — it is NOT on the upstream path (the "broken at parse" hypothesis targeted the wrong lane).
- **Response side:** `populateReasoningFromDetails` (`openai.go:919-961`) has no Type filter but the H7 skip-empty guard (`:940-942`) stops `Text:""`-encrypted entries from becoming `reasoning_content`; it then NILS `ReasoningDetails` (`:960`) — blob dropped, not corrupted. Stream path filters unknown types (`:883-888`); `hasDetails` is PRESENCE-based (`:584-596`) — an all-encrypted array suppresses the `reasoning_content` fallback.
- **Typed `Data`:** no custom `MarshalJSON`/`UnmarshalJSON` in `pkg/providers` (grep: zero non-test hits) — typed marshal emits `Data` via omitempty; `interface_test.go:14-60` and `:71-110` survive. `translator.ReasoningDetail` (`minimax.go:27-33`) lacks `Data` (MiniMax only emits `reasoning.text` — no production path today).
- **Cross-provider hazard [×2]:** once `Data` exists, client-echoed blobs RE-MARSHAL into outbound CC bodies on **every** lane (`openai.go:124`; today `{type,id}` already ride out) — the blob would newly ride out to MiniMax/other CC upstreams.
- **Non-persistence CONFIRMED:** `extractStreamChunkContent` (`handler_helpers.go:500-543`) ignores `delta.reasoning_details`; `finalizeSuccess` (`handler_finalize.go:20-24`) and `handleNonStreamResult` (`handler.go:2214-2218`) build `store.Message{Role,Content,Thinking}` — no details field. Residual: `LogRawUpstreamOnError` raw capture may write the blob to the error-capture file (log-only).
- **Non-stream emission CONFIRMED SAFE:** no custom marshaler; verbatim body write.
- **Dead citation:** D-3's "openai.go:1272-1276" — the file is 1,133 lines; marshal sites are `:124/:217` (likely imported from the stale main checkout).

### Trade-offs considered
- **Typed gated propagation vs raw-body handle:** the raw handle preserves everything but breaks provider-internal purity, changes the `Provider` interface, and re-opens the `store`/`previous_response_id` leak. Gated typed setters win.
- **`include` conditional vs unconditional:** see §3 — unconditional (adjudicated §11); verify on the dev leg that `include` is ignored, not 400'd, by non-reasoning Responses-compatible upstreams.
- **Drop `reasoning_content` text vs map to `summary`:** keep **drop** for v1 (deterministic; avoids duplicated reasoning context when a client echoes both fields; matches the Anthropic-lane precedent `request.go:554-556`). Summary-mapping is an opt-in follow-up after the dev leg confirms client-supplied summary items are accepted.

### Plan corrections
- **BLOCKING B5 — `Data` field + hydration (`decisions.md` D-3 replay bullet; `phase1-plan.md` task table).** Add a task: `Data string json:"data,omitempty"` on `ReasoningDetailEntry` (`interface.go:59-65`) + `"data"` extraction in `HydrateReasoningDetails` (`openai.go:1018-1033`) + a round-trip pin. T1.1-T1.19 currently contain no task touching `interface.go`/`openai.go` for it — the replay is dead without it.
- **SHOULD S2 — `include` unconditional** (replaces the D-2 "effort present" row and the D-3 prose trigger); Leg B B3 probes acceptance on a non-reasoning model.
- **SHOULD S3 — strip `reasoning.encrypted` entries from `ChatMessage.ReasoningDetails` post-hydration on non-responses lanes** (gated by the E4 branch) so the blob never re-marshals into outbound CC bodies.
- **NICE N1 — fix the dead citation** `openai.go:1272-1276 → :124/:217`.
- **NICE — stream `hasDetails`:** treat an all-unknown-type details array as absent so the `reasoning_content` fallback survives (`openai.go:584-596`).

---

## 6. Focus 5 — Schema & migration

### Recommendation
The migration shape (`api_type TEXT NOT NULL DEFAULT ''`, 021 house style, 036 in both dialects, registry append, additive ⇒ image-only rollback) is right. **The lock-step unit is larger than the plan states and one of the omitted sites is an outage path.** Keep `coalesce` (house style), make the PG DDL idempotent, and carry the `schema_migrations` operator note in the down file.

### Evidence — the definitive 21→22 site list
- **Six scan lists × 21 `&dbModel.*` targets:** `scanModelsContext` `:1007-1029`; `getModelRowByID` `:1134-1155`; `GetModelByName` `:1218-1239`; `getModelStrict` `:1416-1437`; `GetTruncateParams` `:1499-1520`; `GetFallbackChain` `:1549-1570`.
- **Three dummy scans × 21 `&dummy`:** `:1636`, `:1784`, `:1862`.
- **Two bind lists:** `:1656-1678` (20 args), `:1803-1824` (19 + id). **One struct** `:523-556`; **four mapping sites** `:1034`, `:1161`, `:1245`, `:1374`.
- **FOURTEEN SELECT column-list literals** (plan names 4): `querybuilder.go` `GetModelByID` `:194-212`, `GetModelByName` `:218-236`, `GetAllModels` `:242-260`, `GetEnabledModels` `:266-284` (×2 dialects = 8); **`store.go`** `getModelRowByID` `:1115-1121` + `:1124-1130`, `GetModelByName` `:1199-1205` + `:1208-1214` (4 more); **shared strict-read consts** `modelSelectColumnsPG` `:1346-1351` / `modelSelectColumnsSQLite` `:1353-1358` (2 more). Plus INSERT (`:94-100/$1..$20`, `:121-125`) and UPDATE (`:136-157/$16→$20`, `:159-180`) → **18 SQL text sites, 3 renumber placeholders**. **[Superseded in Round 3: the PG upsert `EXCLUDED` list is a 19th SQL site — see decisions.md D-5 / phase1-plan.md B6.]**
- **The outage path:** `modelSelectColumns*` → `modelSelectQuery` → `GetModelStrict`/`GetModelByNameStrict` (`:1455/:1461`) → the cache decorator's single-row fill (`modelscache/models.go:520/:559/:910`). Scan-at-22 with SELECT-at-21 = `sql: expected 21 destination arguments in Scan, not 22` → `markUnhealthy()` (`:541/:566`) → **503 `config_store_unavailable` on every model-dependent request**.
- `decisions.md:435` cites `:1152/:1236/:1517/:1567` — stale; actual scan starts are listed above. No `SELECT *` exists in `pkg/store/database` (the old-image positional-scan fear is void); `modelscache/copy.go:62` is `cp := *m` (field propagates automatically).
- **Migration runner:** `RunMigrations` iterates the slice only (`migrate.go:112-119`); `runMigration` loads `m.name`, always `.up` (`:143`). **No down-runner exists** (`035_...down.sql:1-2`); downs are manual artifacts. `DROP COLUMN` is safe: `modernc.org/sqlite` v1.46.1 (`go.mod:8`) embeds SQLite 3.51.2 ≫ 3.35; 030/031 downs already use it.
- **DDL + record are separate `ExecContext` calls with no enclosing transaction** (`migrate.go:145`, then `:170`): a failure/kill in that window leaves the column present and 036 unrecorded → the next boot's re-run fails with `duplicate column name` → `init.go:19-22` → `main.go:131-133` `log.Fatalf` → permanent CrashLoop.
- **Validation parity harness:** `pkg/ui/kind_rules_parity_test.go` asserts helper ≡ POST ≡ PUT, but its payload builder `marshalBrokenModel` enumerates fields explicitly (`:148-165`, secondary at `:160`).
- **PUT is a full-row replace, not a merge** (`server.go:2027-2048`): an absent `api_type` yields `""` and clears a stored `responses`. Pre-existing contract for every field; the FE's always-send covers the FE; document it for direct API clients.
- **Rollback safety (both directions):** `RunMigrations` asks `isMigrationApplied(version)` per slice entry (`:203-224`); it never enumerates applied versions, never compares to a maximum, never rejects an unknown version. A 035 image boots against a schema_migrations holding 036 completely unaware: old SELECTs omit the column; old INSERTs write 20 explicit columns → `DEFAULT ''`; old UPDATEs omit `api_type` from SET → **preserved**. Image-only rollback is genuinely safe. (Latent dev-only caveat: SQLite `INSERT OR REPLACE` `querybuilder.go:121` would reset `api_type`; PG's `ON CONFLICT DO UPDATE` preserves it.)
- **PG fast-default is an assumption, not a repo fact:** no PG version pin exists in-repo (external PG; `k8s/values.yaml:36-48` has host/port/db/secret only). `NOT NULL DEFAULT ''` is catalog-only on PG≥11; PG17 per POK — document it.

### Trade-offs considered
- **Coalesce:** provably redundant with `NOT NULL DEFAULT ''`, but it is the invariant house style for *every* string column (`secondary_upstream_model` is coalesced everywhere despite the same constraint). Add it in all 14 literals at zero cost; the real correction is "all 14", not "all 4".
- **Provider-compatibility validation:** do **not** add a provider allowlist for `api_type=responses` — there is no introspectable capability registry (the factory switch is the only truth and is not queryable), a hard-coded list needs edits on every config-only provider addition, and it would block the planned one-line primary follow-up. Enforce instead: unknown value → reject (`Kind` precedent, `config.go:217`); `responses` without a secondary → reject; non-chat kinds → reject; known-incompatible providers (minimax/9router/anthropic/gemini/typesafe) + `responses` → **WARN only** at POST/PUT (the factory-level MiniMax refusal in S1 is the narrow runtime backstop).

### Plan corrections
- **BLOCKING B9 — lock-step list (`phase1-plan.md` §B B4/B5/B9; `plan-overview.md` C6).** Restate the unit as **14 SELECT literals + 2 INSERT/UPDATE + 6 scans + 3 dummy scans + 1 struct + 4 mappings + 2 bind lists**, explicitly naming `modelSelectColumnsPG/SQLite` and the six inline literals; require the 22-col matrix test to run **through `GetModelStrict` and `GetModelByNameStrict`** (the only path that catches the consts omission). Fix the stale citations in `decisions.md:435`.
- **BLOCKING B10 — PG DDL idempotency (`phase1-plan.md` A1/A2).** PG up: `ALTER TABLE models ADD COLUMN IF NOT EXISTS api_type TEXT NOT NULL DEFAULT '';` (002/003/005/007 house form) because DDL and `recordMigration` are separate non-transactional calls. SQLite has no `IF NOT EXISTS` for `ADD COLUMN` — keep the 021 form and note the residual window as dev-only.
- **SHOULD S10 — down files + coalesce:** 036 `.down.sql` carries the `DELETE FROM schema_migrations WHERE version='036'` operator note verbatim (`031_...down.sql:6-10`) — without it a hand-run down leaves the row and the next boot silently skips the re-add; keep `coalesce(api_type,'')` in all 14 SELECT literals and enumerate them.
- **SHOULD S11 — `kind_rules_parity_test.go`:** add `api_type` to `marshalBrokenModel` (`:148-165`) or every parity case silently omits it.
- **NICE N9 —** `handleValidateModel` (`server.go:2310-2369`) never calls `ValidateKindRules`; the FE validate button will report `responses`-without-secondary as valid. Pre-existing gap, inherited — document, don't fix here.
- **NICE —** fix the stale `phase3-plan.md` claim "every read is coalesce-protected" (true by house style, but it is not what makes rollback safe — the explicit old column lists are).

---

## 7. Focus 6 — FE component architecture

### Recommendation
The plan is sound; **the leader's styling question is resolved in the plan's favour.** Keep `src/components/config/ApiTypeRadioGroup.tsx` with a tightened 6-prop contract, always-send writes, always-rendered control (no hide, no disable), and the badge skipped.

### Evidence — styling reconciliation (the explicit ask)
- House stack: `AGENTS.md:12` "TypeScript + Preact + Vite + Tailwind CSS"; `:283-287` "use Tailwind utility classes; `class` (not `className`)". **Zero** `.scss` files, no `sass` devDependency (`package.json` devDeps `:20-34`); `tailwind.config.js:1-19`; `src/index.css:1-26` = three `@tailwind` directives + scrollbar rules + one custom class — no variables, no mixins.
- **Conclusion:** brief A4.7's "SCSS conventions" is **inaccurate for this codebase**; the real house style is Tailwind utilities inline in TSX. The plan's "Tailwind house idioms" is correct, and the correction is ALREADY in the corpus (`requirements.md:110` NFR-9 and `:191` FE-7: "Tailwind-only … NO SCSS", citing `research-frontend.md:86`). **The Reviewer must not flag the plan** — the correction targets the brief's wording. Nothing in `phase2-plan.md` needs changing on styling.
- Sibling field idiom verified (`ModelForm.tsx:682-699`): label `block text-sm font-medium text-gray-300 mb-1` + optional suffix; input with `focus:ring-purple-500` (purple = secondary theme); helper `text-xs text-gray-400 mt-1`; panel `:604`; divider `:701-702`.

### Contract anchors
- Both payload-type enumerations: `ModelFormProps.onSave` `:99-116` AND `ModelsTab.handleSaveModel` data type `:86-99`, plus write sites `:115/:131` — tsc-enforced both ways (undeclared read ⇒ TS2339; undeclared send ⇒ excess-property).
- **Drift found:** `ModelsTab.tsx` update branch reads `data.peak_hour_*` `:133-137` not declared in `:86-99` — among 6 frozen baseline errors (`tsc-baseline.txt`: 18 errors / 9 files; ModelsTab 6, ModelForm 1). Parity cuts BOTH directions.
- `useApi.updateModel` merge `{...current, ...updates, id}` (`useApi.ts:326-328`); hydration `:233-249`; add-mode reset `:252-268`; `kind` precedent `:496` / `types.ts:153-155`; `secondary_upstream_model?` `types.ts:170`.
- No `src/components/common/` exists; reusable controls live in `config/` (`MultiCredentialEditor.tsx:3-10` controlled `onChange(next)`); barrel is page-level only.
- Radio/fieldset/legend: zero in `src`; ARIA exists only in Toast/SettingsPage — none in form controls. `@testing-library/user-event` is NOT a dependency (`fireEvent`-only testing).

### Trade-offs considered
- **Always-send (F10) — KEEP, and it is a correctness requirement:** omit-when-default silently discards an explicit `responses→chat_completions` downgrade (default-equal payload overwritten by the stored `responses` in the `{...current, ...updates}` merge). Legacy rows: FE writes literal `"chat_completions"` where the column held `""` — indistinguishable and BE-equivalent (D-5 `""⇒chat_completions`), so A2 holds.
- **Radio vs select:** radio (A1-mandated; both per-option helpers visible simultaneously); `<fieldset><legend>` gives implicit radiogroup semantics.
- **Hide-when-empty / disable:** **neither.** A1 rule 2 forbids disabling `v1/responses`; hiding contradicts the same spirit and the sibling field's always-render convention. Rely on the BE 400 (A5) via the submit catch → `onStatus`. The verbatim A1 helper cannot be extended; a local explanation, if wanted, is submit-time validation in `handleSubmit` (`:328-407`).
- **Badge (F11):** skip — not required by any AC; minimal-additive on the critical substrate.

### Plan corrections
- **BLOCKING B14 — T2.7 keyboard assertion (`phase2-plan.md:81`).** "Keyboard arrow navigation moves selection" cannot pass under happy-dom + `fireEvent` (arrow-key radio movement is browser-internal; `user-event` is absent and adding it violates zero-new-deps). Replace with structural assertions (same `name`, `type="radio"`, focusable, `getByLabelText` resolves, none `disabled`); keep arrow-key as the MANUAL gate NFR-7 already scopes.
- **SHOULD S16 — lane-scope test (`phase2-plan.md:84`):** `ModelForm.apiType.laneScope.test.tsx` asserts about the *ImgGen* lane — wrong-side name. Append `expect(arg).not.toHaveProperty('api_type')` to `ImgGenModelForm.test.tsx:304-313` (beside `:312`) or name it `ImgGenModelForm.apiType.test.tsx`.
- **SHOULD S17 — tsc parity both ways (`phase2-plan.md:102/:111`):** do NOT fix the pre-existing `peak_hour_*` drift while adding `api_type` — reducing the count breaks `tsc-baseline.test.ts` exactly as adding would.
- **SHOULD S18 — F1 props (`phase2-plan.md:20`):** adopt `{ name (required), value, legend (required), options[{value,label,helper}], onChange, testIdPrefix }`; drop `label?`/`helper?`/`disabled?` (duplicates of per-option helper + legend; unconsumed props are TS6133 under `noUnusedLocals`; `disabled?` invites the A1-rule-2 violation). Add `aria-describedby` per option (the one genuinely useful net-new aria); no `role="radiogroup"`, no `aria-label`.
- **SHOULD S19 — F2:** `export type ApiType = 'chat_completions' | 'responses'` in `types.ts` (the `InternalProvider` union `:138` precedent), referenced at all four sites.
- **SHOULD S20 — F4:** form-state field NON-optional (`api_type: ApiType`) so both `setFormData` full-literal branches are tsc-enforced and the add↔edit stale-value leak is closed by construction.
- **Primary-later reuse contract (make explicit in the plan):** (i) the *component* is placement-agnostic — one-line insertion `<ApiTypeRadioGroup name="primary-api-type" legend="…" …/>` after Upstream Model Name (`:670-680`); (ii) **but D-5 rules a primary placement gets a differently-named column** (`upstream_api_type`, `decisions.md:488-490`) — Primary-later binds a NEW form key with its own hydration/payload enumeration; the `api_type` plumbing is secondary-specific; (iii) both payload enumerations are the tsc-enforced gate; (iv) absent ⇒ `chat_completions` via hydration `??` + add-mode default + BE normalization (DTO `omitempty` ⇒ legacy rows arrive `undefined`).
- **NICE N11 —** F10 justification gains the downgrade-correctness argument; optional submit-time validation; one-line reviewer note recording the A4.7 reconciliation.

---

## 8. Focus 7 — Test architecture

### Recommendation
The layered Leg A / Leg B structure is validated against verified house patterns. Fix the two evidence-validity blockers (reachability, volatile-field masking), adopt a scripted SSE fixture builder + 4 byte goldens + key-level matrix, codify the seam-test discipline, and run `mock-realism-audit` on the fixtures before the Leg-A verdict.

### Evidence
- **Seam:** `race_executor.go:44-45`; ~14-16 test files stub the var (counts differ by grep pattern between workers); most save+`t.Cleanup`; **4 files leave stale stubs with no cleanup** (`race_executor_test.go`, `race_interleaved_matrix_test.go`, `race_interleaved_test.go`, `race_response_interleaved_test.go`) — harmless today only because every test assigns its own stub first.
- **Parallelism:** `t.Parallel()` appears 159× repo-wide but **zero in `pkg/proxy` root** (only in pkg/mcp, pkg/proxy/token/*, modelscache/stress, modelcache) — race-free by convention, not enforcement.
- **Capture precedent correction:** the plan's cited `lightllm_test.go:74/:155/:206` and `openai_reasoning_test.go:233-273` are canned-response / path+header asserts — **no outbound-body capture exists in `pkg/providers` today**. The true forced-field capture precedent is `pkg/imggen/handler_test.go:65-101` (`io.ReadAll(r.Body)` `:72`, script table, hit-count, `t.Cleanup(srv.Close)` `:100`). `responses_request_test.go` will be the package's first full-body golden. Golden recorder: `real_streaming_golden_test.go:44` (`-update` → `testdata/real_streaming_golden/*.json`).
- **Volatile fields:** the done-arm final chunk embeds `chatcmpl-<UnixNano>` and `created: time.Now()` (`race_executor.go:1114-1121`) — a literal byte golden is non-deterministic.
- **Hedge:** `race_coordinator.go:935` → `:942/:950` → **`:969-974` spawns BOTH `modelTypeSecond` AND `modelTypeFallback`** — a Layer-2 live run is a 2-upstream double call (confirms D-4's 429 warning).
- **Isolation CONFIRMED:** `connection.go:73-88` `sqlite:<path>` → explicit path; empty → `os.UserConfigDir()/…` `:92-98`. `DATABASE_URL=sqlite:$TMP/dev.db` + `HOME=$(mktemp -d)` isolates both.
- **Gate:** `phase2-gate.sh:31-41` hermetic preamble; steps 1-7 (`:61-140`) match `phase3-plan.md` A4 exactly; expected-fail set `:78-82` = quarantined mcp pair only; step 7 `git archive HEAD` `:125` — **uncommitted FE files are invisible to the gate**.
- **Reachability gap 🔴:** `phase3-plan.md` B1 (`:55-58`) boots the dev proxy **locally** and never verifies the inherited upstream baseURL resolves off-cluster. Secondary resolution inherits the PRIMARY credential's baseURL (`race_executor.go:543`; `resolveWithCredential` `store.go:2675-2691` → `credential_resolution.go:36-39`: `model.InternalBaseURL` else `cred.BaseURL`); 9router credentials are cluster-internal. **Mechanism A copies only the API-key ciphertext — BaseURL is a separate plaintext column that does not travel.** REAL-1's tree covers only 404/405 → parity; a DNS/connect failure would be misread as parity.
- **Key hand-off:** `printenv KEY | launcher` is genuinely no-echo (value never in argv; xtrace prints only the var name), BUT `kubectl exec` "Defaulted container…" advisories can hit stdout and corrupt the stream; `KEY=$(kubectl …)` IS xtrace-expanded under `set -x`.
- **Bounding inconsistency:** D-11 "≤3-4 calls, 60-90s" vs REAL-7 "≤6 total, ≤60s/call".

### AC coverage map (every row ID; leg = A mocked / B real)
| Rows | Test (file) | Leg | Notes |
|---|---|---|---|
| FR-R1..R14 | `responses_request_test.go` goldens + matrix | A | **GAP: R12** (temperature/top_p/metadata) unnamed; **R13 conflict** (strip vs map `include_usage`) |
| FR-N1..N6 | `responses_nonstream_test.go` | A | N1/N2/N6, N3, N4 passthrough, N5 |
| FR-S1..S8 | `responses_stream_test.go` + `race_responses_encrypted_test.go` (T1.18b) | A | S1 dispatch traps; S7 = D-3 chunk |
| FR-T1..T4 | AC-1a..4d | A | AC-2 Real conditional on tool support |
| FR-A1.1..A1.4 | FE-1 vitest rows | A | FE-6b manual keyboard |
| FR-A2.1..A2.4 | FE-2/FE-4 + A2-1..4 | A | |
| FR-A3.1..A3.3 | component-reuse test + D-1 primary pin | A | |
| NFR-1..14 | see worker map | A/B | **GAP: NFR-11 responses-side "no-buffer" assertion unnamed** |
| A2-1..A2-4 | `server_api_type_test.go` + `database_api_type_test.go` + models validation | A | |
| ARC-1..ARC-4 | lane pin / outbound / selection / multi-turn | A | ARC-1 + REAL-5 baseline |
| REAL-1..REAL-7 | manual Leg B | B | REAL-4 conditional; **needs the third arm (B12)** |
| SC1..SC7 | phase-1 test-matrix rows | A | |
| Cannot be mock-proven | real SSE framing, real `call_id`, real 429, real `encrypted_content`, multimodal | B only | degrade honestly |

### Plan corrections
- **BLOCKING B12 — Leg B reachability (`phase3-plan.md` B1/B3, REAL-1).** Add **B1.5 baseURL-reachability pre-check** (`GET {baseURL}/models` from the dev host, recorded, BEFORE the `/responses` probe) and a **third arm**: DNS/connect failure ⇒ transport problem — fix transport (in-cluster throwaway pod, or `internal_base_url` override + public host) and re-probe; **never** classify as parity. A 404/405 verdict is only meaningful from a reached host. Copying the ciphertext does not carry a cluster-internal BaseURL.
- **BLOCKING B13 — T1.18b byte pin (`phase1-plan.md` T1.18b).** Specify volatile-field masking (normalize `id`/`created`, or compare a masked structure) — else the pin flakes on first run and gets wrongly quarantined.
- **SHOULD S12 — FR-R12/R13:** name the R12 golden case; resolve R13 as **strip `stream_options` + usage-always-on-completed** (the coherent reading; FR-R13's "mapped to its Responses equivalent" is satisfied by the terminal-event carrier).
- **SHOULD S13 — seam discipline in plan text:** no `t.Parallel()` on seam-swapping tests; `t.Cleanup` restore mandatory; stub BOTH `newProviderClient` and `newProviderClientWithAPIType` when driving the seam; do not copy the 4 cleanup-less files' style.
- **SHOULD S14 — `mock-realism-audit`** on the fixture set post-authoring, findings filed before the Leg-A pass verdict (the adapter is the client — the fixture must supply every field the parser reads; every unread field is dead surface).
- **SHOULD S15 — harmonize bounding** (calls ≤4-6, one per-call timeout) before the gate report cites them.
- **Golden structure:** 4 full-JSON byte goldens for canonical composites (minimal text turn; reasoning turn with effort→`reasoning`+`include` and reasoning-before-assistant; tool-loop replay with flattened tools + `function_call`/`_output`; multimodal `input_image`) + key-level matrix (`max_output_tokens` both spellings, `tool_choice` ×4, strips, no `previous_response_id`) + a loop-assert `store:false` on every fixture. Determinism: `json.Marshal` sorts map keys; no timestamps/uuids provider-side.
- **Non-vacuity RED set (minimal):** ① dispatch-trap trio (flip parser to `event:` names → RED); ② SC2 primary pin (read `apiType` unconditionally → RED); ③ T1.18b both arms (remove emission → RED; make unconditional → no-details byte-identity arm RED); ④ DTO silent-drop regression **written JSON-over-HTTP so it compiles against base `298d1c7` and is RED there**; ⑤ registry test (delete 036 → RED). Gate step 7 archives HEAD ⇒ commit before gating.
- **Key hand-off spec:** pin `-c CONTAINER` on `kubectl exec` (suppresses the "Defaulted container" advisory); launcher validates stdin (non-empty, charset/length, no "Error from server" prefix) and **fails closed**; run from a script file with `set +x` + history off; report `sha256(key)[:12]` + length only.
- **NICE N12 —** filename drift (`config_apitype_test.go` vs `config_api_type_test.go`); add the NFR-11 responses-side per-delta assertion; record commit-before-gate in `phase3-plan.md` A4.

---

## 9. Focus 8 — Ship & rollback

### Recommendation
Image-only rollback is **genuinely safe in the rollback direction** (proven below), and the ship sequence is right — but **the plan's coexistence premise is false**: daoduc is `Recreate`, so a failed boot migration is a full backup-host outage, and S5 needs an explicit entry condition (render diff + node health).

### Evidence
- **Chart:** `k8s/templates/deployment.yaml:19-24` renders `strategy:` only when `.Values.internalOAuth2.enabled`; daoduc has internal OAuth2 live → `internalOAuth2.strategy: Recreate` (`values.yaml:175`), `maxSurge: 0`, `replicaCount: 1` (`:3`) → **old pod killed before the new starts** (matches the recorded v209 outage shape). `maxUnavailable` is not a chart knob — "the rollout stalls while the old pod serves" is false.
- **Consequences:** (i) no old+new coexistence → the `ALTER TABLE` ACCESS EXCLUSIVE lock has exactly one client on a ~36-row table with a catalog-only default → bounded; the periodic-reconcile write-mutex note is moot (the reconciler starts AFTER `InitializeAll`, `main.go:131` vs `:217`, process-local). (ii) **A failed migration is a hard outage** — recovery is `helm rollback`, itself a second Recreate.
- **Two hosts do not share one Postgres** — per-cluster instances; the primary stays at 035 untouched.
- **Probes:** `GET /healthz` = unconditional `200 "ok"` (`cmd/main.go:677-680`) — no store read; readiness 200 does NOT prove migrations completed. `initialDelaySeconds: 10` / `failureThreshold: 3` / `periodSeconds: 5` (`values.yaml:80-87`) → a crash-looping pod is marked unready after ~25s — the only signal.
- **FE bundle:** `//go:embed static/*` (`pkg/ui/server.go:123`) — pod-local, no CDN, no service worker; stale browser `index.html` cache is the only residue. **`POST /fe/api/config`** writes the `configs` table (migration 017) — 036 touches `models` only.
- **Shutdown:** defer order correct (`errorCounter.Stop` after `defer dbStore.Close()`, `main.go:137-141`, `:334-339`). But `terminationGracePeriodSeconds` is unset (k8s default 30s) while `srv.Shutdown` uses a **5s** context (`:621-623`) against a `writeTimeout` up to 30 min (`:509-517`) → in-flight SSE streams are cut at 5s on every Recreate. Pre-existing.
- **Rollback (OLD image on NEW schema):** `RunMigrations` never rejects an unknown applied version (`migrate.go:112-119`, `:203-224`); `GetAppliedMigrations` `:284` is test-only. Old column lists omit `api_type`; old INSERTs hit `DEFAULT ''`; old UPDATEs preserve it. **Safe.** NEW image on a clean 035 DB re-runs 036 — works. The one trap: a hand-run `.down` without deleting the `schema_migrations` row → the row says applied, the column is missing, every read fails — hence the operator note in S10.
- **CI:** `go test ./... || echo` is swallowed (`docker-ci.yml:104`) — the only real gate is local, and `phase4-plan.md` G1 correctly places `phase2-gate.sh` BEFORE merge. CI `go-version: '1.24'` (`:82`) against a `go 1.26` module relies on toolchain download. Multi-arch **index** tags (`:140-141`) → verify the index digest registry-side, never a per-arch child.
- **Open (cannot verify read-only):** daoduc's node pool — the v210 milestone recorded its rollout held by the k3s-agent-x8 Hetzner node outage; with `replicaCount: 1` + Recreate there is nowhere to schedule if it is still degraded.

### Trade-offs considered
- **In-cluster vs out-of-cluster dev leg:** in-cluster needs no assumption about the credential's BaseURL but requires a pod (the isolated SQLite store then lives in `/tmp` inside it — acceptable); out-of-cluster requires `internal_base_url` override + a publicly resolvable host + the ability to distinguish `dial tcp: no such host` from a genuine 404/405. **Decide by probe, not assumption** — B12's pre-check is the decision procedure.

### Plan corrections
- **BLOCKING B11 — ship premise (`phase4-plan.md` §Risks / assignment).** Replace "old pod (21-col) and new pod (22-col) coexist" with the true shape: `Recreate`, `maxSurge: 0`, `replicas: 1` → no coexistence; a failed migration is a full daoduc outage; recovery = `helm rollback` (a second Recreate, ~23s + pull). Add to P4-R4. **S5 entry condition:** `internalOAuth2.enabled=true` confirmed + `helm template` render diff (ONLY image differs) + `kubectl get nodes` healthy (k3s-agent-x8) — else report the hold rather than force the rollout.
- **SHOULD — pre-flight connectivity probe** recorded before REAL-1 (see B12) — it is both a Leg-B and an S5 concern.
- **NICE N8 —** verify the tag→**index** digest and compare the pod `imageID` to the index digest.
- **NICE N10 —** record `terminationGracePeriodSeconds` unset / 5s `srv.Shutdown` vs 30-min `writeTimeout` so the next rollout does not blame the 22-column change.

---

## 10. Consolidated Reviewer/Planner checklist

### BLOCKING (must-absorb before implementation)
| # | Focus | Correction | Plan anchor |
|---|---|---|---|
| B1 | 1 | `NewProviderWithAPIType` must build the flavoured base via `NewProvider(providerType,…)` and embed `*OpenAIProvider`; override `Name()` | `phase1-plan.md:135` E1/E2 |
| B2 | 1 | Widen `AttachOpenCodeGoAttribution` / `SetDebugContext` / `SetRepairer` / non-stream repairer to capability interfaces | `decisions.md:167-168`; `opencodego.go:334`, `internal_handler.go:392/:399`, `race_executor.go:709` |
| B3 | 2 | Gate `TranslateOpenAIToolChoiceToAnthropic` off on the responses branch; map the CC-native `tool_choice` domain | `phase1-plan.md` D2 table; `race_executor.go:1331-1334` |
| B4 | 2 | Gated typed setters (`ReasoningEffort`, `TopP`, `Metadata`, `max_completion_tokens→MaxTokens`) when `useResponses`; `Extra` is dead | `phase1-plan.md` D2 rows; `race_executor.go:1199-1341` |
| B5 | 4 | Add `Data` to `ReasoningDetailEntry` + `data` extraction in `HydrateReasoningDetails` + round-trip pin (new task) | `decisions.md` D-3; `interface.go:59-65`, `openai.go:997-1033` |
| B6 | 3 | Nil-guard `Response/Choices/Message` in the D-3 done arm | `phase1-plan.md` T1.18b; `openai.go:495-509` |
| B7 | 3 | Emit the D-3 chunk via `buf.AddContent`, not `Add` | `phase1-plan.md` T1.18b; `stream_buffer.go:159-175`, `race_coordinator.go:1333` |
| B8 | 3 | D-10: suppress rows for `*.done` text events; ignore rows; `response.cancelled → error` | `decisions.md:671-716` |
| B9 | 5 | Lock-step = **14** SELECT literals (incl. `modelSelectColumnsPG/SQLite`) + INSERT/UPDATE + 6 scans + 3 dummy scans; matrix test through the strict reads | `phase1-plan.md` §B; `plan-overview.md` C6; `decisions.md:435` |
| B10 | 5 | PG DDL `ADD COLUMN IF NOT EXISTS` (DDL + record are non-transactional) | `phase1-plan.md` A1/A2 |
| B11 | 8 | daoduc is `Recreate` — no coexistence; failed migration = full outage; S5 entry condition (render diff + node health) | `phase4-plan.md` §Risks, P4-R4 |
| B12 | 7/8 | Leg B: B1.5 reachability pre-check + third REAL-1 arm (DNS/connect ≠ parity) | `phase3-plan.md` B1/B3; REAL-1 |
| B13 | 7 | T1.18b byte pin must mask `id`/`created` | `phase1-plan.md` T1.18b; `race_executor.go:1114-1121` |
| B14 | 6 | Replace the keyboard arrow-key automated assertion with structural assertions; arrow-key stays manual | `phase2-plan.md:81` T2.7 |

### SHOULD
S1 factory-level MiniMax+responses refusal + skip the executor MiniMax gate on responses (no general validation allowlist; WARN at POST/PUT for known-incompatible) · S2 `include` unconditional + Leg-B acceptance probe · S3 strip `reasoning.encrypted` from non-responses lanes post-hydration · S4 D-2 completeness (image `detail`, null-content skip, non-leading system, first-encrypted-wins) · S5 Responses provider builds `Message` itself, never `populateReasoningFromDetails` · S6 summary-deltas-wins golden · S7 return-on-terminal + loud-failure guard + WARN-once · S8 D-9 writer attribution correction · S9 defensive tool-call rows · S10 down-file operator note + coalesce in all 14 · S11 `marshalBrokenModel` gains `api_type` · S12 FR-R12 case + FR-R13 resolution (strip) · S13 seam-test discipline · S14 `mock-realism-audit` · S15 harmonize bounding · S16 lane-scope test placement · S17 tsc parity both ways · S18 6-prop contract · S19 `export type ApiType` · S20 non-optional form-state field · S21 rejected-alternative records for B (D-2 rationale precision, transport-shim named) and C (Out-of-Scope `:37` + D-5) · S22 malicious-client statelessness golden.

### NICE
Dead citation `openai.go:1272-1276→:124/:217` · `response_format→text.format`, `parallel_tool_calls`/`user`/`service_tier`, `tools[].strict` · mismatched `event:`/`type` golden · usage-unconditional note · R3 option-value note · per-credential protocol column for a future primary pairing · multi-arch index digest · `handleValidateModel` gap documented · `terminationGracePeriodSeconds` note · badge skip / F10 downgrade argument / submit-time validation · filename drift / NFR-11 responses-side assertion / commit-before-gate · one-call seam delegation through the var.

---

## 11. Adjudications, confidence, and open questions

### Worker conflicts resolved on evidence
1. **D-3 chunk: `buf.Add` (placement worker, NICE) vs `buf.AddContent` (SSE worker, BLOCKING) → `AddContent`.** The placement worker's rationale ("so normalizers never see it") does not hold: normalizers are applied by `handleInternalStream` *before* buffering (`:968-971`), not by the buffer method. The SSE worker's rationale is concrete and doubly corroborated: the coordinator's winner gate checks `HasModelContent` (`race_coordinator.go:1333`), and the codebase already treats reasoning details as usable model output (`usableModelOutput` `:806-813`; `responseHasUsableContent` `:817` **[×2]**). `Add` would discard an encrypted-only stream as "empty upstream response". Residual: the chunk counts as model content — semantically correct.
2. **`include` conditional-on-replay (placement) vs unconditional (data-flow) → unconditional.** A replay-only trigger never fires on a fresh conversation (no prior reasoning to carry), so turn 1 would return no `encrypted_content` and continuity would be dead from the start. The placement worker's 400 concern on non-conformant upstreams is real but belongs to the wire-shape gate: Leg B B3 must probe `include` on a non-reasoning model and report 400-vs-ignored.
3. **MiniMax exclusion: factory refusal (placement) vs no-validation-allowlist (schema/ship) → both, at different layers.** Factory refusal for `minimax`+`responses` is narrow and mirrors the existing not-implemented posture; a general save-time provider allowlist is rejected (no introspectable registry; blocks the primary follow-up); WARN-only at POST/PUT for known-incompatible. The executor's MiniMax translation gate must additionally be skipped on the responses branch (it is keyed on model identity, not the constructed provider).
4. **Replay break location:** my dispatch hypothesis ("broken at `parseOpenAIMessages`") was **wrong** — that function is log-only. The break is at `HydrateReasoningDetails` (`openai.go:997-1033`). The correction stands; the mechanism is corrected.
5. **Rolling-update premise:** my dispatch framing ("what could bite during the rolling update") inherited the plan's (and the v208 blueprint's) RollingUpdate assumption. The worktree chart renders `Recreate` when internal OAuth2 is enabled, which daoduc runs. The correction (B11) replaces the premise; the blueprint note "default chart renders NO spec.strategy" predates the conditional and should be refreshed by the blueprinter.
6. **Stub count:** 14 (test worker, enumerated) vs 16 (placement worker, grep) — immaterial; the load-bearing invariant is zero `t.Parallel()` in `pkg/proxy` root + cleanup discipline (S13).

### Confidence
**High** — placement (A/B/C), the three request-side loss points, the D-3 defects, the 14-literal lock-step, and rollback safety are each code-traced with file:line and, where workers overlapped, independently corroborated. **Medium-High** — the `Recreate` chart shape (worktree-cited; confirm with `helm template` before S5). **Assumption that would flip the recommendation:** if the race lane's typed request were already carrying the dropped fields on some path the trace missed, B3/B4 would shrink to documentation — the trace found zero read sites, so this is unlikely.

### Gaps
None — all 8 nodes reported with evidence; no re-dispatch was needed.

### Decisions pending (leader)
1. **Ship S5 entry condition:** proceed S1-S4 (merge/promote/CI/digest) and gate S5 on `helm template` render diff + `kubectl get nodes` (k3s-agent-x8), or hold the whole ship until the node pool is confirmed healthy? I would proceed to S4 and gate S5 — the Recreate shape makes a forced rollout on a degraded pool a guaranteed outage.
2. **Typed-request interface widening (B4):** adding `ReasoningEffort`/`Metadata` to `ChatCompletionRequest` is additive (omitempty, nil ⇒ byte-identical) but it IS an interface change on `pkg/providers`. I would take it (the alternative — a raw-body handle — re-opens the statelessness leak); confirm the leader accepts the additive interface change.

### Open questions (resolved by Leg B / pre-flight, not by more analysis)
- Does the opencode gateway accept `include:["reasoning.encrypted_content"]` on a non-reasoning model (ignored vs 400)? → B3 wire-shape probe.
- Are client-supplied `summary` items on reasoning input accepted? → Leg B; gates the summary-mapping follow-up.
- Is daoduc's node pool healthy (k3s-agent-x8)? → S5 pre-flight.
