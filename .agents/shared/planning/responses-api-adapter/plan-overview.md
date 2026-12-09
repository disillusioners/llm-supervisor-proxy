# Plan Overview: `/v1/responses` Upstream Protocol Adapter + FE Protocol Selector

**Date:** 2026-12-09
**Commission:** wi-ac82df5d — LLMProxy `/v1/responses` upstream protocol adapter + FE protocol selector
**Worktree:** `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-responses-api-adapter` (branch `feature/responses-api-adapter`, base `latest@298d1c7a`)
**Author:** plan-creation worker (planner[v2])
**Status:** Ready for review — Round 3 (Reviewer reconcile) absorbed. Siblings `decisions.md` (D-1..D-11 + rulings R1–R5) and `requirements.md` (AC matrix incl. real-leg rows) have landed; this plan references them by ID/pointer and does not duplicate them.
**Authoritative research (read in full, file:line verified in THIS worktree):** `research-backend-binding.md`, `research-provider-reasoning.md`, `research-frontend.md` (same directory).

> **Precedence note.** Where the `plan-creation` template and this commission's dispatcher contract disagree, the dispatcher contract wins: the five required files and their required sections are preserved verbatim below.

---

## Objective

Let a model's **secondary upstream binding** speak the OpenAI **`/v1/responses`** wire protocol instead of `/chat/completions`, selectable per model in the admin FE, **without** changing the proxy's client-facing surface (`/v1/chat/completions` stays Chat-Completions in and out) and **without** changing the primary path by a single byte — **with ONE explicit carve-out (W6): client-echoed encrypted-reasoning entries (non-empty `data`) are stripped from non-responses outbound bodies** (inert today; pinned).

When true, the feature is complete: a chat model whose `api_type = "responses"` produces a correct `/responses` request upstream, correctly translates Responses SSE/JSON/errors/usage back into the CC shapes the existing pipeline already renders, the FE persists and round-trips the selection, and the default (`api_type` absent / `chat_completions`) is byte-identical to today.

---

## Scope

### In Scope
- **Backend flag** `api_type` on the `models` row beside `secondary_upstream_model`: migration 036 (sqlite+postgres up+down), `ModelConfig` field, validation, `Copy()`, store plumbing (21→22 columns), admin DTO + POST/PUT/copy mappings + gates. (Source: `research-backend-binding.md` §1–§5, §8.)
- **Responses wire adapter, provider-internal** (D-2): a provider in `pkg/providers` that implements the existing `Provider` interface (`interface.go:13-26`) and translates CC request ⇄ Responses wire, SSE ⇄ `StreamEvent`, error ⇄ `ProviderError`, usage ⇄ `providers.Usage`. (Source: `research-provider-reasoning.md` §1–§9.)
- **Executor seam** (D-1): read `api_type` in the secondary branch at `race_executor.go:536-563`, construct the Responses provider at the `:606-617` construction seam **only** when the secondary attempt is in play, **plus the FOUR lane-guarded `handleInternalStream` touches (Issue 3: done-arm reasoning chunk, initial role, terminal usage-details carrier, typed in-stream error)** and the **E8 encrypted-strip with the W6 carve-out** on non-responses lanes.
- **Usage breakdowns (leader ruling R1, T1.14a — IN scope):** `input_tokens_details.cached_tokens` / `output_tokens_details.reasoning_tokens` are **built** as an additive `pkg/providers` widening (D-6 Option 1), mapped-when-present / byte-identical-when-absent. **NOT covered by the B4 ruling** — its own accepted change. (Moved here from Out-of-Scope in the micro-edit pass so the heading no longer contradicts the bullet.)
- **FE reusable control** (ADDENDUM 1 A1–A4): a net-new radio group under `src/components/config/`, placed directly under the Secondary Upstream Model input, wired to both payload-type enumerations, hydration default, write normalisation, and component tests.
- **Verification** (ADDENDUM 2): Leg A (mocked `/v1/responses` suite + full gate) and Leg B (real upstream dev leg), reported **separately**.
- **Ship**: merge latest→master, CI, digest verify, deploy **backup daoduc first**, probe, daoduc dcs pin — **primary held**.

### Out of Scope (with reason)
- **Primary placement of the flag.** The adapter parameterises the SECONDARY binding only (`research-backend-binding.md` §1, §10.6). **W12 (stated precisely): the FE part is one line** (the component is placement-agnostic), **BUT a Primary flag needs real backend plumbing** — a new column ⇒ the full 21→22-style lock-step (14 SELECT literals, scans, binds) + admin DTO + FE payload enumerations. **Both await the Emperor's word**; the schema and seam leave room but this commission does not flip a primary lane.
- **Anthropic lane (`/v1/messages`, `handler_anthropic.go:91`).** A separate walk and a `directGetModel` consumer (`handler_groups.go:813`); whether `api_type` should apply there is **D-8, decided excluded**. The lane stays byte-identical.
- **`previous_response_id` continuity / server-side response store.** The proxy is stateless per request; continuity is client-owned (`research-provider-reasoning.md` §4). The adapter always sends full `input` and `store:false`.
- **Per-secondary credential / base URL / weight / enabled.** Not in the shipped schema (only the model name exists; `research-backend-binding.md` §1, §10.6). Inheriting the primary credential pool is the contract.
- **Raw-body / list-row request export, and any other `RequestDetail` surface change.** Unrelated lane.
- **Any live production model flip, any live-store config mutation, any paid upstream spend.**
- **Alternative placements — REFUTED by the Architect, recorded so they are not re-litigated cold (AR §1, S21):** (B) proxy-layer adapter — the race lane is typed end-to-end; no proxy-layer bytes exist to intercept except *under* the provider's HTTP client (a transport shim is strictly worse A); (C) new provider TYPE — provider identity is credential-borne and fixed before the secondary branch acts; the pool-homogeneity invariant blocks mixed chat/responses credentials. Placement A (provider-internal) ADOPTED.

