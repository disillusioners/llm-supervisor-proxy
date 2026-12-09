# Requirements: `/v1/responses` upstream protocol adapter + FE protocol selector

Date: 2026-12-09
Author: planner[v2] via requirements-analysis worker (commission `wi-ac82df5d`)
Status: Draft — Ready for Review
Source Request: Task brief (main + ADDENDUM 1 + ADDENDUM 2), verbatim, folded into this commission.
Worktree: `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-responses-api-adapter` (branch `feature/responses-api-adapter`, base `latest@298d1c7`).

**Citation legend.** Every `file:line` below is taken from the three authoritative research files in this plan dir — never re-derived, never from the stale main checkout (POK `main-checkout-stale-tree-trap`).
`B:` = `research-backend-binding.md` · `P:` = `research-provider-reasoning.md` · `F:` = `research-frontend.md`.
Where a citation text differs across the two research docs, the more specific one is used and both are given.

---

## Stakeholders

- **Requester:** Emperor (direct commission, 2026-12-01 → ADDENDUM 1 → ADDENDUM 2 2026-12-09).
- **Affected users:** every ensemble agent (llmproxy is the CRITICAL LLM substrate — every agent turn, including Ari's). Downstream API clients are unaffected by design (constraint 1).
- **Affected systems:** `llm-supervisor-proxy` chat lane (`/v1/chat/completions`), `pkg/providers` wire layer, `pkg/models` + `pkg/store/database` (new column), `pkg/ui/server` admin DTO, `pkg/ui/frontend` model form. NOT affected in v1: Anthropic lane, decision lane, image-gen lane (D-8, B:188).

---

## 1. Requirements Decomposition

### 1.1 Functional — Request translation, Chat Completions → Responses (brief §1)

| ID | Requirement | Rationale | Priority | Theme |
|----|-------------|-----------|----------|-------|
| FR-R1 | The adapter SHALL extract `role:"system"` / `role:"developer"` messages into the request's `instructions` field (or emit them as `{"type":"message","role":"developer","content":…}` items inside `input`), and SHALL keep a single consistent ordering across turns. | Responses separates instructions from the input item list; ordering drift silently changes model behaviour. | Must | Request translation |
| FR-R2 | `role:"user"` SHALL map to `{"type":"message","role":"user","content":[…]}`, with `text` parts mapped to `input_text` and `image_url` parts mapped to `input_image` (multimodal preserved). | Downstream clients send CC multimodal parts; Responses uses different part types. | Must | Request translation |
| FR-R3 | `role:"assistant"` messages carrying reasoning / encrypted-reasoning metadata from the previous turn SHALL emit the reasoning item BEFORE the assistant output item and BEFORE any `function_call` items. | Reasoning continuity requires the model to see its prior reasoning ahead of its prior output (constraint 4). | Must | Request translation |
| FR-R4 | `role:"assistant"` with `content` SHALL emit `{"type":"message","role":"assistant","content":[{"type":"output_text","text":…}]}`. | Responses assistant text parts are `output_text`, not `text`. | Must | Request translation |
| FR-R5 | `role:"assistant"` with `tool_calls` SHALL emit one `{"type":"function_call","call_id":tc.id,"name":tc.function.name,"arguments":tc.function.arguments}` item per tool call. | Tool-loop replay must preserve `call_id` identity for matching. | Must | Request translation |
| FR-R6 | `role:"tool"` SHALL map to `{"type":"function_call_output","call_id":msg.tool_call_id,"output":<stringified content>}`. | Responses has no `role:tool`; results attach by call_id. | Must | Request translation |
| FR-R7 | `tools` SHALL be flattened from `{"type":"function","function":{name,description,parameters,strict}}` to `{"type":"function",name,description,parameters,strict}`. | Responses has no nested `function` wrapper. | Must | Tools |
| FR-R8 | `tool_choice` SHALL be mapped for `"auto"`, `"none"`, `"required"`, and `{"type":"function","name":…}`. | Tool-selection semantics must survive translation. | Must | Tools |
| FR-R9 | `max_tokens` or `max_completion_tokens` SHALL map to `max_output_tokens` (both input spellings accepted). | CC clients use either spelling; Responses has one field. | Must | Parameters |
| FR-R10 | `reasoning_effort` SHALL map to `reasoning:{effort:<value>}`. | Reasoning budget control must reach the upstream. | Must | Reasoning |
| FR-R11 | When reasoning is active AND `store:false`, the request SHALL include `include:["reasoning.encrypted_content"]` so encrypted reasoning returns for multi-turn replay. | With `store:false` the upstream keeps no state; encrypted content is the only continuity carrier (constraint 2 + 4). | Must | Reasoning |
| FR-R12 | `temperature`, `top_p`, `stream`, `metadata` SHALL be passed through where the upstream supports them. | Sampling + attribution must not silently change. | Must | Parameters |
| FR-R13 | Unsupported CC fields (`n`, `logprobs`, `stream_options`, and similar) SHALL be stripped, and `stream_options.include_usage` SHALL be mapped to its Responses equivalent. | An unforwarded/unknown field can hard-fail the upstream; `include_usage` must not be dropped silently (usage would vanish). | Must | Parameters |
| FR-R14 | The adapter SHALL ALWAYS send `store:false` and SHALL NEVER send `previous_response_id`; the FULL converted conversation history SHALL ride in `input` on every turn. | Constraint 2 — cross-provider mid-conversation fallback between a `/v1/responses` and a `/v1/chat/completions` upstream stays seamless only if the proxy is stateless upstream-side. | Must | Statelessness |

### 1.2 Functional — Non-streaming response translation, Responses → Chat Completions (brief §2)

| ID | Requirement | Rationale | Priority | Theme |
|----|-------------|-----------|----------|-------|
| FR-N1 | Top level SHALL carry `id`, `object:"chat.completion"`, `created` (from `created_at`), `model`. | The client contract is CC-shaped and unchangeable (constraint 1). | Must | Response translation |
| FR-N2 | `response.output[]` items with `type=="message"` SHALL have their `output_text` parts CONCATENATED into `choices[0].message.content`. | CC has a single string content. | Must | Response translation |
| FR-N3 | `type=="function_call"` items SHALL append `{"id":item.call_id,"type":"function","function":{"name":item.name,"arguments":item.arguments}}` to `choices[0].message.tool_calls` (one per item, positional order preserved). | Tool calls must arrive in CC shape for client + proxy toolrepair + buffer. | Must | Response translation / Tools |
| FR-N4 | `type=="reasoning"` items SHALL populate `choices[0].message.reasoning_content` from the reasoning summary/content, AND the `encrypted_content` / item payload SHALL be preserved in a passthrough field on the assistant message so a client echoing the assistant message back keeps it. | Non-stream reasoning continuity (D-3); without the passthrough the next turn cannot replay reasoning. | Must | Reasoning |
| FR-N5 | `finish_reason` SHALL be `"tool_calls"` when any `function_call` item exists in `output`; `"length"` when `response.status=="incomplete"` due to `max_output_tokens`; `"stop"` otherwise. | CC clients branch on finish_reason; `incomplete` must NOT be surfaced as an error (D-9). | Must | Response translation |
| FR-N6 | `usage` SHALL map `prompt_tokens`=`input_tokens`, `completion_tokens`=`output_tokens`, `total_tokens`=`total_tokens`; the cached/reasoning breakdowns (`input_tokens_details.cached_tokens`, `output_tokens_details.reasoning_tokens`) SHALL be emitted as CC-format `prompt_tokens_details.cached_tokens` / `completion_tokens_details.reasoning_tokens` via additive `omitempty` fields (D-6) when present. | Metering + the existing log surfaces read CC keys (P:186 — `handleNonStreamResult` map extraction reads `prompt_tokens`/`completion_tokens` only). | Must | Usage |

### 1.3 Functional — Streaming SSE translation, Responses SSE → Chat Completions SSE (brief §3)

| ID | Requirement | Rationale | Priority | Theme |
|----|-------------|-----------|----------|-------|
| FR-S1 | Every `event: <type>` + `data: <json>` pair SHALL be translated into a single `data: <chat.completion.chunk>\n\n` line, and the stream SHALL terminate with `data: [DONE]\n\n`. Translation SHALL be driven by the JSON `type` field of the `data:` payload (Responses SSE is pure `data:` framing). | Framing is the client contract; driving off the JSON type is the only correct parser (P:234 note 6; P:70 — the CC lane ignores `event:` names). | Must | Streaming |
| FR-S2 | An initial role chunk `choices[0].delta={"role":"assistant"}` SHALL be emitted exactly once, on `response.created` or the first content/tool/reasoning delta (whichever arrives first). | The relay + log accumulators expect role on the first chunk (P:138). Exactly-once matters — duplicate role chunks are a client-visible regression. | Must | Streaming |
| FR-S3 | `response.output_text.delta` SHALL emit `delta={"content":event.delta}`. | Text streaming parity. | Must | Streaming |
| FR-S4 | `response.reasoning_summary_text.delta` and `response.reasoning_text.delta` SHALL emit `delta={"reasoning_content":event.delta}`. | Reasoning deltas must reach the client's reasoning channel, not `content` (D-10). | Must | Streaming / Reasoning |
| FR-S5 | On `response.output_item.added` with `item.type=="function_call"`, a sequential `tool_call_index` (0,1,…) SHALL be assigned and tracked keyed by `item.id`/`item.call_id`, and the initial delta SHALL be `{"tool_calls":[{"index":idx,"id":item.call_id,"type":"function","function":{"name":item.name,"arguments":""}}]}`. | CC tool deltas are positional-indexed; Responses is item-id-keyed (P:199). The FIRST delta must carry id+name (P:200). | Must | Streaming / Tools |
| FR-S6 | `response.function_call_arguments.delta` SHALL look up the tracked index and emit `{"tool_calls":[{"index":idx,"function":{"arguments":event.delta}}]}`; arguments SHALL be concatenated verbatim and kept a JSON string. | The upstream accumulator concatenates argument fragments by index (P:201). | Must | Streaming / Tools |
| FR-S7 | On `response.completed` / `response.incomplete` the adapter SHALL (a) capture final reasoning item metadata including `encrypted_content` when returned on `response.output_item.done`, (b) emit the final chunk with `choices[0].finish_reason` (`"tool_calls"` if any tool call streamed, else `"stop"`/`"length"`), (c) attach `usage` when requested/available, then (d) write `data: [DONE]`. | The finish chunk is the ONLY carrier for streaming encrypted reasoning on this lane (D-3), and for finish_reason + usage + `[DONE]` ordering (P:141). | Must | Streaming / Reasoning / Usage |
| FR-S8 | `response.failed` / `error` payloads SHALL be mapped into the standard OpenAI error JSON and the stream SHALL be closed cleanly (error event INSIDE the stream if bytes were already committed; normal HTTP status path if not). | Error propagation is an AC (§4.4); the post-commit shape is the pinned `sendSSEErrorUpstream` behaviour (P:163). | Must | Streaming / Errors |

### 1.4 Functional — Backend acceptance criteria as requirements (brief §4)

| ID | Requirement | Rationale | Priority | Theme |
|----|-------------|-----------|----------|-------|
| FR-T1 | Non-streaming AND streaming text completions SHALL work identically for existing `/v1/chat/completions` clients against an `api_type=responses` upstream. | AC 1a/1b. | Must | Backend AC |
| FR-T2 | A 2+ turn tool loop (`user` → `assistant` with `tool_calls` → `tool` result → `assistant` final) SHALL succeed with accurate `call_id` matching in BOTH streaming and non-streaming modes. | AC 2a/2b/2c — the tool loop is the hardest translation surface. | Must | Backend AC |
| FR-T3 | Reasoning summaries/deltas SHALL stream properly, and multi-turn tool calls with reasoning enabled SHALL NOT fail validation (incl. the streaming encrypted capture per FR-S7/D-3). | AC 3a/3b. | Must | Backend AC |
| FR-T4 | Upstream 4xx/5xx (rate limit, invalid params, context length exceeded) SHALL surface cleanly in Chat Completions error format, with the existing classification/advance behaviour preserved. | AC 4a–4d; D-9. | Must | Backend AC |

### 1.5 Functional — FE control spec (ADDENDUM 1 §A1) and defaults (§A2)

| ID | Requirement | Rationale | Priority | Theme |
|----|-------------|-----------|----------|-------|
| FR-A1.1 | The form SHALL render a radio button group with EXACTLY 2 options, placed under the "Secondary Upstream Model" section (F:682-699, inside the always-rendered internal panel F:604). | Addendum 1 A1 verbatim. | Must | FE control |
| FR-A1.2 | Labels SHALL read `v1/chat/completions` and `v1/responses`; the PERSISTED value SHALL be the token `chat_completions` / `responses` — never the path string (a `/v1/` prefix in the value would double up against the base URL). | Addendum 1 A1 verbatim + stated rationale. | Must | FE control |
| FR-A1.3 | Helper texts SHALL be verbatim: for `chat_completions` "Already supported by the proxy. **Default** for any newly created model."; for `responses` "New upstream protocol — served by the adapter this commission implements." | Addendum 1 A1 table, verbatim. | Must | FE control |
| FR-A1.4 | BOTH options SHALL be selectable; `v1/responses` SHALL NEVER be rendered `disabled` once the adapter lands in this release. | Addendum 1 A1 verbatim — a disabled responses option would make the whole FE leg dead. | Must | FE control |
| FR-A2.1 | A newly created model SHALL default to `api_type=chat_completions` with zero user interaction. | Addendum 1 A2/A4-2. | Must | FE defaults |
| FR-A2.2 | On read, a model whose `api_type` is absent / null / empty SHALL resolve to `chat_completions` — no behaviour change for any existing model. | Addendum 1 A2. | Must | FE defaults / back-compat |
| FR-A2.3 | On write, the flag SHALL persist per upstream binding (the SECONDARY binding) — NOT globally, NOT on the primary binding. | Addendum 1 A2 + A3; D-1/D-5. | Must | FE / schema |
| FR-A2.4 | Existing models SHALL NOT be rewritten on read; if a schema default is added it SHALL be additive with the absent/NULL case still resolving to `chat_completions`. | Addendum 1 A2 non-negotiable. | Must | Migration |

### 1.6 Functional — FE scope discipline (ADDENDUM 1 §A3)

| ID | Requirement | Rationale | Priority | Theme |
|----|-------------|-----------|----------|-------|
| FR-A3.1 | The control SHALL be implemented as a REUSABLE component (a shared radio group bound to an `api_type` form control), so Primary placement later is a one-line insertion. | Addendum 1 A3. There is no radio precedent in `src/` (F:77) — the component is net-new either way. | Must | FE component |
| FR-A3.2 | The selector SHALL appear on the SECONDARY binding ONLY in this commission; Primary placement SHALL be reported as a one-line follow-up awaiting the Emperor's word. | Addendum 1 A3. | Must | FE scope |
| FR-A3.3 | If the backend needs the same flag on the PRIMARY path to route correctly, the delivery report SHALL say so explicitly instead of silently widening scope. Per D-1 the v1 answer is: it does NOT — `api_type` is read only when `UseSecondaryUpstream` (B:166, B:174-176), so the primary path is byte-for-byte unchanged. | Addendum 1 A3 + constraint 3 + D-1. | Must | FE scope / backend |

### 1.7 Non-functional requirements

| ID | Category | Requirement | Metric | Target | Measurement |
|----|----------|-------------|--------|--------|-------------|
| NFR-1 | Transparency | Downstream `/v1/chat/completions` request/response contract unchanged (constraint 1). | Byte-diff of client-visible CC responses for `chat_completions` models; CC request field coverage | Zero diff; no new required client fields | CC-shape round-trip pin (P:210 — `interface_test.go:16` byte-identical precedent) + P3 real-leg baseline (REAL-5) |
| NFR-2 | Statelessness | `store:false` on every `/v1/responses` request; full history in `input`; no `previous_response_id` ever (constraint 2). | Outbound body inspection | 100% of responses-path requests: `store==false`, `previous_response_id` absent, `input` carries full history | Provider unit test asserting the OUTBOUND marshalled body (P:213 harness; precedent: imagegen forced-field trap — assert outbound body, not the upstream echo) |
| NFR-3 | Routing | The adapter is selected only via the per-binding `api_type` flag (constraint 3). | Read site count | exactly ONE read at the provider-construction seam `race_executor.go:606-617` (B:187), gated by `UseSecondaryUpstream` (B:166) | Code review + `api_type` unit tests at the seam |
| NFR-4 | Reasoning continuity | Reasoning/thinking blocks preserved across multi-turn tool loops without breaking other providers (constraint 4). | Multi-turn tool loop with reasoning enabled | 2+ turn loop passes; non-responses providers unaffected (no new field emitted unless reasoning active) | AC 3b test + existing reasoning suites green (P:210) |
| NFR-5 | Byte-stability | `api_type=chat_completions` models are byte-for-byte unchanged in behaviour (FE AC 5). | Outbound path + wire bytes | 100% of chat_completions models use the pre-existing `/chat/completions` composition (P:56-58) with no diff | Golden/parity suites `real_streaming_golden_test.go`, `real_streaming_parity_test.go` (P:224) + REAL-5 |
| NFR-6 | Dependencies | ZERO new npm dependencies (A4-7). | `package.json` diff | 0 added dependencies / devDependencies | `git diff pkg/ui/frontend/package.json` empty (F:13-18) |
| NFR-7 | Accessibility | fieldset/legend (or equivalent labelled group), each radio individually labelled and keyboard-operable, no colour-only state (A4-6). | Manual + component test | 2 individually labelled radios, both focusable, `fieldset`+`legend`, state not conveyed by colour alone | vitest component test (`getByLabelText` for both) + manual keyboard pass; net-new vs zero a11y precedent (F:87) |
| NFR-8 | Migration hygiene | Additive migration only; no visible migration event; no rewrite on read (A2). | Migration DDL diff; store read behaviour | 036 adds one nullable/default-'' TEXT column, no backfill UPDATE, no other ALTER; read path untouched for existing rows | `migrations/*/036_*.up.sql` review + registry append (B:58-61) + store round-trip test |
| NFR-9 | Styling | House-consistent Tailwind styling (A4-7). The FE is Tailwind-only — there is NO SCSS (F:86). | Class-string review | Label/helper/panel idioms from F:84-86 reused; secondary family purple accent (F:86, F:138) | Diff review of the TSX class strings |
| NFR-10 | Safety fences | Non-production model only; read-from-primary / write-only-to-DEV; credential hygiene incl. the encryption key (ADDENDUM 2 rule 2 + D-11); isolated dev store; no paid spend. | Violations | Zero secrets/keys in repo, worktree, fixtures, logs, transcript; zero primary-store writes; free-tier only | REAL-6 audit + fence checklist at gate time |
| NFR-11 | Performance | Translation adds no live-stream buffering; first-byte path unchanged for `chat_completions` models. | First-byte latency; buffered-chunk count | chat_completions path: zero new buffering (relay writes chunks verbatim, P:146); responses path streams per-delta | `real_streaming_firstbyte_test.go` (P:224) for the CC lane + no-buffer assertion on the responses translator |
| NFR-12 | Observability | `ProviderError` classification, usage metering and the async error meter keep working on the responses path. | Error rows / usage rows | Every Responses failure arrives as `*providers.ProviderError` with StatusCode+Message; usage flows through existing `SetUsage`/final-chunk/handleNonStreamResult sites | Provider error unit tests + `upstream_error_observability_test.go` pins (P:164, P:172, P:186) |
| NFR-13 | Rollback | Rollback is image-only; absence of the flag ⇒ `chat_completions`. | Rollback drill | Deploy old image → all models resolve to `chat_completions` (column inert), zero behaviour change | Migration is additive + absent⇒default (NFR-8); rollback drill is a P4 ship-step check |
| NFR-14 | Gate compliance | phase2-gate.sh steps 1–7 all green incl. tsc parity and build determinism. | Gate exit codes | Step 1 `go build ./cmd`; 2 `go vet`; 3 `go test` full suite; 4 vitest from `pkg/ui/frontend`; 5 tsc EXACT parity vs `tsc-baseline.txt`; 6 `make test`; 7 double-build determinism | F:119-128 verbatim |

### 1.8 Constraints

| ID | Type | Description | Source | Impact |
|----|------|-------------|--------|--------|
| C-1 | Process | MARKDOWN ONLY in this planning lane: no implementation, no code edits, no builds/tests/npm, no git commits. | Dispatcher | Planning corpus only; implementation begins at P1 of the phased plan; this planning lane is markdown-only |
| C-2 | Technical | `api_type` lives on the `models` row beside `secondary_upstream_model`, as migration **036** (`TEXT NOT NULL DEFAULT ''`, both dialects, + down + registry append). Latest shipped migration is 035 (B:53); the registry is an ordered slice, NOT a scanner — an unregistered SQL file is silently inert (B:58-61). | D-5, B:14, B:58-61 | A missed registry append = a silently dead column |
| C-3 | Technical | The admin decoder uses plain `json.NewDecoder` with NO `DisallowUnknownFields` — an `api_type` absent from the `Model` DTO is silently DROPPED on POST/PUT (B:141, decoders at B:145-146). | B:13, B:141 | DTO must gain the field FIRST or the FE write is a silent no-op |
| C-4 | Technical | Store plumbing is a 21-column SELECT/scan list today; a new column makes it 22, including THREE dummy scans with literal arg counts (B:247, B:94-95) and the query builder in both dialects (B:99-101). | B:79-104, B:247 | Six-plus touchpoints must move in lock-step or reads misalign |
| C-5 | Technical | The secondary binding inherits the PRIMARY credential pool and base URL — only the model name is substituted (B:32-33, B:176, B:187). | D-4, D-11 | The dev leg must force the secondary path deliberately (D-4), because it is an idle-timeout hedge, not the default route |
| C-6 | Technical | The `/chat/completions` path literal is composed INSIDE the provider (P:56-58, B:200); there is no path rewriting anywhere else. | P:56-58 | The responses adapter appends `/responses` at the provider layer |
| C-7 | Technical | `pkg/proxy` is the only consumer that can see the secondary binding; Anthropic/decision/imggen lanes ignore `api_type` in v1 (D-8, B:188). | D-8 | v1 scope is the chat race lane only |
| C-8 | Operational | Deploy flow: gates → master → CI → digest verify → **daoduc (backup) first** → probe → primary → probe → dcs pins two-step daoduc-first. In THIS commission the primary (llm.ensem.dev) deploy is HELD (live ensemble lane). | Fences + project metadata `deploy_authorization` | Ship phase = daoduc deploy + probe + daoduc pin; primary held and reported |
| C-9 | Operational | Prove `api_type` end-to-end on a NON-production model only. Never flip a live production model's `api_type` (a live-store CONFIG mutation — on the `never_auto_ask_back` list). | Fences, ADDENDUM 1 notes | Any live-store write needs an explicit ask |
| C-10 | Operational | Credential hygiene: the secret AND the shared `INTERNAL_ENCRYPTION_KEY` never materialize in the repo, a worktree file, a committed config, a fixture, a log line, or a transcript; report sha256 prefix + length only (ADDENDUM 2 rule 2, D-11). (env var `INTERNAL_ENCRYPTION_KEY`, `pkg/crypto/encryption.go:17`; key-file fallback `.encryption_key` `:19`) | ADDENDUM 2 rule 2, D-11 | Three prior incidents in this house; a fourth is unacceptable |
| C-11 | Operational | No paid-spend decisions. The ONLY sanctioned real-upstream smoke is ADDENDUM 2's free-tier `opencode` / `subq-savant-1.4-free` on the ISOLATED dev store. | ADDENDUM 2, fences | Bounded free-tier calls only |
| C-12 | Process | EXPERT team only (`agent_id=leader`) — llmproxy routes never go to sonic-*. | Project metadata `team_routing` | Criterion is CRITICALITY, not complexity |

### 1.9 Assumptions

| # | Assumption | Reason | Risk if Wrong |
|---|------------|--------|---------------|
| A-1 | The `opencode` upstream may NOT serve `POST /v1/responses` for `subq-savant-1.4-free`; a 404/405 downgrades the real leg to a PARITY/BASELINE leg only. | ADDENDUM 2 rule 4 explicitly anticipates this; no evidence either way was gathered. | If it DOES serve responses, we get a stronger leg (REAL-2/3/4); if not, AC 1–4 rest entirely on the mocked suite (acceptable per ADDENDUM 2, but must be said plainly) |
| A-2 | The free-tier model may not support function calling. | Free tiers frequently omit tools; unknown until probed. | AC 2 stands on the mocked suite (Leg A) and the report must say so — never fabricate a tool leg (ADDENDUM 2 rule 5) |
| A-3 | Reasoning items / `encrypted_content` are returned only when reasoning is requested and supported by the upstream. | Responses returns `reasoning` output items conditionally. | If neither mock nor real upstream exercises encrypted content, AC 3b's encrypted-capture half is proven only by the mocked suite |
| A-4 | Responses accepts `include:["reasoning.encrypted_content"]` with `store:false` and returns encrypted content on the finish path. | Documented OpenAI behaviour; not verified in this codebase. | If rejected, FR-R11 becomes a conditional include and AC 3b needs a documented limitation |
| A-5 | The `opencode` provider's base URL already ends in `/v1`, so appending `/responses` yields the correct path (same convention as P:56). | Base-URL convention documented at P:56; verified for credentials generally, not for this specific row. | A wrong base URL yields 404 on a CORRECT adapter — REAL-1 wire-shape verification distinguishes this (a 404 on `/responses` vs a 404 on the whole host) |
| A-6 | Type-only FE edits rebuild the bundle byte-identically, so no bundle commit is needed. | Blueprint FE gate fact (deterministic vite content hashing). | If a bundle changes, gate step 7 flags it; a cosmetic diff would need review |
| A-7 | The reasoning passthrough field on the assistant message (FR-N4) reaches the client without breaking existing CC clients. | It is an additive optional field, ignored by clients that don't read it. | If a client validates strictly, an unknown field could break it — mitigated by `omitempty` |

### 1.10 Out of Scope (Deferred)

- **Primary binding placement of the selector** — secondary only in this commission; one-line follow-up awaiting the Emperor's word (FR-A3.2, A3).
- **Anthropic lane honouring `api_type`** — D-8: the Anthropic passthrough is a separate walk (B:188); v1 is chat-race-lane only.
- **Decision and image-gen lanes** — ignore `api_type` in v1 (D-8, B:188).
- **Live production model flips** — a live-store CONFIG mutation; needs an explicit ask (C-9).
- **Paid upstreams / paid spend** — out of scope (C-11).
- **`previous_response_id`-based stateful continuity** — explicitly forbidden by constraint 2 (FR-R14).
- **Circuit breaker / probe / demote-and-exclude / provider retry** — the v208 observability fence remains closed; not reopened here (blueprint "Upstream Error Observability — Not built (fence held)").
- **Store-side reasoning persistence** — reasoning continuity is client-owned, not persisted (D-3, P:110-114).

---

## 2. AC Traceability Matrix

Phase column = the phase where the verification is FIRST executed, per the phased plan (`phase1-4-plan.md`): **P1** = backend `api_type` flag end-to-end + `/v1/responses` wire adapter + unit tests; **P2** = FE reusable radio group + wiring + component tests; **P3** = verification — Leg A (mocked suite + full `phase2-gate.sh` run) and Leg B (real upstream dev leg, ADDENDUM 2); **P4** = ship (daoduc only, primary held). Every Go/FE unit row is re-executed inside the P3 gate (steps 3–5).
Evidence leg: **Mock** = Leg A (mocked suite / unit / component); **Real** = Leg B (ADDENDUM 2 dev leg); **Both**.

### 2.1 Backend acceptance criteria (brief §4)

| AC ID | AC text (faithful) | Req IDs | Design component (file:line) | Concrete verification step | Phase | Leg |
|---|---|---|---|---|---|---|
| AC-1a | Non-streaming text completion works identically for an existing `/v1/chat/completions` client against a responses upstream. | FR-T1, FR-N1..N6, NFR-1, NFR-5 | Responses provider `ChatCompletion` impl mirroring `openai.go:118-210` (P:62); construction seam `race_executor.go:606-617` (B:187); non-stream extraction `handler.go:2162-2177` (P:182) | NEW `pkg/providers/responses_nonstream_test.go` — `TestResponsesProvider_NonStream_TextContent`, `TestResponsesProvider_NonStream_TopLevelFields`, `TestResponsesProvider_NonStream_UsageMapping`. Harness = httptest server returning a canned Responses body, `NewOpenAIProvider` precedent (P:213). Plus `pkg/proxy/responses_lane_test.go` — `TestResponsesLane_NonStream_ClientSeesCCShape` via the `newProviderClient` seam (P:216) | P1 | Both |
| AC-1b | Streaming text completion works identically, through to `data: [DONE]`. | FR-T1, FR-S1..S3, FR-S7, NFR-11 | Responses SSE parser mirroring `processStream` (P:66-71); `handleInternalStream` chunk building `race_executor.go:925-1156` (P:137-142); `[DONE]` at P:141; relay `streamResult` `handler.go:1619+` (P:146) | NEW `pkg/providers/responses_stream_test.go` — `TestResponsesStream_TextDeltas`, `TestResponsesStream_RoleChunkOnce`, `TestResponsesStream_DONEAndFinishPinned`. Golden-bytes assertion in `real_streaming_golden_test.go` style (P:224). Proxy-level: `TestResponsesLane_Stream_DONE` | P1 | Both |
| AC-2a | Streaming 2+ turn tool loop (`user` → assistant tool_calls → tool result → assistant final) succeeds. | FR-T2, FR-R5, FR-R6, FR-S5, FR-S6 | Responses function_call stream mapping steps 1–4 (P:198-202); tool-chunk emission `race_executor.go:977-1052` (P:139); `ToolCallBuffer` (P:196) | NEW `pkg/providers/responses_stream_test.go` — `TestResponsesStream_ToolCallAdded`, `TestResponsesStream_ArgumentsDeltasIndexed`, `TestResponsesStream_TwoTurnToolLoop` (scripted event sequence incl. second-turn replay of assistant tool_calls); proxy e2e `TestResponsesLane_Stream_TwoTurnToolLoop` asserting client-visible `tool_calls` accumulate | P1 | Both (real only if A-2 holds) |
| AC-2b | Non-streaming 2+ turn tool loop succeeds. | FR-T2, FR-N3, FR-R5, FR-R6 | `function_call` → `tool_calls` (FR-N3); repair pass `openai.go:158-188` (P:62, P:194); store extraction `adapter.go:188-202` (P:194) | `pkg/providers/responses_nonstream_test.go` — `TestResponsesNonStream_ToolCalls`, `TestResponsesNonStream_FinishReasonToolCalls`, `TestResponsesNonStream_TwoTurnLoop`; proxy `TestResponsesLane_NonStream_TwoTurnToolLoop` | P1 | Both (real only if A-2 holds) |
| AC-2c | Accurate `call_id` matching in BOTH streaming and non-streaming modes. | FR-T2, FR-R5, FR-R6, FR-S5 | `ToolCall.ID` carries `call_id` (P:192); id rides the FIRST tool delta (P:200); `function_call_output.call_id` mirrors `msg.tool_call_id` (FR-R6) | Assertions inside AC-2a/2b cases: `TestResponses_Stream_CallIDRoundTrip` and `TestResponses_NonStream_CallIDRoundTrip` — assert outbound `function_call.call_id` == outbound `function_call_output.call_id` == inbound CC `tool_calls[].id` | P1 | Both (real only if A-2 holds) |
| AC-3a | Reasoning summaries/deltas stream properly. | FR-T3, FR-S4, FR-S7, NFR-4 | thinking chunk arm `race_executor.go:1054-1080` (P:140 — emits ONLY `delta.reasoning_content`); `StreamEvent.ReasoningContent` (P:44) | `pkg/providers/responses_stream_test.go` — `TestResponsesStream_ReasoningSummaryDelta`, `TestResponsesStream_ReasoningTextDelta`, `TestResponsesStream_NoReasoningWhenAbsent` | P1 | Both (real only if A-3 holds) |
| AC-3b | Multi-turn tool calls with reasoning enabled do NOT fail validation; encrypted reasoning captured (non-stream on the message; streaming on the finish chunk per D-3). | FR-T3, FR-R3, FR-R11, FR-S7, FR-N4, NFR-4 | Done event carries `Response.Message.ReasoningDetails` (P:44, P:69); reasoning_details emit path `openai.go:569-625` (P:70); replay-before-output (FR-R3); `include` per FR-R11 | `pkg/providers/responses_stream_test.go` — `TestResponsesStream_EncryptedContentOnFinishChunk`, `TestResponsesNonStream_EncryptedPassthrough`, `TestResponsesStream_MultiTurnWithReasoning`; outbound assertion `TestResponsesRequest_IncludesEncryptedContentInclude` (asserts `store:false` + `include` in the OUTBOUND body) | P1 | Both (real only if A-3/A-4 hold) |
| AC-4a | Upstream 429 rate limit surfaces cleanly in CC error format. | FR-T4, FR-S8, NFR-12 | retryable status set `openai.go:329-335` + `parseRetryAfter` `:730-753` (P:73); `ProviderError` shape (P:47, P:172); classifier `IsRateLimitError` (P:47) | `pkg/providers/responses_error_test.go` — `TestResponsesError_429_Envelope`, `TestResponsesError_429_RetryAfter`; proxy `TestResponsesLane_429_ClientSeesCCError` (asserting `{"error":{type,message}}` per `adapter_openai.go:126-136`, P:122) | P1 | Both (real only if the free tier actually 429s — reported as an observation, never induced) |
| AC-4b | Upstream 400 invalid params surfaces cleanly. | FR-T4, FR-S8, NFR-12 | `clientAttributableStatuses={400,413,415,422}` `cred_failover_class.go:181-186` (P:168); `memberAdvanceBlocked` (P:168); `sendErrorUpstream` `handler.go:623-627` (P:162) | `pkg/providers/responses_error_test.go` — `TestResponsesError_400_Envelope` (Responses-shaped `{"error":{code,message}}` decode branch — the CC decode branch at P:172 does NOT cover it); `pkg/proxy/model_not_in_plan_repro_test.go`-style assertion that classification is preserved (P:220) | P1 | Mock |
| AC-4c | Context-length-exceeded (400 or 413) surfaces cleanly; `incomplete`+`max_output_tokens` is `finish_reason:"length"`, NOT an error. | FR-T4, FR-N5, FR-S7, NFR-12 | 413 in `clientAttributableStatuses` (P:168); finish_reason rule (FR-N5); D-9 | `pkg/providers/responses_error_test.go` — `TestResponsesError_ContextLength_400`, `TestResponsesError_ContextLength_413`; `pkg/providers/responses_nonstream_test.go` — `TestResponsesNonStream_IncompleteIsLengthNotError`; stream twin `TestResponsesStream_IncompleteFinishLength` | P1 | Mock |
| AC-4d | Upstream 5xx surfaces cleanly and keeps retry/advance semantics. | FR-T4, FR-S8, NFR-12 | retryable set `openai.go:329-335` (P:73); `rotationEligible` (P:169); advance consumption `race_coordinator.go:891` (P:170) | `pkg/providers/responses_error_test.go` — `TestResponsesError_5xx_Retryable`; `pkg/proxy/responses_lane_test.go` — `TestResponsesLane_5xx_Advances` via the stub-provider seam (P:216) | P1 | Mock |

### 2.2 FE acceptance criteria (ADDENDUM 1 §A4)

| AC ID | AC text (faithful) | Req IDs | Design component (file:line) | Concrete verification step | Phase | Leg |
|---|---|---|---|---|---|---|
| FE-1 | Radio group renders under "Secondary Upstream Model" with both options, correct labels + helper texts, and correct current selection on edit. | FR-A1.1..A1.4 | Insertion point F:682-699 inside panel F:604; label/helper idioms F:84; purple family accent F:86/F:138 | NEW `src/components/config/__tests__/ModelForm.apiType.test.tsx` — `renders two radios under the secondary section`, `labels read v1/chat/completions and v1/responses`, `helper texts verbatim`, `edit mode preselects stored value`. data-testid `model-form-api-type-group`, `api-type-chat-completions`, `api-type-responses` (kebab-case convention F:83) | P2 | Mock |
| FE-2 | New model form defaults to `v1/chat/completions` with no user interaction. | FR-A2.1 | add-mode init F:109 (`ModelForm.tsx:252-268`); default precedent F:105-112 | `ModelForm.apiType.test.tsx` — `create mode defaults chat_completions` (assert `checked` on the chat radio before any interaction) | P2 | Mock |
| FE-3 | Selecting `v1/responses`, saving, re-opening shows `v1/responses` still selected. | FR-A2.3 | `Model` type F:54 (types.ts:170); payload types F:24 (ModelForm.tsx:99-116) and F:72 (ModelsTab.tsx:86-146); PUT merge F:69 (useApi.ts:327-328) | `ModelForm.apiType.test.tsx` — `selecting responses emits api_type=responses in onSave payload`; `ModelsTab.apiType.test.tsx` — `round-trip: saved responses rehydrates selected`; server side `pkg/ui/server_api_type_test.go` — `TestServer_ModelDTO_APIType_RoundTrip` | P2 | Mock |
| FE-4 | A model saved before this change (no flag) opens showing `v1/chat/completions` and behaves identically. | FR-A2.2, A2.4 | hydration `??` defaults F:107 (ModelForm.tsx:233-249); kind-default precedent F:108 (ModelForm.tsx:496; types.ts:153-155) | `ModelForm.apiType.test.tsx` — `absent api_type hydrates chat_completions`; backend `pkg/models/config_api_type_test.go` — `TestModelConfig_APIType_AbsentIsChatCompletions`; `TestServer_ModelDTO_APIType_AbsentReadsChatCompletions` | P2 | Mock |
| FE-5 | A model with `api_type=responses` routes through the new adapter end-to-end; a `chat_completions` model is byte-for-byte unchanged. | NFR-5, NFR-3, FR-T1 | selection seam `race_executor.go:606-617` (B:187) gated by `UseSecondaryUpstream` (B:166); responses-vs-CC provider construction | (i) Mock: `pkg/proxy/responses_lane_test.go` — `TestResponsesLane_SelectsResponsesProvider`, `TestChatCompletionsLane_ProviderUnchanged` (asserts `newProviderClient` receives the same args and `/chat/completions` is still composed); (ii) Gate: `real_streaming_parity_test.go` green (P:224); (iii) Real: REAL-2/REAL-5 | P1 | Both |
| FE-6a | fieldset/legend (or equivalent labelled group); each radio individually labelled. | NFR-7 | net-new — ZERO `fieldset`/`role="radiogroup"` precedent in `src/` (F:77, F:87) | `ApiTypeRadioGroup.test.tsx` — `renders fieldset with legend`, `each input has an associated label` (query via `getByLabelText`), `aria-describedby wires helper text` | P2 | Mock |
| FE-6b | Keyboard-operable; no colour-only state. | NFR-7 | native `<input type="radio">` (F:18 — needs no dependency) | `ApiTypeRadioGroup.test.tsx` — `both radios are focusable and arrow-key switchable` (fireEvent.keyDown); review of class strings for a non-colour selected indicator; manual keyboard pass recorded in the P3 report | P2 | Mock + manual |
| FE-7 | Zero new npm dependencies; follows house form-control / settings-section patterns (Tailwind-only). | NFR-6, NFR-9 | package.json F:13-18; Tailwind idioms F:84-86 | Empty `git diff pkg/ui/frontend/package.json` and `package-lock`-equivalent; class-string review against F:84-86 (panel `bg-gray-800/50 rounded-md p-4 space-y-3 border border-gray-600/50`, label `block text-sm font-medium text-gray-300 mb-1`, helper `text-xs text-gray-400 mt-1`) | P2 | Mock |
| FE-8a | Unit/component test: default on create. | FR-A2.1 | as FE-2 | `ModelForm.apiType.test.tsx` case (same as FE-2) | P2 | Mock |
| FE-8b | Unit/component test: persistence round-trip. | FR-A2.3 | as FE-3 | `ModelsTab.apiType.test.tsx` case (same as FE-3) | P2 | Mock |
| FE-8c | Unit/component test: absent-flag → `chat_completions` resolution. | FR-A2.2 | as FE-4 | `ModelForm.apiType.test.tsx` case (same as FE-4) + backend resolution test | P2 | Mock |

### 2.3 ADDENDUM 1 §A2 back-compat rows

| AC ID | AC text (faithful) | Req IDs | Design component (file:line) | Concrete verification step | Phase | Leg |
|---|---|---|---|---|---|---|
| A2-1 | Create: a newly created model defaults to `v1/chat/completions`. | FR-A2.1, FE-2 | add-mode init F:109; admin POST decode (no `DisallowUnknownFields`) B:141, POST DTO→ModelConfig mapping B:145 (`server.go:1511-1531`) | `TestServer_ModelCreate_DefaultAPIType` (`pkg/ui/server_api_type_test.go`): POST without `api_type` → stored row resolves `chat_completions`; FE `create mode defaults chat_completions` | P1+P2 | Mock |
| A2-2 | Read: absent / null / empty resolves to `chat_completions`; no behaviour change; no visible migration event. | FR-A2.2, NFR-8 | coalesce/absent⇒default precedent B:129-132 (kind: `coalesce(kind,'')` B:130); `parseCredentialsJSON` house precedent B:131 | `pkg/store/database/database_api_type_test.go` — `TestStore_APIType_NullReadsAsChatCompletions`, `TestStore_APIType_EmptyReadsAsChatCompletions`; `pkg/models/config_api_type_test.go` — `TestValidate_APIType_EmptyOK` (mirrors `config_secondary_test.go:65-89`, B:125) | P1 | Mock |
| A2-3 | Write: the flag persists per upstream binding (secondary), not globally. | FR-A2.3, C-2 | column beside `secondary_upstream_model` B:22-25; DTO B:139 (server.go:73); POST mapping B:145 (`:1528`), PUT mapping B:146 (`:2037`) | `TestServer_ModelDTO_APIType_PersistsPerBinding`; `TestStore_APIType_InsertUpdateRoundTrip`; `TestServer_ModelDTO_UnknownFieldRegression` (a field NOT in the DTO is dropped — pins C-3 before/after) | P1 | Mock |
| A2-4 | No rewrite on read; any schema default is additive with absent still resolving to `chat_completions`. | FR-A2.4, NFR-8, NFR-13 | migration 036 nullable/default-'' + registry append B:58-61, additive precedent 031 B:63-73; no backfill UPDATE | Review `migrations/{sqlite,postgres}/036_*.up.sql`: zero UPDATE statements, single ADD COLUMN; `TestMigration036_RegistryEntryPresent`; read-back raw-row test proving no write on SELECT (`TestStore_APIType_ReadDoesNotRewrite`) | P1 | Mock |

### 2.4 Architecture constraint rows (brief, constraints 1–4)

| AC ID | AC text (faithful) | Req IDs | Design component (file:line) | Concrete verification step | Phase | Leg |
|---|---|---|---|---|---|---|
| ARC-1 | Downstream transparency: the client-facing `/v1/chat/completions` contract is unchanged. | NFR-1, FR-N1..N6, FR-S1 | CC-shape only ever leaves the proxy (P:131); relay writes buffered CC chunks verbatim (P:146) | `pkg/providers/interface_test.go`-style CC round-trip pin (P:210); `pkg/proxy/responses_lane_test.go` — `TestResponsesLane_ClientContractUnchanged` (byte-compare against a pre-change golden for a chat_completions model); REAL-5 baseline | P1 | Both |
| ARC-2 | Stateless upstream: `store:false` always; full history in `input`; no `previous_response_id`. | FR-R14, NFR-2 | request translation (FR-R1..R14); provider request marshal path mirroring `openai.go:121` (P:62) | `TestResponsesRequest_AlwaysStoreFalse`, `TestResponsesRequest_NoPreviousResponseID`, `TestResponsesRequest_FullHistoryInInput` — assert the OUTBOUND marshalled body (precedent: imagegen forced-field trap, asserts outbound not echo) | P1 | Mock (REAL-1 observes the real wire only for status; the body assertion is mock-side) |
| ARC-3 | Provider/model routing via the `api_type` flag (default `chat_completions`). | NFR-3, FR-A1.2, FR-A2.2 | single read site `race_executor.go:606-617` (B:187); `UseSecondaryUpstream` gate B:166/B:174-176; D-1 | `TestResponsesLane_SelectsResponsesProvider` + `TestChatCompletionsLane_ProviderUnchanged` + a grep-level review that `api_type` has exactly one runtime read | P1 | Mock |
| ARC-4 | Reasoning continuity across multi-turn tool loops without breaking other providers. | NFR-4, FR-R3, FR-R11, FR-N4, FR-S7 | reasoning replay ordering (FR-R3); `ReasoningDetails` request-side carry (P:37, P:98); MiniMax gate precedent `race_executor.go:650-664` (P:103) | `TestResponsesStream_MultiTurnWithReasoning` + `TestResponsesRequest_ReasoningItemPrecedesAssistantOutput`; regression: existing `openai_reasoning_test.go` (P:213) and MiniMax suites green | P1 | Both (real only if A-3/A-4 hold) |

### 2.5 ADDENDUM 2 REAL-LEG rows (Leg B — dev store, isolated)

All REAL rows run on an ISOLATED dev store: `DATABASE_URL=sqlite:/tmp/<session>/dev.db`, `HOME=$(mktemp -d)` (D-11); never the user's real `~/.config` config.db; primary is READ-only.

| AC ID | AC text (faithful) | Req IDs | Design component (file:line) | Concrete verification step | Phase | Leg |
|---|---|---|---|---|---|---|
| REAL-1 | Wire-shape verification FIRST: does `opencode` serve `POST /v1/responses` for `subq-savant-1.4-free`? 404/405 ⇒ parity leg only, said plainly. | NFR-10, A-1, C-6 | provider path composition `p.baseURL+"/responses"` mirroring P:56-58; base-URL convention P:56 | P3 manual action: with the dev model routed to the secondary path (D-4), issue ONE non-stream request and read the attempt/upstream status in the request log. Observable = the upstream HTTP status of the `/responses` attempt. If 404/405 → declare parity leg and proceed to REAL-5; do NOT report any responses-path AC as passing | P3 | Real |
| REAL-2 | Non-streaming completion through the responses path. | FR-T1, FR-N1..N6, ARC-1, ARC-2 | as AC-1a (P:62, B:187) | P3 manual: one `POST /v1/chat/completions` non-stream, `max_output_tokens` ~64, timeout ≤60s. Observable = CC-shaped JSON with `choices[0].message.content`, `finish_reason` in {stop,length}, `usage.prompt_tokens/completion_tokens` populated. Record the raw response shape facts (not the credential) | P3 | Real |
| REAL-3 | Streaming through to `data: [DONE]`. | FR-S1..S3, FR-S7, NFR-11 | SSE translator mirroring P:66-71; `[DONE]` P:141 | P3 manual: one `stream:true` request, `max_output_tokens` ~64. Observable = `data:` chunk sequence ending in exactly one `data: [DONE]`, first chunk with `role:"assistant"`, finish chunk with `finish_reason` (+`usage` if returned) | P3 | Real |
| REAL-4 | Tool-call round-trip — CONDITIONAL on the model supporting function calling. | FR-T2, FR-S5/S6, AC-2a/2b/2c | as AC-2a/2b (P:198-202) | P3 manual: 2-turn loop with one trivial function def. If the model returns a `function_call`: assert real `call_id` round-trip. If it does NOT support tools: state explicitly, make NO tool claim, and record "AC 2 proven by Leg A only" | P3 | Real (conditional) |
| REAL-5 | Parity/baseline leg: `api_type=chat_completions` byte-unchanged against a REAL upstream (run as fallback AND as baseline). | NFR-5, ARC-1, FE-5 | unchanged `openai.go:126`/`:221` composition (P:56-58) | P3 manual: same model with `api_type=chat_completions` (the copied row swapped, or a second copy) → non-stream + stream requests. Observable = identical CC shape to the pre-change code path; capture a byte-level diff of the client-visible response vs a same-model request through the unmodified composition. Doubles as the fallback proof if REAL-1 gives 404/405 | P3 | Real |
| REAL-6 | Credential hygiene + isolated store + labelling. | NFR-10, C-10, C-11, A-5 | credential copy via the proxy's own store surface (credentials are encrypted at rest; admin GET masks the key — D-11); ciphertext + shared key per D-11 (`crypto.Decrypt` `store.go:2299`; key-file fallback `.encryption_key`) | Audit checklist: (i) dev model id is `coding-free2-responses-test`; (ii) only sha256 prefix + length of the credential ever printed; (iii) `INTERNAL_ENCRYPTION_KEY` never in any artifact; (iv) `grep`-check the worktree + fixtures + report for secret shapes; (v) store path under a temp HOME / explicit sqlite path; (vi) zero writes to primary; (vii) the dev proxy decrypts the copied credential in-process — proven by a successful Test Connection on the dev instance BEFORE any real call (a wrong key/env name would otherwise surface as an auth failure on the real upstream) | P3 | Real |
| REAL-7 | Bounded execution. | C-11, NFR-10 | n/a (process) | Provenance record: call count (≤6 total across REAL-1..5), `max_output_tokens` ≤64 per call, hard timeout ≤60s per call, NO retry loop on 429, observed flakiness/rate-limit rate reported as a number | P3 | Real |

### 2.6 Real-leg coverage: what Leg B can and CANNOT prove

| AC | Leg B proves | Leg B cannot prove |
|---|---|---|
| AC-1a | Real upstream acceptance, real response JSON shape, real usage block, real `finish_reason` for one model | Byte-parity of translation across arbitrary content types (only one model/one prompt), and any multimodal mapping (not exercised) |
| AC-1b | Real SSE framing, real `[DONE]`, real deltas, real chunk ordering | Interleaving edge cases (duplicate usage chunk, mid-stream disconnect, post-commit failure) — those stay mock-side |
| AC-2a/2b/2c | Real `call_id` format and a real 2-turn loop, IF the model supports tools | Anything tool-related if A-2 fails; multi-tool, parallel tool calls, malformed arguments |
| AC-3a | Real reasoning deltas IF the upstream returns reasoning items (A-3) | Reasoning when the free tier disables it; encrypted content if not returned |
| AC-3b | Encrypted-content round trip IF returned (A-3/A-4) | Cases where `include` is rejected — mock-only |
| AC-4a..4d | One REAL 429 if the free tier rate-limits (observed, never induced); real 400 if params are rejected | Deterministic reproduction of each status class — 4b/4c/4d stay mock-side (cannot be induced on a free tier without abuse) |
| REAL-5 | `chat_completions` byte-stability against a REAL upstream for one model | Whole-lane byte-stability across all providers — the golden/parity suites carry that |
| Architecture 1–4 | Real downstream transparency for one model; real statelessness (server-side can only be observed indirectly — `store:false` is mock-asserted) | Outbound body assertions (`store:false`, no `previous_response_id`, full history) — mock-side; Leg B only observes effects |

---

## 3. Verification Coverage Summary

Phase attribution for this section: **unit suites are authored and green in P1/P2** (Go backend in P1, FE component in P2) **and are re-executed inside the P3 gate** (steps 3–5); the Leg A gate run and the Leg B real-upstream leg are P3 actions; the deploy step is P4.

### 3.1 Unit — Go (authored + green in P1; re-executed in the P3 gate, step 3)

| Package | New / extended file | Covers |
|---|---|---|
| `pkg/providers` | `responses_nonstream_test.go`, `responses_stream_test.go`, `responses_error_test.go`, `responses_request_test.go` (httptest harness per P:213; error envelope per P:73; quota vocabulary pin must be updated in the same change if touched, P:211) | AC-1a, 1b, 2a, 2b, 2c, 3a, 3b, 4a, 4b, 4c, 4d; FR-R1..R14, FR-N1..N6, FR-S1..S8; ARC-2 |
| `pkg/models` | `config_api_type_test.go` (mirror `config_secondary_test.go` patterns B:125) | A2-2; empty/absent validation; kind-scoping mirrors (image-gen/decision/group reject or ignore per B:45) |
| `pkg/store/database` | `database_api_type_test.go` (mirror the store matrix `database_test.go:1860-2140`, B:125) | A2-2, A2-3, A2-4; 21→22 column lists; the three dummy scans (B:94-95, B:247); both dialects |
| `pkg/ui` (server) | `server_api_type_test.go` | A2-1, A2-3; DTO silent-drop regression (C-3, B:141); GET/POST/PUT/copy mappings B:145-147 |
| `pkg/proxy` | `responses_lane_test.go` (stub-provider + real-provider-vs-httptest variants, P:216) | FE-5, AC-1a/1b/2a/2b/2c/4a/4d at integration depth; provider selection; `newProviderClient` args unchanged for CC |
| `pkg/proxy` (existing) | `real_streaming_golden_test.go`, `real_streaming_parity_test.go`, `real_streaming_firstbyte_test.go` (P:224), `upstream_error_observability_test.go` (P:164) | NFR-5, NFR-11, NFR-12 as regression pins |

### 3.2 Component — FE (vitest, run from `pkg/ui/frontend`, F:101; authored + green in P2, re-executed in the P3 gate, step 4)

| File | Covers |
|---|---|
| `src/components/config/__tests__/ApiTypeRadioGroup.test.tsx` | FE-1 (structure), FE-6a, FE-6b |
| `src/components/config/__tests__/ModelForm.apiType.test.tsx` | FE-1, FE-2, FE-3 (payload), FE-4, FE-8a, FE-8c |
| `src/components/config/__tests__/ModelsTab.apiType.test.tsx` | FE-3 (round-trip through `handleSaveModel`, F:72) |
| (extend) `ImgGenModelForm.test.tsx`-style exclusion, if the control must not appear elsewhere | excluded lanes unaffected (F:100, F:159) |

### 3.3 Gate — `phase2-gate.sh` steps 1–7 (F:119-128)

| Step | Command / check | Covers |
|---|---|---|
| 1 | `go build -o /tmp/phase2-cmd ./cmd` (real entry; root `test_load.go` is a stub — F:120) | compile integrity |
| 2 | `go vet ./...` | vet cleanliness |
| 3 | single full `go test -count=1 -timeout 240s ./...` with HOME quarantine (F:118, POK gate-02) | all Go suites, incl. the new ones |
| 4 | `( cd pkg/ui/frontend && npx vitest run )` | all FE component tests (NFR-14) |
| 5 | `npx tsc --noEmit`, expect exit 2, EXACT parity vs `tsc-baseline.txt` (F:124) | FE-1/FE-3 type surface (F:154 — both payload types must gain the field) |
| 6 | `make test` (exits 2 on recipe failure, F:125) | repo recipe parity |
| 7 | double `npm run build` in a scratch copy; sha256 manifest diff of `pkg/ui/static` (F:126) | build determinism (NFR-14) |

### 3.4 Integration / e2e

- **Leg A (mock, P3):** provider httptest for wire shape + proxy stub-provider seam for the full lane; scripted SSE sequences for tool loops and reasoning. Deterministic, in CI.
- **Leg B (real, P3):** ADDENDUM 2 REAL-1..REAL-7 on the isolated dev store; reported separately from the mocked suite (ADDENDUM 2 rule 7) with the wire path exercised, provider/model used, and what the real run proved that mocks could not.

### 3.5 Not fully automatable — manual steps + expected observable

| AC | Manual step | Expected observable |
|---|---|---|
| FE-6b | Keyboard pass on the rendered form (Tab / arrow keys / Space) | Both radios reachable and switchable without a mouse; selected state visible without relying on colour |
| REAL-1 | One non-stream request with the dev model routed to the secondary path | Attempt log shows the upstream HTTP status for the `/responses` attempt; 200/201 ⇒ responses leg valid; 404/405 ⇒ parity leg |
| REAL-2 / REAL-3 / REAL-4 | Bounded live requests per REAL-2..4 | Real CC-shaped JSON / real SSE with one `data: [DONE]` / real `call_id` round trip if supported |
| REAL-5 | Same model with `api_type=chat_completions` | Client-visible response shape identical to the pre-change composition |
| REAL-6 | Hygiene audit over worktree + fixtures + report | No secret or encryption key present; only sha256 prefix + length reported |
| REAL-7 | Provenance record | Call count, per-call token cap, per-call timeout, observed flakiness rate as numbers |
| Deploy (P4) | daoduc deploy → probe → daoduc pin; primary HELD | daoduc health probe 200; primary untouched and reported as held (C-8) |

### 3.6 Coverage gaps

1. **AC-2 (tool loop) has no real-leg guarantee** — conditional on the free-tier model supporting function calling (A-2). Mitigation: Leg A carries full AC-2 coverage; the report must state the limitation explicitly (ADDENDUM 2 rule 5).
2. **AC-3b's encrypted-content half may be unprovable on the real leg** if the upstream never returns reasoning items or rejects `include` (A-3/A-4). Mitigation: mock-side proof + documented limitation.
3. **AC-4b/4c/4d cannot be deterministically induced on a free tier** without abuse. Mitigation: mock-side only; REAL-4a coverage depends on observed rate limiting.
4. **Multimodal (`image_url` → `input_image`, FR-R2) is not exercised by ANY real leg** — the sanctioned model is text-focused. Gap stands; mock-side only.
5. **NFR-11 first-byte latency** is asserted on the `chat_completions` lane only; the responses lane's streaming latency is not benchmarked (no perf target was given). Flagged, not a failure.
6. **`api_type` on the PRIMARY binding** is out of scope by design (D-1/FR-A3.2); if the Emperor later asks, it is a schema column + one read at `race_executor.go:606-611` — no re-planning needed.
