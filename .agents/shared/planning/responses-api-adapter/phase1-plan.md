# Phase 1: Backend — `api_type` Flag End-to-End + `/v1/responses` Wire Adapter + Unit Tests

**Commission:** wi-ac82df5d · **Worktree:** `…-wt-responses-api-adapter` · **Base:** `latest@298d1c7a`
**Sources:** `research-backend-binding.md` (BB), `research-provider-reasoning.md` (PR), `research-frontend.md` (FE), `architecture-recommendation.md` (AR — the Architect's blocking corrections, `69a6e14`; §10 = consolidated checklist). Decisions by ID: `decisions.md` (D-1..D-11).

---

## Objective

Persist a per-model `api_type` on the **secondary upstream binding** and let that binding speak the OpenAI **`/v1/responses`** protocol — request translation, non-stream, SSE, errors, usage — entirely **inside** `pkg/providers` (D-2), selected at the executor construction seam (D-1) **only** when the secondary attempt is in play. With `api_type` absent or `chat_completions`, every existing path is byte-identical.

**This phase is the whole backend.** It is one lock-step unit: migration ↔ `ModelConfig` ↔ store (21→22 columns) ↔ admin DTO must move together, and the provider + executor seam are the new surface.

---

## Components (file:line in worktree)

### A. Flag persistence (backend-binding §1–§5, §8)

| Step | Component | Location | Change |
|------|-----------|----------|--------|
| A1 | **Migration 036 (sqlite up/down)** | new `pkg/store/database/migrations/sqlite/036_add_api_type.up.sql` / `.down.sql` | Up: `ALTER TABLE models ADD COLUMN api_type TEXT NOT NULL DEFAULT '';` (021 precedent, BB §2 lines 63-73). SQLite has **no `IF NOT EXISTS` for `ADD COLUMN`** — keep the 021 form; the DDL-vs-`recordMigration` residual window is dev-only (AR B10/§6: DDL and the `schema_migrations` insert are separate non-transactional `ExecContext` calls, `migrate.go:145`/`:170`). Down: `ALTER TABLE models DROP COLUMN api_type;` **plus the operator note verbatim** `DELETE FROM schema_migrations WHERE version='036';` (031 down precedent `:6-10` — without it a hand-run down leaves the row and the next boot silently skips the re-add) (AR S10) |
| A2 | **Migration 036 (postgres up/down)** | new `pkg/store/database/migrations/postgres/036_add_api_type.up.sql` / `.down.sql` | Up: `ALTER TABLE models ADD COLUMN IF NOT EXISTS api_type TEXT NOT NULL DEFAULT '';` — **idempotent** (002/003/005/007 house form) because a kill between the DDL and the version record would otherwise fail the next boot with `duplicate column name` → `log.Fatalf` crash-loop (AR B10). Down: drop + the same `schema_migrations` operator note (AR S10). PG≥11 catalog-only fast default (PG17 per POK); no in-repo PG version pin — document |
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
- **No general provider allowlist** at validation (AR §6): known-incompatible providers (minimax/9router/anthropic/gemini/typesafe) + `responses` → **WARN only** at POST/PUT (C3/C5); the narrow runtime backstop is the factory-level MiniMax refusal (E1, AR S1) + the executor MiniMax-gate skip (E5).
- **PUT is a full-row replace, not a merge** (`server.go:2027-2048`): an absent `api_type` yields `""` and clears a stored `responses`. Pre-existing contract for every field; the FE always-send covers the FE — document it for direct API clients (AR §6).
- NICE (documented, not fixed here): `handleValidateModel` (`server.go:2310-2369`) never calls `ValidateKindRules`, so the FE validate button reports `responses`-without-secondary as valid — inherited gap (AR N9).

### B. Store plumbing — 21 → 22 columns, restated as the FULL lock-step unit (AR B9/§6: **14 SELECT column-list literals**, 6 scans, 3 dummy scans, 2 bind lists, 1 struct, 4 mappings, 2 INSERT/UPDATE + placeholder renumbering)

| Step | Component | Location | Change |
|------|-----------|----------|--------|
| B1 | `dbModelRow` struct | `store.go:522-556` (`SecondaryUpstreamModel` :543-544) | Add `APIType string` |
| B2 | Scan lists × **6** | `scanModelsContext` `:1007-1029`; `getModelRowByID` `:1134-1155`; `GetModelByName` `:1218-1239`; `getModelStrict` `:1416-1437`; `GetTruncateParams` `:1499-1520`; `GetFallbackChain` `:1549-1570` | Add the 22nd `&dbModel.*` target to each (AR §6 definitive list; supersedes the BB §10.2 subset) |
| B3 | Mapping sites × **4** | `scanModelsContext` `:1034`; `getModelRowByID` `:1161`; `GetModelByName` `:1245`; `dbModelRowToConfig` `:1374` | Map `APIType` into `ModelConfig` at each |
| B4 | Dummy scans × **3** | `AddModel` `:1636`; `UpdateModel` `:1784`; `RemoveModel` `:1862` | **21 → 22 `&dummy` args** each |
| B5 | Bind lists × **2** | `AddModel` INSERT `:1656-1678` (20 args); `UpdateModel` `:1803-1824` (19 + id) | Bind `model.APIType`; arg order matches the query builder |
| B6 | Query builder SQL | `querybuilder.go`: INSERT `:94-100` (PG, `$1..$20`) / `:121-125` (SQLite); UPDATE `:136-157` (`$16`→`$20` renumber) / `:159-180` | Add `api_type` column + value; **renumber placeholders** where the new column shifts later ordinals |
| B7 | **SELECT literals — 14 total** | `querybuilder.go` ×8: `GetModelByID` `:194-212`, `GetModelByName` `:218-236`, `GetAllModels` `:242-260`, `GetEnabledModels` `:266-284` (×2 dialects); `store.go` ×4: `getModelRowByID` `:1115-1121` + `:1124-1130`, `GetModelByName` `:1199-1205` + `:1208-1214`; **shared strict-read consts ×2: `modelSelectColumnsPG` `:1346-1351`, `modelSelectColumnsSQLite` `:1353-1358`** | Add `coalesce(api_type, '')` to **all 14** (house style; AR S10). **The consts are the outage path:** `modelSelectColumns*` → `modelSelectQuery` → `GetModelStrict`/`GetModelByNameStrict` (`:1455`/`:1461`) → the cache decorator's single-row fill (`modelscache/models.go:520/:559/:910`); scan-at-22 with SELECT-at-21 ⇒ `sql: expected 21 destination arguments` → `markUnhealthy()` → **503 `config_store_unavailable` on every model-dependent request** |
| B8 | Cache decorator | `pkg/modelscache/models.go` (BB §3 line 108) | **No change** — whole-`ModelConfig` values; `modelscache/copy.go:62` is `cp := *m` (field propagates automatically); strict-fill contract intact (BB §3 line 234) |

> **Failure mode to guard (two):** (1) the THREE dummy scans (B4) must all grow to 22 together or AddModel/UpdateModel/RemoveModel fail at runtime (BB §10.2); (2) the **shared strict-read consts** (B7) must grow WITH the scans or every model-dependent request 503s — the 22-col matrix test MUST run through `GetModelStrict`/`GetModelByNameStrict` (the only path that catches a consts omission) and a **site-count lock-step test** must assert the literal counts (AR B9). `decisions.md:435` cites stale scan starts (`:1152/:1236/:1517/:1567`) — the actual starts are the B2 list (decisions worker to correct). No `SELECT *` exists in `pkg/store/database` (AR §6), and PG's `ON CONFLICT DO UPDATE` preserves `api_type` on upsert (SQLite `INSERT OR REPLACE` resets it — dev-only caveat).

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

**S11 — parity-harness completeness:** `pkg/ui/kind_rules_parity_test.go`'s payload builder `marshalBrokenModel` enumerates fields explicitly (`:148-165`, secondary at `:160`) — it MUST gain `api_type` or every parity case silently omits the new gate (AR S11).

### D. Responses provider — provider-internal translation (provider-reasoning §1–§9; D-2; AR §2–§5 corrections absorbed)

New files in `pkg/providers/` (coordinator/buffer/relay untouched; executor = the seam + gated setters + ONE additive emission — D-2 as corrected by AR B1–B5):

| Step | File | Content |
|------|------|---------|
| D1 | new `responses.go` | `type ResponsesProvider struct { *OpenAIProvider; … }` — **B1 construction:** built by `NewProviderWithAPIType` which calls the existing `NewProvider(providerType, apiKey, baseURL)` switch (single source of identity — flavour flags preserved), type-asserts `*OpenAIProvider`, and embeds it; **overrides `Name()`** to return the real `providerType`. Endpoint POST `{baseURL}/responses` — baseURL ends in `/v1` per credential convention (PR §2 line 56); path appended in-provider exactly as `openai.go:126`/`:221` append `/chat/completions`. `processStream`/`sendDoneEvent` are the TEMPLATE, not the source (CC grammar, closure-local state — AR §2) |
| D2 | new `responses.go` | **Request translation CC → Responses** (`buildResponsesRequest(req *ChatCompletionRequest)`, explicit allowlist body — do NOT forward the whole client map; the imagegen forced-field lesson; the allowlist is the SINGLE statelessness enforcement point) |
| D3 | new `responses_stream.go` | **SSE translation** Responses → `StreamEvent` (mirror `processStream` structure `openai.go:379-712`; full D-10 table below incl. AR B8 suppress/ignore rows) |
| D4 | new `responses.go` | **Non-stream translation** Responses JSON → `ChatCompletionResponse` — the provider builds `Choices[0].Message` ITSELF; **MUST NOT call `populateReasoningFromDetails`** (`openai.go:960` NILS `ReasoningDetails`) (AR S5) |
| D5 | new `responses.go` | **Error translation** → `*ProviderError` (D-9 + AR S8 record correction below) |
| D6 | new `responses.go` | **Usage translation** → `providers.Usage` (D-6) |

**B2 — capability widening (AR B2):** the four concrete-type assertion sites must move to capability interfaces so the embedded provider's kind-checked behaviour survives on the responses wire: `AttachOpenCodeGoAttribution` (`opencodego.go:334` hard-asserts `*OpenAIProvider` — without this `x-opencode-session`/UA are silently lost on the flagship opencode secondary), `SetDebugContext`/`SetRepairer` (`internal_handler.go:392`/`:399`), non-stream repairer wiring (`race_executor.go:709`). Sites assert `interface{ SetSessionAttribution(SessionAttribution) }` / `SetDebugContext` / `SetRepairer`; `ResponsesProvider` delegates each to the embedded base.

**B4 — typed-request starvation (LEADER RULED ACCEPTED — additive `ChatCompletionRequest` widening, `omitempty`, nil ⇒ byte-identical by construction):** `convertToProviderRequest` (`race_executor.go:1199-1341`) is the lossy boundary — it has **zero read sites** for `top_p`, `metadata`, `reasoning_effort`, `max_completion_tokens`, `response_format`, `parallel_tool_calls`, `user`, `seed`, …, and `Extra` is `json:"-"` populated only from a literal `body["extra"]` key (`interface.go:44`; `:1336-1338`) — **a dead wire surface; no D2 row may assume `Extra` reachability**. Fix with **gated post-conversion setters fired only when `useResponses`** (the proven `ReasoningSplit` pattern, `race_executor.go:682-690`): `ReasoningEffort` (NEW typed field), `TopP` (EXISTING field, never set on this lane today), `Metadata` (NEW typed field), and the `max_completion_tokens → req.MaxTokens` fallback. Every non-responses lane stays byte-identical (nil ⇒ omitempty). This is interface D-2 rationale: the alternative (raw-body handle) re-opens the `store`/`previous_response_id` statelessness leak (AR §5, leader ruling #1).

**D2 — request translation, exact mapping (binding; re-specified by AR §3 against the REAL input domain of the typed request — rows below marked 🔧 were unreachable as originally written):**

| CC input | Responses output | Note |
|----------|------------------|------|
| leading `role:"system"` message(s) | `instructions` (joined `"\n\n"`, order preserved) | system+developer ordering: system → `instructions`; `developer`-role messages → `input` items `{role:"developer"}`, in position |
| **non-leading `system` messages** 🔧S4 | `input` item `{role:"system", content}` | Responses accepts system input items mid-conversation; unspecified before, now defined |
| `model` (= `req.Model`, the secondary model name) | `model` | `internalModel` already flows via `convertToProviderRequest` (`race_executor.go:666-670`) |
| text content part | `{type:"input_text", text}` | within a `message` item |
| `image_url` part 🔧S4 | `{type:"input_image", image_url:<string>, detail}` | Responses `input_image.image_url` is a STRING — convert the `ImageURL{URL,Detail}` object (`interface.go:112-122`, conversion evidence `:1225-1232`), `detail` as sibling; `image_url`-as-string silently lost today |
| assistant message text | `{type:"message", role:"assistant", content:[{type:"output_text", text}]}` | **skip assistant messages with empty content AND no tool_calls** 🔧S4 (would emit an empty `output_text` item) |
| **reasoning before assistant output (D-3)** | `{type:"reasoning", ...}` item emitted **BEFORE** the assistant output item it precedes | ordering is binding; encrypted_content carried when echoed; **first-encrypted-wins restated here in the table** 🔧S4 (was prose-only) |
| assistant `tool_calls[]` | `{type:"function_call", call_id, name, arguments}` items | |
| `role:"tool"` message with `ToolCallID` | `{type:"function_call_output", call_id, output}` | `ToolCallID` `interface.go:73` |
| `tools[{type:"function",function:{name,description,parameters}}]` | `[{type:"function", name, description, parameters}]` | **flatten** function fields to top level |
| **`tool_choice`** 🔧B3 | **native map: `"auto"|"none"|"required"` literal; `{type:"function",function:{name}}` → `{type:"function", name}`** | **Gate `TranslateOpenAIToolChoiceToAnthropic` OFF on the responses branch** — the executor mangles it (`none→auto`, `required/any→any`, named→`{type:"tool",name}`, `race_executor.go:1331-1334` → `translator/tools.go:67-103` [×2]) BEFORE any provider sees it; the decision is known at `:536-563`, BEFORE conversion at `:667`. Golden asserts the CC-native domain |
| `max_tokens` / `max_completion_tokens` 🔧B4 | `max_output_tokens` | `max_tokens` propagates (`:1295-1306`); **`max_completion_tokens` is NOT read by conversion** → gated fallback `req.MaxTokens` (B4 setter) |
| `reasoning_effort` 🔧B4 | `reasoning:{effort:<v>}` | **NOT in `Extra`** — `Extra` is `json:"-"` + populated only from a literal `body["extra"]` key (dead surface, `interface.go:44`/`:1336-1338`). NEW typed field `ChatCompletionRequest.ReasoningEffort` + gated post-conversion setter when `useResponses` (`ReasoningSplit` pattern `:682-690`). **LEADER RULED ACCEPTED** (additive widening, nil ⇒ byte-identical) |
| `include` 🔧S2 | `include:["reasoning.encrypted_content"]` **UNCONDITIONALLY** (with `store:false`) | Adjudicated AR §11: a replay-only trigger never fires on a fresh conversation (no prior reasoning to carry) ⇒ continuity dead from turn 1. Leg B B3 probes 400-vs-ignored on a non-reasoning model |
| `temperature`, `stream` | same keys | propagate through conversion (`:1295-1306`) |
| `top_p` 🔧B4 | same key | **dropped by `convertToProviderRequest`** (zero read sites) → gated setter using the EXISTING `TopP` field (never set on this lane today) |
| `metadata` 🔧B4 | same key | **dropped by conversion** → NEW typed field `Metadata` + gated setter (B4) |
| `store` | **`false` ALWAYS** | never `previous_response_id`; client `store`/`previous_response_id` never reach the typed struct — enforcement is THIS allowlist builder; malicious-client golden (S22) proves it |
| `n`, `logprobs`, `stream_options` (incl. `include_usage`), `stop`, `presence_penalty`, `frequency_penalty`, `logit_bias`, `seed` 🔧S12 | **stripped** | not Responses parameters (parity-preserving — the CC lane drops them today too, AR §3). **FR-R13 resolved: strip `stream_options`; usage-always-on-`completed`** is the coherent reading — the terminal event is the `include_usage` carrier. Usage still mapped to the final CC chunk (D-6) |
| NICE N2 🔧 | `response_format → text.format`; pass `parallel_tool_calls`/`user`/`service_tier`; carry `tools[].strict` (new field on `Tool`) | client-intent loss, not 400 risk — optional pass, implement if cheap (AR N2) |
| any other unknown top-level key | **not forwarded** (allowlist body) | avoid Responses 400s on junk |

**D3 — SSE translation, dispatch on the JSON `type` field (never on `event:` names — Responses is pure `data:` framing, PR cross-cutting note 6). Full event→action table per AR B8/§4 (◆ rows are the deltas absorbed; **the provider-local parser is `data:`-only, 10MB cap `openai.go:380-381` mirror, JSON-`.type`-exclusive dispatch, terminal latch, WARN-once unknown, LOUD post-loop guard**):**

| Responses event (`data` JSON `.type`) | Action / emit `StreamEvent` |
|---------------------------------------|------------------------------|
| `response.created` / `in_progress` / `queued` | **ignore-known** (no emission) |
| `response.output_item.added` (message / reasoning) | **ignore** (message); reasoning row omitted — nothing to emit |
| `response.content_part.added` / `.done` | **ignore** |
| `response.output_text.delta` | `{Type:"content", Content:<delta>}` (first content event → the executor emits the CC role chunk, `race_executor.go:930-947`; provider must not double-emit role) |
| `response.output_text.done` | **SUPPRESS** — carries the FULL text; naive emission doubles client output (AR B8) |
| `response.reasoning_summary_part.added` | **ignore** |
| `response.reasoning_summary_text.delta` / `reasoning_text.delta` | `{Type:"thinking", ReasoningContent:<delta>}`; **double-emit rule: after the first `reasoning_summary_text.delta`, ignore `reasoning_text.delta` for the stream (summary-deltas-wins)** — golden emits BOTH and asserts one thinking channel (AR S6) |
| `response.reasoning_summary_text.done` / `reasoning_text.done` | **SUPPRESS** (same full-text doubling hazard) |
| `response.output_item.added` (item.type `function_call`) | assign monotonic positional `index` by `item_id`; `{Type:"tool_call", ToolCalls:[{Index,ID:call_id,Type:"function",Function:{Name:name,Arguments:""}}]}` — **id+name on the FIRST delta** (openai.go accumulates id only when non-empty :645-647, name :650-652); `call_id` (not `item_id fc_…`) is the echoed `tool_call_id` ✓ |
| `response.function_call_arguments.delta` | `{Type:"tool_call", ToolCalls:[{Index, Function:{Arguments:<delta>}}]}` (verbatim concat, JSON string); **unseen `item_id` ⇒ synthesize the next index and emit** (AR S9 defensive) |
| `response.function_call_arguments.done` | no-op |
| `response.output_item.done` (function_call) | assembly source for the done response; **defensive: never-streamed name ⇒ emit a late `{index,id,function:{name}}` delta** (AR S9) |
| `response.output_item.done` (message) | **ignore** |
| `response.output_item.done` (reasoning) | capture `encrypted_content` + `id` → `ReasoningDetails` (entry `type:"reasoning.encrypted"`); NO summary re-emit |
| `response.completed` | done, finish `stop`, usage; **RETURN immediately on the terminal latch** (no trailing-byte exposure — AR S7) |
| `response.incomplete` | done, finish `length`; then return |
| `response.failed` / `response.error` | `{Type:"error", Error:<message>}` (D-9); before first byte → return a Go error from `StreamChatCompletion` (HTTP-status path) |
| `response.cancelled` | **`{Type:"error", …}`** — must NOT map to done/stop (AR B8) |
| unknown `type` | **forward-skip + WARN-once** (first occurrence only); **LOUD error `dataLines > 0 && recognized == 0` ⇒ `"protocol mismatch — dispatch on JSON .type?"`** — the dispatch-trap signature (a CC struct unmarshals every Responses frame to zero-value ⇒ silent EOF, indistinguishable from truncation) must never pass unnoticed (AR S7/R5) |

**D-3 emission contract (AR B6/B7/B13 — binding on the provider AND the executor done arm):**
- **Nil-guard (B6):** the done-arm emission fires only when `event.Response != nil && len(event.Response.Choices) > 0 && Choices[0].Message != nil && len(Message.ReasoningDetails) > 0` — the degenerate usage-only done (`openai.go:495-509`) has **nil Choices** and flows through this SHARED arm for ALL providers; unguarded code panics production streams.
- **Emission method (B7):** emit via **`buf.AddContent`, NOT `buf.Add`** — an encrypted-reasoning-only stream must pass `HasModelContent` (`stream_buffer.go:159-175`) at the coordinator's winner gate (`race_coordinator.go:1333`; `usableModelOutput` already counts reasoning details `:806-813`); `Add` would discard it as "empty upstream response". Insert **after `toolCallBuffer.Flush()`** and **before** the final-chunk `buf.Add`.
- **Byte pin (B13):** the final chunk embeds `chatcmpl-<UnixNano>` + `created: time.Now()` (`race_executor.go:1114-1121`) — the golden uses a **masked-structure compare** (normalize `id`/`created`), never literal bytes.
- **D2 pin intact:** details ride inside `Response.Message.ReasoningDetails` — no new `StreamEvent` field (`TestStreamEvent_NoReasoningDetails` `interface_test.go:150-165` marshals a thinking event with nil `Response` and stays green).

- Scanner mirrors `openai.go:380-381` (10MB), skip empty, only `data:` lines. **No `[DONE]` terminal** — Responses ends on `response.completed`/`incomplete`/`failed` (terminal latch ⇒ return; no latch ⇒ error `"responses stream ended without a terminal event"`, now with the loud-mismatch guard above).

**D4 — non-stream translation:**
- `output[]` items: `message` (concatenate `output_text` → `choices[0].message.content`), `reasoning` (summary text → `reasoning_content`; `encrypted_content` → typed carrier with entry `type:"reasoning.encrypted"`), `function_call` (→ `tool_calls` with positional index).
- **The provider builds `Choices[0].Message` itself and MUST NOT call `populateReasoningFromDetails`** (`openai.go:960` NILS `ReasoningDetails` — blob dropped, not corrupted) (AR S5).
- `finish_reason`: any `function_call` ⇒ `"tool_calls"`; `status:"incomplete"` w/ `max_output_tokens` ⇒ `"length"`; else `"stop"`.
- **Emit CC-keyed usage** `prompt_tokens`/`completion_tokens`/`total_tokens` (not Responses keys) — `handleNonStreamResult` reads those keys only (`handler.go:2167-2175`, PR §8 line 186). Non-stream twin survives verbatim: `json.Marshal(resp)` (`race_executor.go:739-744`) → buffer → `finalBody` written VERBATIM (`handler.go:2121-2123`; the map unmarshal `:2150` is usage-only) — no custom marshaler exists in `pkg/providers`, so the typed `Data` field rides `omitempty` (AR §4/§5).
- Surface `id`/`model`/`created`.

**D5 — errors (D-9 + AR S8 record correction):**
- Non-stream HTTP `>=400`: decode Responses error envelope `{error:{message,type,code}}` → `ProviderError{StatusCode, Message, ErrorType, ErrorCode}` (PR §2 lines 73-75). Retryable = `429` or `500/502/503/504` (mirror `openai.go:329-335`); 429 parse `Retry-After` (reuse `parseRetryAfter` `openai.go:730-753`).
- In-stream `response.failed`/`response.error`: map `response.error.{code,message}` → error event; **keep `ProviderError.Message` populated with the upstream message** so `isModelNotInPlanBody` (`cred_failover_class.go:233-244`) and the model-not-in-plan vocabulary stay reachable (PR §7 line 172). Preserve status so `memberAdvanceBlocked` (`:202-210`) still classifies 400/413/415/422 as client-attributable.
- **S8 — post-commit writer attribution (correct the record, not the path):** post-commit errors surface via the `streamResult` Done-case inline envelope (`handler.go:1804-1815`: content-so-far + one error event + **no `[DONE]`**), NOT `sendSSEErrorUpstream` (`:650-658`) — same wire shape, but upstream type/code passthrough differs; this is pre-existing behaviour shared with ALL providers, unchanged by this commission. Pre-first-byte failures use the real HTTP status via `sendErrorUpstream` (`:600-608`).

**D6 — usage (D-6):** `input_tokens`→PromptTokens, `output_tokens`→CompletionTokens, `total_tokens`→TotalTokens. `*_tokens_details` dropped by default (single `Usage` holds three ints, `interface.go:143-147`; additive extension noted, not built).

### E. Construction knob + executor read (D-1 / D-2; backend-binding §6 line 187, provider-reasoning §3 lines 88-91; AR §2 corrections absorbed)

| Step | Component | Location | Change |
|------|-----------|----------|--------|
| E1 | Typed factory (**B1**) | `pkg/providers/factory.go:52-166` | Add `NewProviderWithAPIType(providerType, apiKey, baseURL, apiType string) (Provider, error)`: **calls the existing `NewProvider(providerType, apiKey, baseURL)`** (single source of identity — flavour flags preserved), **type-asserts `*OpenAIProvider`**, and returns `&ResponsesProvider{OpenAIProvider: base, …}` with **`Name()` overridden to the real `providerType`**; `apiType != "responses"` → returns the base unchanged. **S1 backstop:** `providerType == minimax && apiType == "responses"` → **error** (mirrors the typesafe/9router not-implemented posture, `factory.go:84`/`:162`) — the only validation-layer refusal; no general provider allowlist (AR §6) |
| E2 | Executor seam var (**N-seam, one call**) | `pkg/proxy/race_executor.go:45` (sibling of `newProviderClient`) | Add `var newProviderClientWithAPIType = func(providerType, apiKey, baseURL, apiType string) (providers.Provider, error) { if apiType == models.APITypeResponses { return providers.NewProviderWithAPIType(…) } return newProviderClient(providerType, apiKey, baseURL) }` — the **empty-`apiType` path routes through the `newProviderClient` VAR** so the ~14-16 existing test stubs keep applying on the shared call site; **ONE call at `:614`** replaces E4's two-call branch (AR N-seam). Test-seamable; stub BOTH vars when driving the seam (S13) |
| E3 | Secondary-branch read (**apiType hoisted**) | `race_executor.go:536-563` (branch; `modelConfig` from `directGetModel` `:540`) | **Declare `var apiType string` BEFORE the secondary-block scope** (`:514`) and set it inside the branch — a block-scoped local dies before `:614` (AR B1). `apiType = models.NormalizeAPIType(modelConfig.APIType)`; extend the `[SECONDARY]` log (`:546-547`) and optionally the `race_secondary_model_used` event (`:549-561`) with `api_type` |
| E4 | Construction decision (**one call**) | `race_executor.go:606-617` (`newProviderClient(...)` `:614`) | Replace the call with **`newProviderClientWithAPIType(provider, apiKey, baseURL, apiType)`** — the empty path inside the wrapper hits the `newProviderClient` var verbatim ⇒ primary + all non-responses secondaries byte-identical; the responses path constructs the embedded provider |
| E5 | MiniMax gate (**S1 — skip on responses**) | `race_executor.go:642-690` (gate `:650-664`; `ReasoningSplit` setter `:687-690`) | **CORRECTED by AR §2:** the gate is keyed on MODEL IDENTITY (`raceIntProviderIsMiniMax(cfg, req.modelID)`, `:82`/`:91`), NOT the constructed provider — a MiniMax model with a `responses` secondary WOULD get translator mutations AND a ResponsesProvider. **Skip the translation gate AND the `ReasoningSplit` setter when `useResponses`** (add `&& !useResponses`); the factory refusal (E1) is the narrow backstop. Decisions.md documents the exclusion; nothing enforces it today |
| E6 | Provider call sites (**B6/B7 absorbed**) | `handleInternalStream` `race_executor.go:692-698`; `handleInternalNonStream` `:713-725` (`provider.ChatCompletion` `:717-725`) | **`handleInternalNonStream` unchanged.** `handleInternalStream` gets **one additive emission** in its done arm (`:1082-1156`): a dedicated `delta.reasoning_details` CC chunk emitted immediately **before** the finish chunk, **nil-guarded** on `event.Response != nil && len(Choices) > 0 && Choices[0].Message != nil && len(Message.ReasoningDetails) > 0` (the degenerate usage-only done `openai.go:495-509` has nil Choices — the shared arm serves ALL providers), **via `buf.AddContent`** (not `Add` — the encrypted-only stream must pass `HasModelContent` at the winner gate `race_coordinator.go:1333`) inserted **after `toolCallBuffer.Flush()`** and before the final-chunk `buf.Add` (D-3 streaming encrypted continuity, AR B6/B7); everything else unchanged. D2 pin intact (details ride inside `Response.Message`, no new `StreamEvent` field); `streamResult` untouched; `extractStreamChunkContent` ignores `delta.reasoning_details` ⇒ not persisted in the request log |
| E7 | Capability widening (**B2**) | `opencodego.go:334`; `internal_handler.go:392`/`:399`; `race_executor.go:709` | Move the four concrete-type assertions (`AttachOpenCodeGoAttribution` `.(*OpenAIProvider)`, `SetDebugContext`, `SetRepairer`, non-stream repairer wiring) to capability interfaces `interface{ SetSessionAttribution(SessionAttribution) }` / `SetDebugContext` / `SetRepairer`; `ResponsesProvider` delegates each to the embedded base's kind-checked methods. Without this the responses lane silently loses OpenCode attribution, debug-buffer saving, and non-stream tool repair (the flagship opencode secondary) |
| E8 | Encrypted-strip on non-responses lanes (**S3**) | post-hydration, gated by the E4 branch | After `convertToProviderRequest` hydration, **strip `reasoning.encrypted` entries from `ChatMessage.ReasoningDetails` on NON-responses lanes** (when `!useResponses`) so a client-echoed blob never re-marshals into outbound CC bodies of MiniMax/other CC upstreams (cross-provider hazard [×2], AR §5 — today `{type,id}` already ride out; `Data` would newly carry the blob) |

---

## Ordered Tasks with Dependencies

| # | Task | Depends on | Acceptance |
|---|------|------------|------------|
| **T1.1** | Create migration 036 SQL (sqlite+postgres up+down) + append registry entry | — | Files exist in both dialect dirs; PG up uses `ADD COLUMN IF NOT EXISTS`, both downs carry the `DELETE FROM schema_migrations WHERE version='036'` operator note (B10/S10); `migrate.go` slice ends `{"036","036_add_api_type.up"}`; dev boot applies 036 |
| **T1.2** | Add `ModelConfig.APIType` + consts + `NormalizeAPIType` | — | Compiles; `NormalizeAPIType("")=="chat_completions"` |
| **T1.2b** | **B5 — reasoning hydration:** `Data string json:"data,omitempty"` on `ReasoningDetailEntry` (`interface.go:59-65`) + `"data"` extraction in `HydrateReasoningDetails` (`openai.go:1018-1033`) + round-trip pin. **The replay is dead without it.** (NICE N1: correct the D-3 dead citation `openai.go:1272-1276` → `:124`/`:217` — stale-import artifact, the file is 1,133 lines) | — | Client-echoed `reasoning_details[].data` survives hydration into `ChatMessage.ReasoningDetails[].Data`; round-trip pin green; existing `interface_test.go:14-60`/`:71-110` untouched (no custom marshaler exists) |
| **T1.3** | Validation: `Validate()` gate + `ValidateKindRules` rejections + store mirror + `Copy()` + **WARN-only known-incompatible providers at POST/PUT (S1/validation)** | T1.2 | Rule (A5/A6/A7) enforced in all three sites; `Copy()` carries field; minimax/9router/anthropic/gemini/typesafe + responses WARN (not reject) |
| **T1.4** | Store plumbing 21→22: struct + 6 scans + 3 dummy scans + 4 mappings + 2 bind lists (B1–B5) | T1.2 | No scan/arg mismatch; round-trip works |
| **T1.5** | Query builder: 2 INSERT/UPDATE + placeholder renumbering + **all 14 SELECT literals incl. `modelSelectColumnsPG/SQLite`** (B6/B7) | T1.1 | INSERT/UPDATE carry `api_type`; `coalesce(api_type,'')` present in **all 14** SELECT literals (site-count verified) |
| **T1.6** | Admin DTO + decode field + gates + mappings + copy + `modelConfigToDTO` (C1–C9) | T1.2, T1.3 | FE write of `api_type` survives POST/PUT/copy; GET echoes it |
| **T1.7** | `pkg/models` tests: validation + absent default | T1.3 | `config_apitype_test.go` green (filename-drift note: AR N12 flags `config_apitype_test.go` vs `config_api_type_test.go` — pick ONE spelling and keep it) |
| **T1.8** | `pkg/store/database` tests: round-trip + absent→default + 22-col matrix **run through `GetModelStrict`/`GetModelByNameStrict` (the consts path)** + **site-count lock-step test** | T1.4, T1.5 | Matrix green through the strict reads (the only path that catches a consts omission — omission = 503 outage); dummy scans proven 22; 14 literals counted |
| **T1.9** | `pkg/ui/server` tests: DTO round-trip + silent-drop regression + **`marshalBrokenModel` gains `api_type` (S11)** | T1.6 | Malformed/absent field behaviour pinned; parity cases cover the new gate |
| **T1.10** | Responses provider: struct + `buildResponsesRequest` (D1/D2) — embed construction, allowlist builder, tool_choice native map (B3), gated-setter inputs (`ReasoningEffort`/`TopP`/`Metadata`/max-completion fallback) | — | Request-body golden passes incl. `include` UNCONDITIONAL (S2), strips (S12), `store:false` loop-assert |
| **T1.10b** | **B4 + B3 + S1(gate) + S3 — executor-side:** gated post-conversion setters when `useResponses` (`ReasoningEffort` NEW field, `TopP` existing, `Metadata` NEW, `max_completion_tokens→MaxTokens`); gate `TranslateOpenAIToolChoiceToAnthropic` OFF on the responses branch (decision known at `:536-563` before `:667`); skip the executor MiniMax translation gate + `ReasoningSplit` setter when `useResponses`; strip `reasoning.encrypted` details post-hydration on non-responses lanes | T1.10, T1.16 | Responses lane outbound carries effort/top_p/metadata from real CC bodies; `tool_choice:"none"` reaches upstream as `none` (not `auto`); non-responses lanes byte-identical (nil ⇒ omitempty) |
| **T1.11** | Non-stream `ChatCompletion` (D4) — provider builds `Message` itself, **never `populateReasoningFromDetails`** (S5) | T1.10, T1.2b | Canned Responses JSON → CC response; encrypted entry survives in `ReasoningDetails`; `reasoning_content` built from summary text |
| **T1.12** | SSE `StreamChatCompletion` (D3) — full D-10 table incl. suppress/ignore rows (B8), double-emit rule golden (S6), terminal latch + WARN-once + loud mismatch guard (S7), defensive tool rows (S9) | T1.10, T1.2b | Golden SSE (tool loop + reasoning + encrypted + `*.done`-suppressed + cancelled→error) → `StreamEvent`s ending done |
| **T1.13** | Errors (D5) + S8 record correction | T1.10 | 400/413/429/500 + in-stream `response.failed` → `ProviderError` |
| **T1.14** | Usage (D6) | T1.11, T1.12 | Non-stream + stream usage mapped, CC-keyed |
| **T1.15** | Factory `NewProviderWithAPIType` (**B1**): build flavoured base via `NewProvider(providerType,…)`, assert `*OpenAIProvider`, embed, override `Name()`; **S1 minimax+responses refusal** | T1.10 | `"responses"` on openai/opencode/opencodego/etc → embedded ResponsesProvider with the FLAVOURED base + real `Name()`; minimax+responses → error; else base identity |
| **T1.15b** | **B2 — capability widening:** capability-interface fallbacks at `opencodego.go:334`, `internal_handler.go:392`/`:399`, `race_executor.go:709`; `ResponsesProvider` delegates to the embedded base | T1.15 | OpenCode attribution + debug-buffer + non-stream tool repair all land on the responses wire (kind-checked delegation green) |
| **T1.16** | Executor read + seam wiring (E2–E4): apiType hoisted out of the secondary-block scope; ONE call at `:614` through the wrapper whose empty path hits the `newProviderClient` VAR | T1.15, T1.2 | `useResponses` only when secondary+responses; primary call byte-identical through the VAR (existing stubs still apply) |
| **T1.17** | `pkg/providers` tests (D: request/non-stream/SSE/error/usage) | T1.11–T1.14 | All provider tests green |
| **T1.18** | `pkg/proxy` tests: secondary-branch via seam + primary byte-identical pin | T1.16, T1.15 | Responses provider constructed only when `UseSecondaryUpstream` and `api_type=responses`; primary outbound bytes unchanged |
| **T1.18b** | `handleInternalStream` done-arm additive emission (E6, D-3) **with B6/B7/B13 absorbed**: nil-guard `event.Response != nil && len(Choices) > 0 && Choices[0].Message != nil && len(Message.ReasoningDetails) > 0` (degenerate usage-only done `openai.go:495-509` has nil Choices — shared arm); emit via **`buf.AddContent`** (not `Add` — winner-gate `HasModelContent` `race_coordinator.go:1333`) inserted after `toolCallBuffer.Flush()` before the final-chunk `buf.Add`; chunk = `{"choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.encrypted","id","data"}]},"finish_reason":null}]}`, then the unchanged finish chunk, then `data: [DONE]` | T1.12 (provider SSE populates `Response.Message.ReasoningDetails` from `response.output_item.done`), T1.16 | Dedicated chunk precedes the finish chunk; **masked-structure compare** (normalize `id`/`created`, `race_executor.go:1114-1121`); absent when no details ⇒ byte-identical to today; nil-Choices done does NOT panic |
| **T1.19** | `go build ./cmd`, `go vet ./...`, `go test ./...` on the worktree | all | Green (expected-fail set = quarantined mcp pair only) |

---

## Tests & Verification (test matrix)

> **The imagegen forced-field lesson:** assert the **actual OUTBOUND request body**, not merely that a call happened. Every request test captures the `httptest` server's received body and asserts exact keys/absence.

| Test file (pkg) | Asserts | AC ref |
|-----------------|---------|--------|
| `pkg/providers/responses_request_test.go` — **the package's FIRST full-body golden** (capture precedent: `pkg/imggen/handler_test.go:65-101` `io.ReadAll(r.Body)` — the cited `lightllm_test.go`/`openai_reasoning_test.go` asserts are canned-response/path-only, no body capture; golden recorder pattern `real_streaming_golden_test.go:44` `-update`) | **4 full-JSON byte goldens** (minimal text turn; reasoning turn with effort→`reasoning`+`include` and reasoning-before-assistant; tool-loop replay with flattened tools + `function_call`/`_output`; multimodal `input_image` w/ object→string + `detail`) + **key-level matrix** (`max_output_tokens` both spellings incl. the gated `max_completion_tokens` fallback, `tool_choice` ×4 native domain (B3), strips, no `previous_response_id`) + **loop-assert `store:false` on EVERY fixture**; `include:["reasoning.encrypted_content"]` **UNCONDITIONAL** (S2); `tools` flattened; reasoning item **before** assistant output; `input_text`/`input_image`/`output_text` item types; **malicious-client golden (S22): input `store:true` + `previous_response_id` ⇒ outbound `store:false` and absent**; `n`/`logprobs`/`stream_options`/`stop`/penalties/`logit_bias`/`seed` **absent** (S12) | SC7, FR-R12/R13 |
| `pkg/providers/responses_nonstream_test.go` | Canned Responses JSON → `ChatCompletionResponse`: content, tool_calls, reasoning_content (from summary — provider builds Message itself, never `populateReasoningFromDetails`, S5), encrypted entry SURVIVES in `ReasoningDetails`, finish_reason (tool_calls/length/stop) | SC3 |
| `pkg/providers/responses_stream_test.go` | Golden SSE: content deltas; reasoning deltas **with the summary-deltas-wins golden emitting BOTH summary and text deltas and asserting ONE thinking channel** (S6); multi-turn tool-call (added→args deltas→done incl. unseen-`item_id` index synthesis + late-name defensive delta, S9); encrypted capture on `output_item.done`; **suppress rows**: `output_text.done`/`reasoning_*.done` produce NO emission; **ignore rows**: `created/in_progress/queued`, `content_part.*`, `output_item.added(reasoning)`, `output_item.done(message)`; `cancelled` → error (B8); completed ⇒ return on terminal latch; unknown type → forward-skip + WARN-once; **all-unknown stream ⇒ loud `"protocol mismatch — dispatch on JSON .type?"` error** (S7); asserts dispatch on JSON `type`, not `event:` names | SC4 |
| `pkg/providers/responses_error_test.go` | 400/413/429/500 → `ProviderError` (status/message/type/code; 429 retryable + Retry-After); in-stream `response.failed` → error event; model-not-in-plan message reachable | SC5 |
| `pkg/providers/responses_usage_test.go` | input/output/total mapped; details dropped; CC-keyed usage emitted; **usage-always-on-`completed`** (the `include_usage` carrier, S12) | SC6 |
| `pkg/providers/responses_capability_test.go` (new, B2) | `ResponsesProvider` (embedded flavoured base) satisfies the `SetSessionAttribution`/`SetDebugContext`/`SetRepairer` capability interfaces and delegates kind-checked; `Name()` returns the real providerType; opencode flavour survives construction (B1/B2) | ARC |
| `pkg/models/config_apitype_test.go` | Valid values; `responses` requires secondary; unknown rejected; absent → chat_completions; kind rejections (image-gen/decision/group); WARN-only for known-incompatible providers (S1) | SC1 |
| `pkg/store/database/database_test.go` (extend `:1860-2140`) | add/get/update round-trip; absent → `''` → normalized default; **22-column matrix run through `GetModelStrict`/`GetModelByNameStrict`** (the consts path) + **site-count lock-step test (14 SELECT literals, 6 scans, 3 dummy scans, 2 bind lists)**; three dummy scans proven 22 | SC1 |
| `pkg/ui/server` model tests (extend) | DTO round-trip POST/PUT/copy; **silent-drop regression** (JSON-over-HTTP; RED against base `298d1c7` — see phase3 non-vacuity); **`marshalBrokenModel` gains `api_type`** (S11) | SC1 |
| `pkg/proxy/race_responses_seam_test.go` (new) | Stub **BOTH** `newProviderClient` and `newProviderClientWithAPIType` (S13 discipline: no `t.Parallel()`, `t.Cleanup` restore — never copy the 4 cleanup-less files): `api_type=responses` + `UseSecondaryUpstream` → embedded Responses provider; `api_type=responses` on PRIMARY → chat provider (byte-identical); `api_type` absent vs `chat_completions` → identical outbound; gated-setter arms (B4): effort/top_p/metadata present on responses, absent on chat | SC2, SC7 |
| `pkg/proxy/race_responses_encrypted_test.go` — `TestResponsesLane_Stream_EncryptedReasoningDetailsChunk` (new) | Done-arm additive emission (D-3): a done `StreamEvent` whose `Response.Choices[0].Message.ReasoningDetails` is non-empty produces the dedicated `delta.reasoning_details` chunk **immediately BEFORE** the finish chunk, then the finish chunk (`delta:{}` + `finish_reason` + optional `usage`), then `data: [DONE]`; **masked-structure compare — normalize `id`/`created` (`race_executor.go:1114-1121`), never literal bytes (B13)**; **nil-Choices degenerate done does not panic (B6)**; with **no** details the buffered SSE is **byte-identical to today**; **encrypted-only stream passes the winner gate (B7 — emitted via `AddContent`)** | SC4 / **AC-3b** |

**Seam-test discipline (S13, applies to every `pkg/proxy` test above):** no `t.Parallel()` on seam-swapping tests (zero `t.Parallel()` exists in `pkg/proxy` root — race-free by convention); `t.Cleanup` restore MANDATORY (4 existing files leave stale stubs — do not copy their style); stub BOTH seam vars when driving the construction site. **Determinism:** `json.Marshal` sorts map keys; no timestamps/uuids provider-side.

Run from the worktree with the hermetic preamble (HOME quarantine, `GOPROXY=off`, Go 1.26 toolchain, `GOTOOLCHAIN=local`) — see Phase 3 §A and `phase2-gate.sh` preamble (FE §8 lines 118).

---

## Risks (phase-scoped)

| # | Risk | Impact | Mitigation |
|---|------|--------|------------|
| P1-R1 | Any of the 22-column lock-step sites missed — **6 scans / 3 dummy scans / 2 bind lists / 4 mappings / 2 INSERT-UPDATE / 14 SELECT literals** | High | Site-count lock-step test + 22-col matrix **through `GetModelStrict`/`GetModelByNameStrict`** (T1.8); explicit B-section checklist |
| P1-R2 | Registry append forgotten → 036 inert | High | T1.1 acceptance includes registry assertion + dev boot |
| P1-R3 | Provider error bypasses `ProviderError` → failover/quota degradation | High | D5 unit tests + existing `upstream_error_observability_test.go` / `model_not_in_plan_repro_test.go` stay green |
| P1-R4 | SSE dispatch on `event:` names → silent dispatch-trap (zero-value frames, indistinguishable from truncation) | High | Golden asserts JSON-`type` dispatch; **loud mismatch guard** (`dataLines>0 && recognized==0`) (S7); non-vacuity RED: flip parser to `event:` names ⇒ RED |
| P1-R5 | Forwarding client junk to `/responses` → 400s | Medium | Allowlist body builder; outbound-body goldens |
| P1-R6 | Primary path regressed by a stray api_type branch | High | Empty-path routes through the `newProviderClient` VAR (E2); primary byte-identical pin (T1.18) |
| P1-R7 | Reasoning replay ordering wrong | Medium | D2 ordering golden per D-3 |
| P1-R8 | Usage emitted with Responses keys → metering zero | Medium | D4/D6 emit CC-keyed usage; `handler.go:2167-2175` contract cited |
| P1-R9 | **Strict-read consts missed** (`modelSelectColumnsPG/SQLite`) → scan-at-22 vs SELECT-at-21 → `markUnhealthy()` → **503 `config_store_unavailable` on every model-dependent request** | High | Matrix test MUST run through the strict reads + site-count lock-step test (T1.8) — the only path that catches it |
| P1-R10 | Capability assertions skip `*ResponsesProvider` → OpenCode attribution / debug-buffer / non-stream repair silently lost on the responses wire | High | B2/E7 capability interfaces + `responses_capability_test.go` |
| P1-R11 | Done-arm emission unguarded → panic on the degenerate usage-only done (nil Choices, shared arm) | High | B6 nil-guard + panic-arm in `TestResponsesLane_Stream_EncryptedReasoningDetailsChunk` |
| P1-R12 | `buf.Add` instead of `buf.AddContent` → encrypted-only stream discarded as "empty" at the winner gate | High | B7 + winner-gate arm in the encrypted test |

---

## Exit Criteria

- `go build ./cmd` succeeds (real entry, not root `test_load.go` stub).
- `go vet ./...` clean.
- `go test ./...` green (only the quarantined mcp pair may fail, per gate expected-fail-set).
- All provider request/response/SSE/error/usage goldens pass **with outbound-body assertions**.
- 22-column store matrix passes **through `GetModelStrict`/`GetModelByNameStrict`** (the strict-read consts path); site-count lock-step test proves all **14 SELECT literals**; three dummy scans proven at 22.
- Capability test green: OpenCode attribution / debug-buffer / non-stream repair land on the responses wire (B2).
- Admin DTO silent-drop regression passes (JSON-over-HTTP, RED on base).
- Primary byte-identical pin passes: `api_type` absent ≡ `chat_completions`, and a responses flag on the primary does NOT alter the chat path.

---

## Rollback

- **Runtime:** flag absent / `""` / `chat_completions` ⇒ chat-completions wire (no behavior change). Removing the flag from a row instantly reverts to chat.
- **Schema:** migration 036 is additive (new `TEXT NOT NULL DEFAULT ''` column). The `.down.sql` drops the column **and carries the `DELETE FROM schema_migrations WHERE version='036'` operator note** (S10); **Go fields untouched** (031 precedent, BB §2 line 70). Rollback is therefore **image-only** (store 035→036 additive) — rollback safety comes from the **explicit old column lists**: `RunMigrations` never rejects an unknown applied version (`migrate.go:112-119`, `:203-224`); old SELECTs omit the column, old INSERTs hit `DEFAULT ''`, old UPDATEs omit `api_type` from SET ⇒ **preserved** (AR §6). The `coalesce` wrappers are house style, not the safety mechanism — correctness note: SQLite `INSERT OR REPLACE` resets `api_type` (dev-only caveat; PG `ON CONFLICT DO UPDATE` preserves).
- **Code:** the provider is additive; reverting the image restores the unmodified `NewProvider` path for every binding.