### Runtime test-only scope (Leg B, explicitly bounded)
- Dev instance against an **isolated dev store** with a **copied** credential; `/v1/responses` wire-shape verified **first**; if the upstream does not serve `/v1/responses`, Leg B degrades to a **parity/baseline** leg and says so plainly (ADDENDUM 2 B3).

---

## Architecture Summary (D-2: provider-internal translation)

The translation lives **inside the provider**, not in a new adapter registry or a new client route. This reuses the existing pipeline: the coordinator only knows `Provider`; `handleInternalStream` already renders `StreamEvent` into CC SSE; `handleInternalNonStream` already consumes CC-shaped output; `streamResult`/`handleNonStreamResult` already relay CC bytes. Only the **secondary attempt's provider construction** changes — **coordinator / buffer / relay untouched; the executor gets exactly FOUR lane-guarded touches** (Issue 3 leader ruling — corrected from two): **(1) the done-arm `delta.reasoning_details` emission** before the finish chunk (D-3 streaming encrypted continuity: **nil-guarded** on `Response`/`Choices`/`Message`/details (the degenerate usage-only done has nil Choices — shared arm), **emitted via `buf.AddContent`** so an encrypted-only stream passes the winner gate's `HasModelContent`, **masked-structure byte pin** (`id`/`created`); details ride inside `Response.Message.ReasoningDetails`, D2 pin intact, no new `StreamEvent` field); **(2) the lane-guarded initial-role emission** — the thinking + tool_call arms prepend the CC role chunk when `firstChunk` is unflipped and the responses lane is active (`firstChunk` flips only in the content arm today — GAP-1); **(3) the terminal usage-details carrier** — the hand-built `map[string]int` at `race_executor.go:1133-1137` carries the nested breakdowns on the responses lane (T1.14b); **(4) typed in-stream error preservation** — the error arm at `:1184-1190` keeps the typed `*ProviderError` (`%w`/typed pass-through; Issue 5, T1.19b). Every touch is lane-guarded with a CC-lane byte-identity twin. (Source: `research-provider-reasoning.md` §1 line 49, §3 line 91, §6 lines 151-153, cross-cutting note 1; `decisions.md` D-3; `architecture-recommendation.md` B6/B7/B13; Approver iteration 001 Issues 3/5.)

```
 OpenAI CC client
   │  POST /v1/chat/completions  (CC JSON / CC SSE)
   ▼
 proxy.Handler.HandleChatCompletions  (handler.go:661)
   │  modelList build + group rewrite (:957) + reach filter (:1132) + sticky reorder (:1133-1134)
   ▼
 raceCoordinator  (handler.go:1182 / :1214)
   ├─ modelTypeMain   → c.models[0]  (race_coordinator.go:438-444)         [CHAT wire — unchanged]
   └─ modelTypeSecond → idle hedge   (race_coordinator.go:935-971)
         spawn → req.SetUseSecondaryUpstream(true)  (race_coordinator.go:514-517)
   ▼
 executeInternalRequest  (race_executor.go:496-714)
   │  SECONDARY branch (race_executor.go:536-563):
   │     internalModel = modelConfig.SecondaryUpstreamModel        (:545)
   │     apiType       = modelConfig.APIType                       ← NEW read (D-1)
   │     provider / apiKey / baseURL stay PRIMARY                   (:606-611)
   ▼
 provider construction seam  (race_executor.go:606-617; pkg var :45)
   │  apiType == "responses" → Responses provider  (pkg/providers; D-2)
   │      CC request   ──translate──▶  POST {baseURL}/responses
   │      Responses SSE/JSON ──translate──▶ StreamEvent / ChatCompletionResponse (CC-shaped)
   │      Responses error    ──translate──▶ *ProviderError            (D-9)
   │      Responses usage    ──translate──▶ providers.Usage           (D-6)
   ▼
 handleInternalStream (:692-698)  /  handleInternalNonStream (:713-725)
   │  builds CC SSE lines into streamBuffer  /  decodes CC JSON
   │  [D-3 + GAP-1 + Issue 3/5] handleInternalStream: FOUR lane-guarded
   │        touches — (1) done arm (:1082-1156): delta.reasoning_details
   │            chunk BEFORE the finish chunk (nil-guarded, buf.AddContent);
   │        (2) thinking/tool arms (:1054-1080/:994-1010): lane-guarded
   │            initial-role chunk when firstChunk unflipped (GAP-1);
   │        (3) terminal usage-details carrier (:1133-1137) on the
   │            responses lane (T1.14b); (4) typed in-stream error
   │            preservation (:1184-1190) (Issue 5, T1.19b)
   ▼
 streamResult (handler.go:1619+)  /  handleNonStreamResult (handler.go:2085-2214)   [UNCHANGED]
   ▼
 OpenAI CC client receives CC SSE  /  CC JSON
```

