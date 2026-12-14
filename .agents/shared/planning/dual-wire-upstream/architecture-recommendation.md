# Architecture Recommendation — Dual-Wire Upstream Support

**Status:** DESIGN GATE **PASS** (all three STOP conditions clear — §9)
**Date:** 2026-12-14
**Worktree:** `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-dual-wire`
**Branch / base:** `feature/dual-wire-upstream` @ `83cfc22` (`origin/latest`)
**Design owner:** Architect (controller). Analysis by three skill-equipped workers:
`architect-worker-wire` (data-flow-design), `architect-worker-norm` (trade-off-analysis),
`architect-worker-routes` (structural-design). Aggregation, corrections and all decisions below are the architect's.

---

## 0. The design in two lines

Every model row in the proxy already declares which upstream API it speaks (`chat_completions` or `responses`). Today that declaration is ignored whenever the row also names a secondary upstream — so after this change, **every attempt the proxy makes uses the declaration of the row it is actually attempting** (the model you asked for, that row's secondary, or a fallback model further down the chain), and the proxy logs **one line per attempt** naming the model and the wire actually used.

---

## 1. The ruling this implements

> **Emperor, 2026-12-14 (verbatim):** "each proxy model have config which API upstream type they will use (completion or response). Example we have model_A (which use completion) that fallback to model_B(response) when fallback trigger … then remote upstream endpoint and protocol (the logic path) need switch to response type. TLDR: the current working model inside our proxy is to determine the upstream protocol, not the client-sent model."

**Binding reading adopted:** the upstream protocol is a property of the **model row being attempted**, applied **per attempt / per leg**; the client-sent model selects only the first leg.

**Consequence for the 2026-12-11 precedence ruling** (POK `api-type-02`: "with a secondary the Responses wire binds to the SECONDARY leg; with none, to the PRIMARY leg"): it is **moot for runtime binding** and must be superseded **at ship** (not before — it still describes the live binary). POK `api-type-01` (the flag is model-level) stays true and becomes fully realised: the flag now governs *every* leg of the row, not only the one leg the old precedence happened to pick.

```mermaid
flowchart TD
    A[Coordinator picks the attempt: main, secondary, fallback hop, cred-failover] --> B[Resolve the row being attempted]
    B --> C{That row's api_type}
    C -->|responses| D[Responses wire: /responses, tool output always stringified]
    C -->|empty or chat_completions| E{Provider converts chat to Responses?}
    E -->|opencode-go| F[chat wire, tool output stringified]
    E -->|all others| G[chat wire, tool output passed through]
    D --> H[one API-TYPE marker per attempt]
    F --> H
    G --> H
```

---

## 2. Verified facts (inherited facts re-checked against this worktree)

| # | Fact | Verdict |
|---|---|---|
| F1 | The bug: `race_executor.go:686` guards the primary-leg `api_type` read behind `mc.SecondaryUpstreamModel == ""`, so `primaryAPIType` stays `""` → `primaryResponses` false (`:728`) → chat wire | **VERIFIED** (`:685-692`, `:728-729`) |
| F2 | Secondary leg = model-**name** swap only; credentials/base from the MAIN row; `apiType = NormalizeAPIType(row.APIType)` (`:603`); no separate secondary row | **VERIFIED** (`:593-630`; one `ModelConfig` = one `APIType` + one `SecondaryUpstreamModel *string`) |
| F3 | Fallback hop resolves its own row and reads its own `api_type` only if that row also has no secondary | **VERIFIED** (`race_coordinator.go:460-482`; `SetUseSecondaryUpstream` only for `modelTypeSecond`, `:515-517`) |
| F4 | Provider seam: `NewProviderWithAPIType` → `ResponsesProvider` when `responses`, else base; minimax + non-`*OpenAIProvider` bases refused | **VERIFIED** (`factory.go:187-211`) |
| F5 | Chat wire preserves tool-content shape; only the Responses wire stringifies | **VERIFIED** (`race_executor.go:1586-1625`; `openai.go:121`; `responses.go:314`, `:495-530`) |
| F6 | `/v1/messages` never reaches the Responses wire | **VERIFIED, with a correction** — the route delegates to a plain `providers.NewProvider` at `internal_handler.go:378`; see C1 |
| F7 | `api_type` change is HOT (no restart) | **VERIFIED** — `server.go:2137` → `modelscache/models.go:1095` write-through; `ConfigSnapshot.ModelsConfig` is the shared instance (`handler.go:177`) |
| F8 | UI has a single per-model radio, helper text describes the old secondary-dependent binding | **VERIFIED** (`ModelForm.tsx:688-704`, `ApiTypeRadioGroup.tsx`) |
| F9 | Live rows with `api_type` set: `agentic-Main` (chat_completions), `agentic-sub` (chat_completions, primary-only), `coding-free2` (responses, **disabled**, both hosts) | **VERIFIED as inventory; not re-queried** (fence: no live-store read) |
| F10 | Upstream wire probes zero-auth only; 8 bases auth-gated ⇒ `/responses` existence **UNKNOWN** | **VERIFIED as stated** |
| F11 | THREE tests pin the bug | **VERIFIED** (`race_api_type_model_level_test.go:355`; `race_executor_api_type_test.go:242`; `race_responses_seam_test.go:267` `TestResponsesLane_PrimaryPath_ByteIdentical`) |
| F12 | 2026-12-11 precedence ruling superseded by the Emperor's clarification | **VERIFIED** (moot — §1) |

### Corrections to the inherited brief

- **C1 — `/v1/messages` is a contained seam, not new plumbing.** The route calls `doAnthropicInternalRequest` per candidate model (`handler_anthropic.go:1173`, inside the sequential fallback loop — the `loop:` label at `handler_anthropic.go:670` with `for modelIndex …` at `:672`; `:981` sits in a comment block), which builds `NewInternalHandler(modelConfig, …)` (`:1322`) and reaches **one** provider-construction site, `internal_handler.go:378` (`providers.NewProvider`, plain). There is no external-upstream path any more — it was deleted by remove-external-upstream P1; the only non-internal path is the native Anthropic-provider passthrough (`:1016-1064`), where `api_type` does not apply.
- **C2 — the `/v1/messages` route already flattens array content to text.** `internal_handler.convertRequest` (`internal_handler.go:1164-1185`) joins `text` parts and drops everything else, so tool-role content on that route is **already a string**. It needs **no** D5 call site. (content switch starts `:1164/:1165`; `default:` → `""` `:1180-1184`.)
- **C3 — D2 is already implemented.** `race_executor.go:603` reads the row's own flag on the secondary leg. D2 is state-and-keep, not a change.
- **C4 — the existing capability list is already in the code**, as an advisory map (`server.go:2413-2419`) with a documented rationale for **not** rejecting. §D7 reconciles that stance with this commission's "validated where knowable" requirement rather than silently inverting it.

---

## 3. Decisions

### D1 — Main leg honours the attempted row's `api_type`, regardless of secondary presence
**Decision:** delete the `mc.SecondaryUpstreamModel == ""` clause. One-line edit at `race_executor.go:686`:

```go
if mc := directGetModel(cfg, req.modelID); mc != nil && mc.APIType != "" {
```

- `!secondaryLeg` **stays** (`:685`): `useSecondary` is the coordinator's *input* (set only for `modelTypeSecond`), `secondaryLeg` is the executor's record that the secondary swap actually happened (`:607`). The read is the *primary-leg* binding; on a secondary attempt `primaryResponses` is already false (`:728`), so the read would be a redundant lookup.
- `mc.APIType != ""` **stays**: an `api_type`-empty row never calls `NormalizeAPIType` and never enters the responses lane.

**v211 "byte-identical" guarantee:** survives *structurally*. `seamAPIType` stays `""` for every chat row (`:737-740` only upgrades it when `primaryResponses`), and `factory.go:192-194` returns the base provider unchanged for anything that is not `responses` — so `""` and `"chat_completions"` cannot produce different wires. What **dies** is the guarantee for `api_type=responses` rows that also carry a secondary — which is precisely the bug.

### D2 — Secondary leg inherits the row's `api_type`
**Decision:** no change; document and keep. One row carries one `APIType` and one `SecondaryUpstreamModel` **name**; the secondary rides the same credential and base (`:597` resolves from `req.modelID`). There is no second row from which a different wire could be read — inheritance is the only coherent semantics, and `:603` already implements it.

### D3 — Fallback hop honours the hop row's own `api_type`
**Decision:** covered by the D1 edit; no second edit on the race path. `modelTypeFallback` targets another chain row with `useSecondary=false`, so the hop reaches the same `!secondaryLeg` block and reads **its** row. `modelTypeCredFailover` (same `modelID`, `useSecondary=false`) is covered identically.

On `/v1/messages` the same property falls out for free: the fallback loop constructs a fresh `InternalHandler` per candidate (`handler_anthropic.go:1173`), each with that candidate's `ModelConfig` — so D4 + per-candidate construction already gives hop-granular wire selection on that route.

**Hop matrix (wire of the outbound request):**

| Leg 1 row | Hop row | Leg 1 wire | Hop wire |
|---|---|---|---|
| chat | responses | chat_completions | **responses** |
| responses | chat | responses | **chat_completions** |
| responses | responses | responses | responses |

### D4 — `/v1/messages` honours the resolved row's wire
**Decision:** honour it, on **both** streaming and non-streaming paths. Contained edit at `internal_handler.go:378`:

```go
providerClient, err := providers.NewProviderWithAPIType(provider, apiKey, baseURL, models.NormalizeAPIType(h.config.APIType))
```

- `h.config` is the `*models.ModelConfig` of the row being attempted (`internal_handler.go:32`), so this is per-attempt by construction.
- **Streaming:** `handleStream` switches on wire-neutral `StreamEvent` kinds (`content`/`thinking`/`tool_call`/`done`/`error`) and `ResponsesProvider` emits exactly those. Refusing only the stream path would split behaviour and reintroduce "silently serves chat". **The live-translator + Responses-stream combination is UNPROVEN** — that is a test debt (§7, T7), not a reason to leave a silent mismatch.
- **Refusal semantics when the factory cannot wrap the provider** (minimax / non-`*OpenAIProvider`): **fail the request with the factory's clear error**. This is the whole point of the design — a configuration that cannot speak the declared wire must not silently speak another one. No live row is affected (`coding-free2` is disabled and opencode-go-based; save-time refusal prevents new ones, §D7).
- **Not in scope (recorded):** the `/v1/messages` internal path does not run the secondary-name swap at all. That predates this design and is unaffected by it.

### D5 — Chat-wire tool-output normalisation: **flagged per provider**, not always-stringify
**Decision: Approach B — an opt-in converter capability, default false.**

| Axis | A: always stringify | **B: flagged per provider** | C: hybrid legality |
|---|---|---|---|
| Complexity | 5 | 3 | 2 |
| Scalability | 5 | 3 | 3 |
| Maintainability | 5 | 3 | 2 |
| Risk (inverted) | 3 — 🔴 silent image-part loss on live pure-chat lanes | **4 — zero change for pure-chat lanes** | 3 — same 🔴 for image/mixed parts |
| Cost (inverted) | 5 | 3 | 2 |
| **Weighted** | 4.60 | **3.20** | 2.60 |

**Why the higher-weighted A is rejected:** the risk axis cannot be outvoted by the other four here. A changes behaviour for every pure-chat upstream that receives an image-bearing parts array in a `tool` message — rendering it as opaque single-line JSON with **no error and no signal**. The commission's own acceptance criterion for the whole change is *"an existing row behaves the same on deploy"*; A breaks it for a population we cannot enumerate from code (upstream acceptance of parts arrays is a runtime property). B is a strict no-op for every row that is not a proven chat→Responses converter, and the live defect (`coding-free2`, opencode-go) is fully covered.

**Placement — one function, one home:**
- `pkg/providers`: `NormalizeChatToolOutput(content any, converter bool) any`, beside `responsesMapToolOutput` (`responses.go:495`), so both wires' normalisation live together and there is no import cycle.
- Capability is an **optional interface** (matching the existing `DebugContextSetter` / `RepairerSetter` pattern, `race_executor.go:967-971` (nil-safe capability-assertion pattern): `interface{ ChatToResponsesConverter() bool }`, implemented by `OpenAIProvider`, set to `true` in the factory for **opencode-go only**.
- **Call site: exactly one** — `race_executor.go`, after `convertToProviderRequest` (~`:798`), gated on `!useResponses` and on the provider reporting converter. `internal_handler` needs none (C2, already text-flattened); the UI test-connection path sends no tool content.

**Image-parts risk, stated honestly:** Anthropic `tool_result` blocks are translated to text **before** reaching the chat wire (`pkg/proxy/translator/tools.go:146-171` drops non-text blocks), so the at-risk population is a *direct OpenAI-format client* sending a parts array inside a tool message. Under B they keep today's pass-through — no regression, no silent loss. **Residual blind spot (🟡):** a converter we have not proven (opencode-Zen, x.ai, neuralwatt) stays unflagged and can still 400 — today's behaviour, and visible in the marker as `norm=none`.

### D6 — One per-attempt marker
**Decision:** **extend the existing `[API-TYPE]` token** (not rename it — no known log consumer should break) and make it exactly one line per attempt, emitted **after** provider construction so it reports the wire *actually used*:

```
[API-TYPE] client_model=%s internal_model=%s leg=%s wire=%s provider=%s norm=%s source=%s
```

| Field | Values |
|---|---|
| `leg` | `main` · `secondary` · `fallback` · `cred-failover` |
| `wire` | `chat_completions` · `responses` (post-construction, reflects refusal/fallback outcome) |
| `norm` | `none` · `chat_stringify` (D5 helper) · `wire_stringify` (ResponsesProvider inherent) |
| `source` | `row_flag` · `default` |

- Replaces the pre-construction log at `race_executor.go:688-690`; emitted at `~:745` (race path) and after `internal_handler.go:378` (`/v1/messages`).
- **`/v1/messages` leg semantics:** that route derives `leg` from the candidate loop var `modelIndex` (`handler_anthropic.go:672`) — `0` ⇒ `main`, `>0` ⇒ `fallback`. It has no secondary-name swap and no cred-failover **leg label** (D4 "Not in scope" — the secondary-name swap is absent), so `secondary` never occurs; the cred-failover **retry still happens** and **re-emits the marker** (≤2 `[API-TYPE]` markers per request). `/v1/messages` cred-failover **retries carry `leg=main`/`fallback`** (the carrier derives `leg` from `modelIndex` only) — less granular than the chat path's explicit `cred-failover` label; log-triage only, no behavioural impact. Carrier: an `attemptLeg string` field on `InternalHandler`, declared in `pkg/proxy/internal_handler.go` beside `config`/`resolver` (struct fields `:32-37`; constructor signature `:103-105`), set via `WithAttemptLeg(leg)` at `handler_anthropic.go:1322` (fed from `:1173`), consumed where the marker is emitted after `internal_handler.go:378`.
- **`[SECONDARY]` (`:608`) is kept as-is** — it is a lifecycle log pinned by tests and carries "X instead of Y"; it is *not* the wire marker. Two lines for a secondary attempt is correct: one event, one wire marker.
- **Cardinality:** ≤ 1 `[API-TYPE]` per attempt; a single cred-failover retry is a second attempt (≤ 2 per request). No loop can repeat it.

### D7 — UI/API: hot, visible per leg, validated where knowable
**(a) Hot:** confirmed — `PUT /fe/api/models` → `server.go:2137` `UpdateModel` → `modelscache/models.go:1095` write-through (cache swap + snapshot rebuild `:1124`); `ConfigSnapshot.ModelsConfig` is shared. `api_type` is live on the next request, **no restart**. Boot-owned and untouched: quota cooldown, cache-layer toggle.

**(b) Visible — corrected from the worker draft.** The worker's proposed readout described the *old* precedence (`main = chat unless no secondary`). That would ship the bug's semantics into the UI. The correct effective-wire function after this design is:

```
main      = NormalizeAPIType(row.api_type)                      // always, secondary present or not
secondary = row.secondary_upstream_model ? NormalizeAPIType(row.api_type) : n/a
fallback  = the wire of whichever ROW the hop lands on — not a property of this row
```

- `ModelForm.tsx:688-704`: readout `effective wire: main=<X> · secondary=<Y>`; helper text rewritten to *"api_type applies to this row on every leg — the primary upstream and the secondary model share it"* (the old "binds to the secondary leg" wording is removed).
- `fallback` is **not** rendered in the per-row form (it would be a lie). Instead each row carries a small wire badge in the models list / chain picker, so a fallback hop's wire is visible as *the landed row's* wire.
- **No API response-shape change** — the readout is computed FE-side from fields already present.

**(c) Validated — reconciled with the existing deliberate advisory stance (C4).** Two tiers:

| Tier | Providers | Behaviour |
|---|---|---|
| **Refuse at save (deterministic)** | a **resolved** minimax-family credential only — the one type refused at the WRAP step (factory.go:202 decl, :203-204 body). The gate is consulted only when `flatPrimaryCredential` returns a resolved credential; on a nil / unresolvable credential identity the gate is SKIPPED entirely (mirror `warnAPITypeIncompatibleProvider`'s early return `server.go:2434-2435`) — never panic, never 400. An unknown provider-type string on a **resolved** credential is advisory, never refused. anthropic / gemini / typesafe / 9router are refused earlier by NewProvider construction (factory.go:56-61, :80-84, :155-162) and are therefore advisory | hard 400 with the factory's own wording | **Precondition:** the gate is consulted only when the row's `api_type == responses` (mirror the `server.go:2430` early return). `minimax` + `chat_completions` ⇒ **accepted** (no gate, no WARN). On a resolved credential, hard 400 requires **minimax-family AND `api_type == responses`**.
| **Warn (advisory)** | types in `apiTypeResponsesIncompatibleProviders` whose `/responses` existence is **UNKNOWN** from zero-auth probes (F10: 8 auth-gated bases) | keep the WARN; surface it inline in the UI, non-blocking |

The single source of truth moves into `pkg/providers` as an exported predicate used by **both** `wrapResponsesProvider` and the save path — so the factory's refusal and the save-time refusal can never drift, which answers the existing code's objection that "a hard-coded list would need an edit on every provider addition": the list already exists, it is merely being made queryable.
Four gate locations — three writes (POST `:1333`, PUT `:1920`, COPY `:2335` via `handleModelCopy` `:2220`) plus the dry-run `handleValidateModel` `:2446` — get the gate; `:2413-2443` is the advisory map + `warnAPITypeIncompatibleProvider`, NOT a write site, and its `minimax` entry becomes dead at the three write locations (of the four gate locations) once the hard gate precedes it. **No migration.**
**Existing saves:** no existing row becomes unsavable — the live rows carrying `api_type` are `agentic-Main`, `agentic-sub` (chat_completions, always valid) and `coding-free2` (responses, opencode-go, factory-supported).

### D8 — Behaviour preservation: proved row by row
See §4.1. **Acceptance met:** every enabled row is wire-identical before and after deploy.

---

## 4. Matrices

### 4.1 D8 — before/after per live row (deploy acceptance)

| Row | `api_type` / secondary | Main leg before → after | Secondary leg before → after |
|---|---|---|---|
| `agentic-Main` | chat_completions / none | chat → chat | n/a |
| `agentic-sub` | chat_completions / none (primary-only) | chat → chat | n/a |
| `coding-free2` **PRIMARY** | responses / `subq-savant-1.4-free` (**disabled**) | **chat → responses (FLIP)** | responses → responses |
| `coding-free2` **BACKUP** | responses / **none** (**disabled**) | responses → responses | n/a |
| remaining 37 PRIMARY / 36 BACKUP rows | `""` (⇒ chat) / either | chat → chat | chat → chat (where a secondary exists) |

**Unknown-secondary proof (why the inventory gaps are harmless):** for `api_type=""` and `api_type="chat_completions"` rows, `primaryAPIType` is `""` or `"chat_completions"` → `primaryResponses` false (`:728`) → chat; and on a secondary leg `NormalizeAPIType` yields `"chat_completions"` → `newProviderClientWithAPIType` returns the base unchanged (`factory.go:192-194`). The wire is identical under **both** secondary values, so a row whose secondary presence is unconfirmed carries no behaviour risk.

**The single flipping row** (`coding-free2` PRIMARY, main leg chat → responses) is **disabled on both hosts**, so deploy changes **zero live traffic**. Its flip is the fix, and it takes effect only when an operator re-enables the row (a live-store action, outside this design — §10).

**Group-member rule:** for a credential-GROUP row the wire is read from the **MEMBER row**, not the group row — the coordinator targets the sticky-picked member (`race_coordinator.go:444` `modelID = c.models[0]` → `:512` `newUpstreamRequest(idx, mType, modelID, …)`), and the executor resolves that member via `directGetModel` → `GetModelNative(member)` (`handler_groups.go:818-826`). The group row itself carries no wire.

**Does D1 alone explain the live 400s?** Provable from code: on the Responses wire the tool output is **always** a Go string (`responses.go:314` → `responsesMapToolOutput`, v214), so a `responses` row served on its own wire cannot emit the parts-array that the upstream rejects. **Not provable:** that the live fingerprint `4d53a09b` is specifically that shape (the fingerprint is not in this repo, and no probe is permitted). Treat D1 as *necessary and highly likely sufficient* for `coding-free2`; do **not** treat the 400 class as closed for chat-wire rows on converting upstreams that stay unflagged (D5's blind spot).

### 4.2 Inbound × attempt × `api_type` — after the fix

| Inbound | Attempted row `api_type` | Secondary on row | Leg | Wire | Provider / translator | Tool-output handling |
|---|---|---|---|---|---|---|
| `/v1/chat/completions` | `""` | any | main | chat_completions | OpenAIProvider | pass-through (`chat_stringify` only if converter) |
| `/v1/chat/completions` | `chat_completions` | any | main | chat_completions | OpenAIProvider | as above |
| `/v1/chat/completions` | `responses` | any | main | **responses** | ResponsesProvider | `wire_stringify` (always) |
| `/v1/chat/completions` | `responses` | yes | secondary | **responses** | ResponsesProvider | `wire_stringify` |
| `/v1/chat/completions` | `""`/`chat_completions` | yes | secondary | chat_completions | OpenAIProvider | pass-through |
| `/v1/chat/completions` | **hop row's own** | any | fallback | Normalize(hop row) | per wire | per wire |
| `/v1/chat/completions` | **row's own** | n/a | cred-failover | Normalize(row) | per wire | per wire |
| `/v1/chat/completions` (GROUP row) | **MEMBER row's own** (`race_coordinator.go:444` → `handler_groups.go:818-826`) | n/a | main / secondary (member sticky-picked) | Normalize(member row) | per wire | per wire |
| `/v1/messages` | `""`/`chat_completions` | any | main | chat_completions | OpenAIProvider | already text-flattened (`:1164-1185`) |
| `/v1/messages` | `responses` | any | main | **responses** | ResponsesProvider | `wire_stringify` |
| `/v1/messages` | per candidate | n/a | fallback (per-candidate handler) | Normalize(candidate) | per wire | per wire |
| `/v1/messages` | anthropic-provider row | n/a | native passthrough | n/a (native `/v1/messages`) | AnthropicProvider | n/a |
| `/v1/image_generation`, `/v1/decisions` | rejected by kind (`ValidateAPIType`) | — | — | n/a | — | — |

**Response direction:** tool outputs are input-side only (`function_call_output` input items; the output stream's function calls carry string `arguments`) — **no** response-direction normalisation.

---

## 5. Edit surfaces (consolidated)

| # | File | Change |
|---|---|---|
| 1 | `pkg/proxy/race_executor.go:686` | drop `mc.SecondaryUpstreamModel == ""` (D1/D3) |
| 2 | `pkg/proxy/race_executor.go:688-690` → `~:745` | remove the pre-construction `[API-TYPE]` log; emit the marker once, after construction (D6) |
| 3 | `pkg/proxy/race_executor.go:~798-830` | apply `NormalizeChatToolOutput` to `Role=="tool"` messages, gated `!useResponses` + converter (D5) |
| 4 | `pkg/providers` (new) | `NormalizeChatToolOutput(content any, converter bool) any`; optional `ChatToResponsesConverter` interface on `OpenAIProvider` (D5) |
| 5 | `pkg/providers/factory.go` | set the converter flag (`opencode-go` only); export `ResponsesWireSupported(providerType)`; `wrapResponsesProvider` consumes it (D5/D7) |
| 6 | `pkg/proxy/internal_handler.go:378` | `NewProviderWithAPIType(..., models.NormalizeAPIType(h.config.APIType))` + marker (D4/D6) |
| 7 | `pkg/ui/server.go` POST `:1333`, PUT `:1920`, COPY `~:2325` (before `AddModel` `:2335`, via `handleModelCopy` `:2220`), dry-run `:2446` | hard 400 via the exported predicate (provider compared lowercased, resolved via `flatPrimaryCredential` `:997-1003`); keep advisory WARNs (advisory minimax entry dead at the three write locations (of the four gate locations)); gate the dry-run validate endpoint (D7c) |
| 8 | `pkg/ui/frontend/src/components/config/ModelForm.tsx:688-704`, `ApiTypeRadioGroup.tsx`, models list | corrected helper text, `main`/`secondary` readout, per-row wire badge (D7b) |
| 9 | tests | rewrite the **three** bug-pinning tests — `race_api_type_model_level_test.go:355` `TestPrimaryLeg_SecondaryBinding_PrimaryLegNotAdapter`, `race_executor_api_type_test.go:242` `TestExecuteInternalRequest_PrimaryPath_APITypeNotConsulted`, and `race_responses_seam_test.go:267` `TestResponsesLane_PrimaryPath_ByteIdentical` — all in the SAME commit as item 1; add the goldens and matrix (§7) |
| 10 | `pkg/proxy/handler_anthropic.go` | pass the attempt leg (`modelIndex` @ `:672` → `:1173` → `:1322`) into `InternalHandler` (B2 carrier) |

**Not edited:** `:728-740` (`primaryResponses`/`seamAPIType`), the secondary block `:593-630` (D2 already correct), `ValidateAPIType` (`models/config.go:241-258` — it validates kind + value only, and provider identity is not available there), `coordinator`/`race_coordinator.go` (D3 needs no change), the Anthropic passthrough path, and the UI test-connection probe (`server.go:2619` `providers.NewProvider`) — a connectivity probe that sends no tool content and does not affect request-path wire selection; a responses row's Test button probes the chat wire (known residual, post-ship follow-up).

---

## 6. Migration, restart, rollback

- **Migration: NONE.** No schema change; `api_type` already exists (migration 036) and all new capability data lives in code.
- **Restart: NONE required.** `api_type` is hot (§D7a). Model rows can be edited before or after the image ships.
- **Deploy/rollback: image-only.** No migration ordering constraint in either direction. Rollback = redeploy the previous image; the only rows whose behaviour differs are `api_type=responses` rows (one, disabled).

---

## 7. Test plan skeleton

| ID | Test | Assertion |
|---|---|---|
| T1 | Rewrite `race_api_type_model_level_test.go:355` | chat_completions row **with** a secondary → main leg `/v1/chat/completions`, seam `""` (retain as the v211 chat golden) |
| T2 | New golden (same file) | responses row **with** a secondary → main leg `/v1/responses`, seam `"responses"` |
| T3 | Rewrite `race_executor_api_type_test.go:242` | scope "api_type not consulted" to **chat** rows only; a responses row now emits the marker |
| T4 | Switching matrix (hermetic `httptest`, asserting the upstream **path**) | (a) chat→chat · (b) chat→fallback→responses (**hop body is a Responses body**) · (c) responses→fallback→chat · (d) main leg of responses+secondary → `/v1/responses` · (e) its secondary leg → `/v1/responses` · (f) **reverse**: chat_completions+secondary must **not** flip |
| T5 | Hermetic `coding-free2` repro | main leg **with** secondary + `api_type=responses` → upstream receives `/v1/responses` and a **string** `function_call_output.output` |
| T6 | Tool-output table | {string, text-parts, image-parts, object, null} × {chat converter on/off, chat pass-through, responses} → exact marshalled body; **RED mutant**: remove the call site ⇒ the T5-style repro returns 400 |
| T7 | `/v1/messages` route | responses row + `httptest` `/v1/responses` SSE upstream → upstream hit is `/responses`, Anthropic-shaped output, **buffered and live-translator modes** (closes the D4 unproven path) |
| T8 | Marker | exactly one `[API-TYPE]` per attempt; field values correct for main / secondary / fallback / cred-failover; `norm` matches the wire |
| T9 | Capability predicate | table over all provider types + unknown; factory refuses exactly what the predicate refuses (no drift) |
| T10 | Browser | create a responses row on an opencode-go cred → save → reload shows responses + `main=responses · secondary=n/a`; switch provider to minimax + responses → save refused with 400 |

---

## 8. Risks

- 🔴 **The three bug-pinning tests must be rewritten in the same commit as D1** — `race_api_type_model_level_test.go:355` `TestPrimaryLeg_SecondaryBinding_PrimaryLegNotAdapter`, `race_executor_api_type_test.go:242` `TestExecuteInternalRequest_PrimaryPath_APITypeNotConsulted`, and `race_responses_seam_test.go:267` `TestResponsesLane_PrimaryPath_ByteIdentical` (the last goes RED under D1 and was missing from the original enumeration) — otherwise CI fails and the flip lands half-done.
- 🔴 **`/v1/messages` + live translator + Responses stream is unproven.** Honouring the wire without T7 would ship an untested stream path; T7 is a required gate, not optional polish.
- 🟡 **D5's blind spot:** a chat→Responses converter we have not identified stays unflagged and can still 400. Not a regression, and visible (`norm=none`), but the live 400 class is not closed for that population.
- 🟡 **Capability list in two places until item 5 lands** (`server.go:2413` vs the factory) — the drift risk is why the predicate is exported.
- 🟡 **minimax × responses now fails on every leg** (previously the secondary leg alone failed at construction). Clearer and correct; must appear in release notes.
- 🟢 **`[SECONDARY]` + `[API-TYPE]` both emitted on a secondary attempt** — intentional (event + wire marker), and it keeps test-pinned logs stable.
- 🟢 **`Norm` semantics on the responses wire** are `wire_stringify`, not `none` — a reader must not conclude "no normalisation happened" for a Responses attempt.

---

## 9. Design gate self-check

| # | Condition | Verdict |
|---|---|---|
| (i) | Precedence-ruling change **not** covered by the Emperor's clarification | **PASS** — the clarification explicitly states the proxy "determine[s] the upstream protocol, not the client-sent model"; POK `api-type-02` is runtime binding and is superseded *by that sentence* (retract at ship, §10) |
| (ii) | Live-store migration or primary restart required | **PASS** — none (§6); the only live-store action in the whole design is re-enabling `coding-free2`, which is an operator decision, not part of the change |
| (iii) | Chat-wire normalisation changes behaviour for pure chat-completions upstreams in a way not safely scoped | **PASS** — Approach B is opt-in per provider (`opencode-go` only); every other upstream keeps byte-identical pass-through, so the blast radius is exactly one provider plus the responses-wire class |

---

## 10. Decisions pending (leader / operator)

1. **`coding-free2` re-enable.** After ship, re-enabling the row on the **backup** host first is the cheapest live proof of the 400→200 transition. Live-store write ⇒ needs the Emperor/leader, not this design.
2. **Promote the advisory four** (`9router`, `anthropic`, `gemini`, `typesafe`) from WARN to hard refusal? Recommended **no** until a non-paid probe shows `/responses` is absent — the commission's own rule is "unknown ⇒ allow". This is a policy call, hence surfaced rather than decided.
3. **POK `api-type-02` supersede at ship** (leader/curator), not before — it still describes the live binary today.
4. **Expand the converter flag** to `opencode-Zen` / `x.ai` / `neuralwatt` once a hermetic or sandbox probe proves chat→Responses conversion. One-line factory change each.

## Open questions

- None blocking. The only residual is whether any external log consumer greps `[API-TYPE]` positionally; the format keeps the token and appends key=value, so a token-grep survives and a positional parse would have to be updated — no such consumer is known in-repo.