**Key property:** with `api_type` absent or `chat_completions`, the construction seam calls the *same* `newProviderClient` (`race_executor.go:45`, `:614`) that it calls today — the primary path and every non-responses secondary path are byte-identical.

### Component map (component → file:line → change)

| # | Component | Location (file:line in worktree) | Change |
|---|-----------|----------------------------------|--------|
| C1 | Migration 036 SQL (both dialects) | new: `pkg/store/database/migrations/{sqlite,postgres}/036_add_api_type.{up,down}.sql` | Add `api_type TEXT NOT NULL DEFAULT ''` (021 precedent, `research-backend-binding.md` §2 lines 63-73); `.down` drops the column (031 down precedent, §2 lines 68-70) |
| C2 | Migration registry | `pkg/store/database/migrate.go:24-109` (append after `:108`) | Append `{"036", "036_add_api_type.up"}` — **Amendment-1 trap**, ref §2 lines 58-61 |
| C3 | `ModelConfig` + constants | `pkg/models/config.go:388-389` (sibling); `:350-405` struct | Add `APIType string \`json:"api_type,omitempty"\``; consts `APITypeChatCompletions`/`APITypeResponses`; `NormalizeAPIType()` |
| C4 | Validation (**Issue 1 — split by surface**) | `pkg/models/config.go:1129-1134` (secondary gate); `:217` `ValidateKindRules` (image-gen `:260-261`, decision `:309-310`, group `group.go:78-79`) | **WRITE (POST/PUT + store write path): STRICT** — absent/empty accepted (⇒ chat_completions); unknown ⇒ **400 reject** (`TestAPITypeValidation_UnknownRejected`). **READ/SERVE: DEFENSIVE** — absent ⇒ chat_completions (no rewrite on read); unknown PERSISTED ⇒ chat_completions + server-log WARN (`NormalizeAPIType`; `TestNormalizeAPIType_UnknownValueToChatCompletionsWithWarn`). Non-default requires secondary; kind rejections |
| C5 | `Copy()` | `pkg/models/copy.go:140` (sibling of `SecondaryUpstreamModel`) | Carry `APIType` |
| C6 | Store plumbing (**14 SELECT literals** — AR B9, verified) | `pkg/store/database/store.go`: struct `dbModelRow:522-556`; **6 scans** `:1007-1029`/`:1134-1155`/`:1218-1239`/`:1416-1437`/`:1499-1520`/`:1549-1570`; **4 mappings** `:1034`/`:1161`/`:1245`/`:1374`; **3 dummy scans** `:1636`/`:1784`/`:1862`; **2 bind lists** `:1656-1678`/`:1803-1824`; **4 inline SELECT literals** `:1115-1121`/`:1124-1130`/`:1199-1205`/`:1208-1214`; mirror `:2089-2094` | 21→22 everywhere incl. **the shared strict-read consts** (C7) — omission = 503 on every model-dependent request |
| C7 | Query builder + strict-read consts (**Issue 2 corrected: 18 literals total**) | `pkg/store/database/querybuilder.go`: INSERT PG `:94` (**contains the EXCLUDED SET list — `api_type = EXCLUDED.api_type` inside the SAME literal**) / INSERT SQLite `:121`; UPDATE `:136`/`:159`; **8 SELECT literals** `:202/:212/:226/:236/:250/:260/:274/:284`; **`store.go` inline SELECTs `:1121/:1130/:1205/:1214` + consts `modelSelectColumnsPG:1346-1351` / `modelSelectColumnsSQLite:1353-1358`** | **18 distinct SQL string literals** (14 SELECT + 4 write); counting method = grep `FROM models\|INTO models\|UPDATE models SET` minus DELETE/group-claim/composer strings; `TestStore_ColumnSiteCount` authored from the phase1 §B enumerated table |
| C8 | Admin DTO | `pkg/ui/server.go:47-79` (`SecondaryUpstreamModel:73`) | Add `APIType string \`json:"api_type,omitempty"\`` |
| C9 | Admin decode (silent-drop hazard) | `pkg/ui/server.go:1067-1077` (POST), `:1611-1621` (PUT) | No `DisallowUnknownFields` — DTO must gain the field or FE writes are dropped (§5 lines 139-141) |
| C10 | Admin gates + mappings | POST gate `:1259-1267`, mapping `:1528`; PUT gate `:1817-1825`, mapping `:2037`; copy `:2303`; `modelConfigToDTO:2285-2307`; **`marshalBrokenModel` `kind_rules_parity_test.go:148-165` gains `api_type` (S11)** | Gate api_type (WARN-only for known-incompatible providers, S1); map field in every DTO↔config direction |
| C11 | Responses provider (**B1/B2 construction**) | new `pkg/providers/responses*.go` | **`type ResponsesProvider struct { *OpenAIProvider; … }`** — flavoured base via `NewProvider(providerType,…)` + `Name()` override; capability-delegates `SetSessionAttribution`/`SetDebugContext`/`SetRepairer` (B2); request translation (incl. gated-setter inputs), non-stream (builds `Message` itself, never `populateReasoningFromDetails` — S5), SSE (full D-10 suppress/ignore table), errors, usage (D-2 + AR B3/B4/B8) |
| C12 | Construction knob | `pkg/providers/factory.go:52-166` | `NewProviderWithAPIType(providerType, apiKey, baseURL, apiType)`: **calls `NewProvider(providerType,…)` + embeds** (B1); minimax+responses refused (S1); non-responses returns the base |
| C13 | Executor seam | `pkg/proxy/race_executor.go`: `:536-563` (read, **apiType hoisted out of the block scope**), `:606-617` (**ONE call** via the wrapper whose empty path hits the `newProviderClient` VAR — N-seam), `:45` (seam vars); **gated setters + tool_choice gate + MiniMax-gate skip + the E8 encrypted-strip with the W6 carve-out (T1.10b)**; **FOUR lane-guarded touches in `handleInternalStream` (Issue 3): done-arm emission (nil-guarded, `buf.AddContent`, B6/B7) + initial-role emission (GAP-1) + terminal usage-details carrier (T1.14b) + typed in-stream error preservation (T1.19b, Issue 5)** | Read `apiType` in the secondary branch; construct typed only for responses secondaries |
| C14 | FE type | `pkg/ui/frontend/src/types.ts:170` (adjacent) | `api_type?: 'chat_completions' \| 'responses'` |
| C15 | FE reusable control | new `pkg/ui/frontend/src/components/config/ApiTypeRadioGroup.tsx` | fieldset/legend + labelled radios, keyboard-operable, no colour-only state, purple theme, data-testids (A1) |
| C16 | FE wiring | `ModelForm.tsx` onSave type `:99-116`, insert `:699-700` (after secondary input `:682-699`, before peak divider `:701`), hydration `:233-249`, add-mode `:252-268`, payload `:421` | Render control; default; payload |
| C17 | FE second payload enumeration | `ModelsTab.tsx`: data type `:86-99`; payload sites `:115`, `:131`; optional badge `:407-421` | Add `api_type` to both payload types + both write sites |
| C18 | Tests | see `phase1-plan.md`, `phase2-plan.md`, `phase3-plan.md` | Go unit/integration + vitest + gate |
| C19 | Gate | `.agents/tester/phase2-gate.sh` (`research-frontend.md` §8) | Run with GATE_TREE = worktree |

---

## Phases

| Phase | Name | Objective | Exit criteria | Depends on |
|-------|------|-----------|---------------|------------|
| **P1** | Backend: flag end-to-end + `/v1/responses` wire adapter + unit tests | `api_type` persists and round-trips; Responses provider translates request/non-stream/SSE/errors/usage; absent/'' is byte-identical (with the W6 carve-out) | `go build -o /tmp/phase1-cmd ./cmd` (the gate's `-o` form), `go vet ./...`, `go test ./...` green; outbound-body goldens (store:false + unconditional include + tool flatten incl. `strict` + reasoning ordering) pass; **22-col matrix through the strict reads + `TestStore_ColumnSiteCount` (18 SQL literals, Issue-2 enumeration)** + DTO silent-drop regression pass; **T1.18a lane harness green**; **T1.14a usage goldens (breakdowns mapped-when-present, nil ⇒ byte-identical)**; primary byte-identical pin passes | — (self-contained) |
| **P2** | FE: reusable radio group + wiring + component tests | Operator can select Responses for a model's secondary binding; persists; legacy rows show Chat Completions | `vitest run` green from `pkg/ui/frontend`; `npx tsc --noEmit` EXACT parity with `tsc-baseline.txt`; `package.json` diff empty; **`pkg/ui/static` committed with the new `index-<hash>.js` (T2.11)** | P1 (DTO/JSON key + payload types) |
| **P3** | Verification: Leg A (mocked) + Leg B (real dev), reported separately | Full AC coverage under mocks; real upstream wire behaviour established or parity proven; rollback anchor recorded | `phase2-gate.sh` green on worktree; two separate evidence reports; wire-shape outcome stated plainly | P1 + P2 + isolated dev store + credential copy |
| **P4** | Ship: latest→master→CI→daoduc deploy→dcs pin; primary held | Backup host serves the new version; primary untouched | S1–S4 proceed; **S5 gated on the 5-item pre-flight** (render diff + node health + verified-running anchor **recorded before the deploy, R5** + **PG smoke, R3**); INDEX digest verified registry-side; daoduc healthy + **S6 two-track probe (edge `/v1/models` 200 — public by design; pod-direct `/healthz`/version/bundle hash — `/healthz` is on NEITHER ingress)**; primary hold reported | P3 (gate green) + S5 pre-flight |

---

## Dependency / Coupling Map

| | P1 | P2 | P3 | P4 | Real leg |
|---|---|---|---|---|---|
| **P1** | — | **tight** — `api_type` JSON key shared (DTO ↔ `types.ts` ↔ both payload types); P1 tests and P2 tests both pin the key | tight — P3 runs P1's suite in the gate | loose — P4 ships whatever P1+P2 produced | — |
| **P2** | tight | — | tight — P3 runs vitest + tsc parity | loose | — |
| **P3** | tight | tight | — | **gate is P4's prerequisite** | **tight** — Leg B consumes P1's provider + P2's wiring |
| **P4** | loose | loose | gate | — | — |

- **P1 ↔ P2 (tight):** the wire key `api_type` must be identical across **five** places — migration column (C1), `ModelConfig` json tag (C3), admin DTO json tag (C8), `types.ts` (C14), and both payload-type enumerations (C16/C17). A rename in any one place silently breaks round-trip (DTO decode drops unknown fields, `server.go:1067-1077`). Mitigation: one constant + a DTO round-trip test + a silent-drop regression test + a vitest payload assertion.
- **P1 internal (tight cluster):** migration ↔ `ModelConfig` ↔ store ↔ admin DTO are one lock-step unit — **14 SELECT literals** (8 querybuilder ×2 dialects + 4 `store.go` inline + **2 shared strict-read consts `modelSelectColumnsPG/SQLite`**), 6 scans, 3 dummy scans (`store.go:1636`/`:1784`/`:1862`), 2 bind lists, 4 mappings — all must grow together: dummy-scan misses fail writes at runtime; **consts misses 503 every model-dependent request** (AR B9). **Interface coupling (B4, LEADER RULED):** the additive `ChatCompletionRequest` widening (`ReasoningEffort`/`Metadata`, omitempty, nil ⇒ byte-identical) is a `pkg/providers` interface change accepted to avoid re-opening the statelessness leak — every non-responses lane stays byte-identical by construction.
- **P1 ↔ P3 (tight):** Leg A is P1's own suite plus the gate; P3 adds golden/parity pins and the real leg.
- **P2 ↔ P3 (tight):** vitest + tsc parity are gate steps.
- **P3 → P4 (gate):** P4 must not start until `phase2-gate.sh` is green on the worktree.
- **Real leg ← P1 + P2 (tight) and ← external (isolated dev store + credential copy):** owner devops/tester on the EXPERT team; blocked on a working `/v1/responses` upstream or degrades to parity (B3).
- **Cross-phase risks of the coupling:** an `api_type` key rename ripples into FE payload types + tests (P1→P2→P3); a DTO omission silently drops FE writes (P1 only, invisible until round-trip); the 21→22 lock-step failure is invisible until a write (P1).

---

## Cross-Phase Risks

| # | Risk | Impact | Likelihood | Mitigation (phase) |
|---|------|--------|------------|--------------------|
| R1 | `api_type` key drift between DTO / types.ts / payload types → FE writes silently dropped (no `DisallowUnknownFields`, `server.go:1071-1077`) | High | Medium | Single constant; DTO round-trip + silent-drop regression (P1); vitest payload assertion (P2); AC row (P3) |
| R2 | 21→22 column lock-step miss — **any of the 14 SELECT literals / 6 scans / 3 dummy scans / 2 bind lists** — writes fail at runtime; the strict-read consts miss = **503 `config_store_unavailable` on every model-dependent request** | High | Medium | 22-col matrix **through `GetModelStrict`/`GetModelByNameStrict`** + site-count lock-step test (P1, T1.8) |
| R3 | Migration registry append forgotten → 036 SQL silently inert (Amendment-1 trap, `migrate.go:53-57`…) | High | Low | Explicit registry test + dev-store boot smoke (P1/P3) |
| R4 | Provider-internal translation bypasses `ProviderError` → failover/quota/advance/async-meter degrade | High | Medium | Error goldens reuse `ProviderError`; existing `upstream_error_observability_test.go` + `model_not_in_plan_repro_test.go` stay green (P1/P3) |
| R5 | SSE dispatch on `event:` names instead of the JSON `type` → silent dispatch-trap (zero-value frames, indistinguishable from truncation) | High | Medium | Golden SSE tests + **loud mismatch guard** + non-vacuity RED (flip parser → RED) (P1/P3) |
| R6 | Reasoning replay broken at **hydration** (`HydrateReasoningDetails` drops `data`, `openai.go:1018-1033`) — the parse lane was never the break | High | High (if B5 missed) | **B5 task: `Data` field + `"data"` extraction + round-trip pin** (P1, T1.2b) |
| R7 | Primary path byte-regression from a stray `api_type` read | High | Low | Primary byte-identical pin (P1); `api_type` absent vs `chat_completions` byte-equality pin (P3) |
| R8 | FE control leaks into non-chat lanes (image-gen/decision/group) | Medium | Low | Kind-scoping exclusion test **on the ImgGen side** (`ImgGenModelForm.test.tsx:304-313` extended, S16) (P2) |
| R9 | Real leg unverifiable — upstream does not serve `/v1/responses` **from a REACHED host**; a DNS/connect failure must never be misread as parity | Medium | Medium | **B1.5 reachability pre-check + B3 three-arm verdict** (transport/protocol/parameter) (P3) |
| R10 | Credential leakage during the real leg — **and the MASTER KEY (R4: it NEVER leaves any pod — never extracted, never written to a file, never echoed; in-pod decryption on the backup pod, plaintext piped no-echo straight into the dev-store write; primary-pod fallback only inside the fence, else HOLD + escalate)** | Critical | Low | Credential hygiene hard constraints; `-c CONTAINER` pin + fail-closed stdin validation; report id/marker references only (sha256[:12]+len only if observed) (P3) |
| R11 | tsc baseline drift from new FE surface — in EITHER direction (the pre-existing `peak_hour_*` drift must NOT be "fixed") | Medium | Low | Exact-parity tsc step both ways (S17) (P2/P3) |
| R12 | Authoring `api_type` as nullable-`NULL` instead of `''` complicates scans | Low | Low | Choose `NOT NULL DEFAULT ''` (021 precedent), plain-string scan (P1) |
| R13 | **Recreate ship premise:** daoduc has no old/new coexistence (`strategy: Recreate`, `maxSurge: 0`, `replicas: 1`) ⇒ a failed boot migration is a FULL backup-host outage | High | Medium | **S5 pre-flight gate** (render diff + `kubectl get nodes` + anchor) — leader ruling #2; `helm rollback` recovery path documented (P4, B11) |
| R14 | Capability assertions skip `*ResponsesProvider` → OpenCode attribution / debug-buffer / non-stream repair silently lost on the responses wire | High | Medium | B2 capability interfaces + `responses_capability_test.go` (P1) |
| R15 | **Role chunk missing on reasoning-first / tool-first responses streams** (`firstChunk` flips only in the content arm — GAP-1) ⇒ clients see no `delta.role` leading chunk | High | High (certain without the fix) | T1.18c lane-guarded emission + role-first goldens + CC-lane byte-identity twin + non-vacuity RED (P1) |
| R16 | Brief's model fields (`subq-savant-1.4-free`) may not match the LIVE row (`coding-free2` disabled on primary, `internal_model = hy4-flash-free` per the 12-02 record) | Medium | High | B2 reads the live row first; reconcile + free-tier confirm; discrepancies stated plainly in the B7 report (P3) |

---

## Success Criteria

| # | Criterion | How to measure | Threshold |
|---|-----------|----------------|-----------|
| SC1 | `api_type` round-trips DB → GET → FE → PUT → DB | store round-trip test + DTO round-trip test + vitest persistence test | `responses` survives all hops; absent ⇒ `chat_completions` |
| SC2 | Default is byte-identical to today | outbound-body byte pin: absent vs `chat_completions`; **CC-lane zero-leakage fixture carrying `*_tokens_details` (`opencodego_test.go:53/:75/:77` shapes) proves the responses-only usage decode leaks NOTHING into the CC re-marshal (Issue 4)** | marshaled bytes `==` |
| SC3 | Responses non-stream → CC JSON | unit test on canned Responses JSON | `choices[0].message` content/tool_calls/reasoning_content; `finish_reason` tool_calls/length/stop |
| SC4 | Responses SSE → CC SSE ending `data: [DONE]` | golden SSE incl. tool loop + reasoning + encrypted replay | events map to content/tool_call/thinking/done; terminates `[DONE]`; **role-first (GAP-1/T1.18c): the initial `role:"assistant"` chunk is emitted first on reasoning-first AND tool-first streams** |
| SC5 | Errors stay classified | 4xx/5xx + in-stream `response.failed` tests | `ProviderError` with status/message; 429 retryable; 400/413/415/422 advance-blocked; model-not-in-plan vocabulary reachable |
| SC6 | Usage mapped and metered **incl. the R1 breakdowns** | non-stream + stream usage tests | prompt/completion/total populated; **`cached_tokens`/`reasoning_tokens` mapped when present, nil ⇒ byte-identical (T1.14a)**; metering rows appear |
| SC7 | Request hygiene | outbound-body golden | `store:false` always; **`include:["reasoning.encrypted_content"]` UNCONDITIONALLY** (S2 — a replay-only trigger never fires on a fresh conversation); **never** `previous_response_id`; malicious-client golden (input `store:true`+`previous_response_id` ⇒ outbound clean, S22); `n`/`logprobs`/`stream_options`/`stop`/penalties/`logit_bias`/`seed` stripped |
| SC8 | FE: create default + persist + legacy + lane-scoped | vitest | default `chat_completions`; select `responses` persists; absent shows `chat_completions`; other lanes send no `api_type` |
| SC9 | Zero new FE deps | `package.json` diff | empty |
| SC10 | Gate green on worktree | `phase2-gate.sh <worktree>` | all steps pass; tsc parity exact |
| SC11 | Two-leg evidence reported separately | P3 report | Leg A and Leg B on separate sections; wire-shape stated plainly |
| SC12 | Rollback anchor recorded; primary untouched | P3/P4 report | anchor image/digest recorded; `llm.ensem.dev` not deployed |

---

## Hard Constraints (operational fences + ADDENDUM 2, restated)

1. **MARKDOWN ONLY** for this planning worker: no implementation, no code edits, no builds/tests/npm, no commits (the planner commits the corpus).
2. **Read code only in the worktree**; never the stale main checkout (POK `main-checkout-stale-tree-trap`). Cite research file:line; do not invent line numbers.
3. **No live-store config writes** (models/credentials/tokens rows) at any phase; code fixes only.
4. **No paid upstream spend**; no 429 retry-storm.
5. **No primary deploy** — `llm.ensem.dev` is the live ensemble lane; this commission ships to **backup daoduc only** and reports the primary hold.
6. **Credential hygiene (Leg B, R4):** never echo secret VALUES; never place credentials in repo/worktree files, committed config, fixtures, logs, or transcripts. **The `INTERNAL_ENCRYPTION_KEY` master secret NEVER leaves any pod** — decrypted in-pod (backup preferred), plaintext piped no-echo directly into the dev-store write. Report id/marker references; `sha256(api_key)[:12]` + length **only if observation is unavoidable**; the master key is never in any report.
7. **ADDENDUM 2 rule 7:** Leg A (mocked) and Leg B (real) reported **separately**; never report a responses-path pass the upstream did not accept (B3).
8. **Real leg is bounded:** isolated dev store (`HOME=$(mktemp -d)` and/or `DATABASE_URL=sqlite:<tmp>`), few calls, short `max_output_tokens`, hard timeout, observed-flakiness reporting.
9. **Rollback posture:** flag absent ⇒ `chat_completions`; migration 036 additive ⇒ **image-only** rollback (store 035→036; Go fields untouched).

---

## Research Insights (what shaped this plan)

- **The flag attaches to the secondary binding, which is ONE string column** — no per-secondary credential/baseURL/weight exists; the secondary inherits the primary pool and swaps only the model name (`research-backend-binding.md` §1 lines 27-41; §6 lines 176-187). `api_type` is a sibling column.
- **Provider-internal translation is the established depth** (D2 precedent): the coordinator only knows `Provider`; a Responses-speaking provider keeps **coordinator / buffer / relay untouched**, and the executor gets **exactly FOUR lane-guarded touches** in `handleInternalStream` — done-arm reasoning chunk (D-3), initial role (GAP-1), terminal usage-details carrier (T1.14b), typed in-stream error (Issue 5/T1.19b) (`research-provider-reasoning.md` §1 line 49, §3 line 90-91, cross-cutting note 1; `decisions.md` D-3; Reviewer GAP-1).
- **The precise seam** is `race_executor.go:606-617` (after provider/baseURL/internalModel are final), reached by both primary and secondary; the secondary branch mutates only `internalModel` at `:545` (`research-backend-binding.md` §6 line 187).
- **The three 21-arg dummy scans** at `store.go:1636`/`:1784`/`:1862` are the single most failure-prone touchpoint for a new column (`research-backend-binding.md` §3, §10.2) — but the **full lock-step unit is 14 SELECT literals** incl. the shared strict-read consts (`modelSelectColumnsPG/SQLite` `store.go:1346-1358`), whose omission 503s every model-dependent request (AR B9/§6).
- **`convertToProviderRequest` (`race_executor.go:1199-1341`) is the lossy boundary of the request path** — zero read sites for `top_p`/`metadata`/`reasoning_effort`/`max_completion_tokens`, and `Extra` is a dead wire surface (`json:"-"`); the fix is **gated typed setters when `useResponses`** with the additive `ChatCompletionRequest` widening (`ReasoningEffort`/`Metadata`) — **LEADER RULED ACCEPTED** (the raw-body alternative re-opens the statelessness leak) (AR B4/§3).
- **The reasoning replay is dead at HYDRATION, not at parse** — `HydrateReasoningDetails` (`openai.go:1018-1033`) drops `data`; `parseOpenAIMessages` is log-only (the dispatch hypothesis was corrected in AR §11.4); the fix is the `Data` field + extraction (B5/T1.2b).
- **daoduc ships under `Recreate`** (`strategy: Recreate`, `maxSurge: 0`, `replicas: 1` — `k8s/templates/deployment.yaml:19-24`, `values.yaml:175`/`:3`): no old/new coexistence; a failed boot migration is a full outage; S5 is gated on render diff + node health (leader ruling #2, AR B11/§9).
- **Admin decode silently drops unknown fields** (`server.go:1067-1077`) — the DTO must gain `api_type` before the FE can persist it (`research-backend-binding.md` §5 line 141).
- **Responses is pure `data:` framing with a JSON `type` discriminator** — the adapter must dispatch on `type`, never `event:` names (`research-provider-reasoning.md`, cross-cutting note 6), with explicit suppress/ignore rows and a loud mismatch guard (AR B8/S7).
- **Error classification must stay reachable via `ProviderError`** or the whole failover/advance/metering machinery degrades (`research-provider-reasoning.md` §7 lines 172; cross-cutting note 5).
- **No radio precedent exists in the FE** — the reusable control is net-new, needs zero new deps (`research-frontend.md` §5 line 77; §1 line 18). Both payload-type enumerations (`ModelForm.tsx:99-116`, `ModelsTab.tsx:86-99`) must gain the field or tsc breaks (`research-frontend.md` gotcha 1).
- **The gate runs vitest only from `pkg/ui/frontend`** and judges tsc by exact parity with `tsc-baseline.txt` (`research-frontend.md` §8 lines 101-127); **step 7 archives HEAD ⇒ commit-before-gate** (AR N12).

---

## Pointers (do not duplicate)

- **`decisions.md`** (sibling worker) — evidence-based **D-1..D-11** + **leader rulings R1–R5 recorded verbatim**. This plan executes: **D-1** (construction knob + executor read), **D-2** (provider-internal translation — **corrected construction: embed the flavoured `*OpenAIProvider` base + `Name()` override + capability interfaces, AR B1/B2**), **D-3** (reasoning item before assistant output **+ streaming encrypted continuity — FOUR lane-guarded executor touches (Issue 3): done-arm chunk (T1.18b), initial role (GAP-1/T1.18c), terminal usage-details carrier (T1.14b), typed in-stream error (T1.19b/Issue 5); the replay fix is the `Data` field + hydration at T1.2b**), **D-4** (routing via the secondary hedge; B4 mechanism (i) primary), **D-6** (usage mapping **+ R1 breakdowns via T1.14a — responses-ONLY decode per Issue 4; the shared CC decode/re-marshal is untouched; NOT covered by B4**), **D-8** (Anthropic lane excluded), **D-9** (error mapping, S8 record correction). **D-11** (credential copy — **R4 supersede: in-pod decryption on the backup pod, master key never leaves any pod — `phase3-plan.md` B2**). D-5/D-7/D-10 are cited by ID only; see `decisions.md` for their content.
- **`architecture-recommendation.md`** (`69a6e14`) — the Architect's annotation layer; **§10 = consolidated checklist (B1–B14 + S1–S22 + NICE)**. ALL BLOCKING and ALL SHOULD are absorbed into the phase plans (task IDs cited per item); leader rulings: **B4 additive interface widening ACCEPTED; S5 entry condition RULED (pre-flight gate); R1 usage breakdowns (T1.14a); R2 `tools[].strict` binding; R3 PG smoke before S5; R4 master key never leaves any pod; R5 verified-running anchor before S5**. Reviewer Round-3 findings (GAP-1..3, W2/W4/W6-W13, B-1/B-2) absorbed — task IDs cited per item.
- **`requirements.md`** (sibling worker) — AC traceability matrix **including the real-leg rows (REAL-1..7)**. `phase3-plan.md` executes against it.
- **`research-backend-binding.md`**, **`research-provider-reasoning.md`**, **`research-frontend.md`** — authoritative file:line sources.
- Prior plan `.agents/shared/planning/secondary-upstream-model/` — its claims were re-verified in `research-backend-binding.md` §10; use it only for shape, not line numbers.

---

## Open Questions

1. **Resolved:** A1 option labels/helper texts are carried verbatim in phase2-plan.md (source: ADDENDUM 1 A1, Emperor 2026-12-09).
2. **Go field name — Resolved by the D-5 ruling:** wire key `api_type` is binding; the Go identifier follows as `APIType` (symmetry with `Kind`). The `secondary_upstream_api_type` alternative is REJECTED — do not rename.
3. **Real-leg upstream capability** (`/v1/responses` for the **LIVE row's internal_model**): unknown until B3 runs; the plan degrades gracefully to parity if unsupported (dev-only scope CONFIRMED by ruling). **Live-row caveat: `coding-free2` is DISABLED on primary with `internal_model` recorded as `hy4-flash-free` — Leg B reads the live row (phase3 B2); ADDENDUM 2's `subq-savant-1.4-free` is reconciled, not assumed.**
4. **TRACKED OPEN ITEM (Approver iteration 001, non-blocking): `handleValidateModel` (`server.go:2309-2374`) does not enforce the api_type rule** — the FE validate button reports `responses`-without-secondary as valid. **Owner: the delivery report** (not this commission's scope — the POST/PUT write gate enforces the rule; the validate endpoint is advisory only).
5. **Unverified externals — carried as named verification items** (phase3 exit criteria): PG fast-default on PG≥11 (verified by the AC-SCH-3 PG smoke); real upstream `*_tokens_details` population (observed in B4/B6); the exact Responses in-stream error shape (observed in B3/B4).
6. **Leader rulings (2026-12-09) — all three planned defaults STAND** (recorded verbatim in `decisions.md` §Rulings):
   - **D-5 → `api_type` (brief-literal).** Brief + ADDENDUM A1 specify the persisted key literally; D-1 shows secondary-only suffices, so the naming-collision concern is moot. If a primary flag ever lands, it gets its own name then. Do NOT rename to `secondary_upstream_api_type`.
   - **D-3 → dedicated `delta.reasoning_details` chunk immediately before the finish chunk.** Keeps the finish chunk byte-identical to today (zero regression risk for existing stream consumers) and gives encrypted reasoning its own rail, matching the non-stream shape.
   - **Real leg → dev-only confirmed.** Isolated dev store, READ primary / WRITE dev only, no live smoke on primary, mocked suite carries backend AC #2 if the real model lacks function calling, separate reporting per ADDENDUM 2 rule 7.
   - D-1 report sentence and D-8 lane behaviour were not among the framed questions and stand as planned (no objection raised).

---

## Source brief

The governing brief (main + ADDENDUM 1 + ADDENDUM 2) was supplied **in the dispatch**, not as a file in this plan directory. Its binding rules are restated in-repo so a reader can see where each requirement came from: **§Hard Constraints** (operational fences + ADDENDUM 2 rules), the **A1 option table in `phase2-plan.md` §Components** (verbatim option labels/helper texts + the two A1 rules), and **`phase3-plan.md` Leg B** (ADDENDUM 2 B1–B7 real-leg protocol).
