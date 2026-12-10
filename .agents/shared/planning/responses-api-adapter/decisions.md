# Decisions — `/v1/responses` Upstream Protocol Adapter + FE Protocol Selector

Commission: **wi-ac82df5d** · worktree `llm-supervisor-proxy-wt-responses-api-adapter`
(branch `feature/responses-api-adapter`, base `latest@298d1c7a`) · 2026-12-09.
Author: planning WORKER (skill `technical-analysis`) · Status: **Reconciled — Round 4 (Approver iteration-001): all five blocking issues fixed (two-surface api_type validation; verified column-site enumeration; FOUR lane-guarded executor touches; responses-only usage decode; typed in-stream error preserved) + notes applied. Rulings R1–R5 stand.**
Basis: the three authoritative research files in this plan dir
(`research-backend-binding.md`, `research-provider-reasoning.md`, `research-frontend.md`) plus
read-only WORKTREE verification of every load-bearing line (main checkout is stale — never used).
No builds/tests/git run; MARKDOWN ONLY.

---

## 0. Context summary

The commission adds a second upstream wire protocol — OpenAI **`/v1/responses`** — as an alternative
to `/chat/completions` for a model's **secondary upstream binding**, plus a FE control to select it.
The shipped secondary binding is a single `models.secondary_upstream_model` TEXT column (migration
021); at request time the executor inherits the primary credential pool + base URL and swaps only the
model name in the `modelTypeSecond` idle hedge (`race_executor.go:536-563`, `race_coordinator.go:445-459`).
The protocol choice therefore attaches to that same row, beside `secondary_upstream_model`.

The proxy's internal contract is Chat-Completions-shaped end to end: `providers.Provider` emits
`StreamEvent`/`ChatCompletionResponse` (interface.go:13-158), `handleInternalStream` renders CC SSE
(`race_executor.go:863-1196`), the buffer/relay/masker are protocol-opaque but CC-shaped by
construction, and error classification consumes `*providers.ProviderError` (interface.go:179-190).
The adapter's job is a **wire swap under a fixed internal contract**: speak Responses upstream,
translate to/from the existing CC internal shapes, and leave the coordinator/executor/buffer/relay
untouched (D2 precedent — the MiniMax translator gate is the closest analogue).

Two evidence legs are required (ADDENDUM 2, binding): (i) the mocked `/v1/responses` suite in CI, and
(ii) a bounded REAL-upstream dev leg against the primary's `coding-free2` model
(`opencode` / `subq-savant-1.4-free`, free tier), reported separately. Wire-shape is verified FIRST;
a 404/405 makes it a parity/baseline leg only, said plainly. Round-3 refinements: the leg READS THE LIVE
ROW first (D-4/W4 — `coding-free2` is DISABLED on primary and its upstream model may be
`hy4-flash-free`), and the master key never leaves any pod (D-11/R4 — in-pod decryption on the daoduc
backup pod).

---

## D-1. Primary-path scope — secondary-only vs primary `api_type`

### Question
Does the backend need `api_type` on the PRIMARY binding/path for correct routing, or is
secondary-only sufficient for this commission?

### Evidence (worktree-verified)
- The per-attempt wire seam is **`race_executor.go:606-617`**: after `resolved` (provider/apiKey/
  baseURL) and `internalModel` are final (`provider := resolved.Provider; … if internalModel == ""
  { internalModel = resolved.InternalModel }` :606-611), the client is constructed at
  **`:613-617`** (`providerClient, err := newProviderClient(provider, apiKey, baseURL)`). This seam is
  reached by **BOTH** the primary resolution and the secondary override — the secondary branch
  (`:536-563`) only mutates `internalModel` at **`:545`** before this point.
- The secondary branch is gated by **`useSecondary := req.UseSecondaryUpstream()` (`:514-515`)**.
  That flag is set **only** on `modelTypeSecond` spawns: `race_coordinator.go:514-517`
  (`if mType == modelTypeSecond { req.SetUseSecondaryUpstream(true) }`); `modelTypeSecond` maps to
  `c.models[0]` (`:445-459`) and is spawned only from the idle hedge (`:969-971`).
- Therefore on the **primary** path `useSecondary == false`, the `:536-563` branch is skipped, and
  `internalModel == ""` until `:609` — the primary attempt is today **structurally identical** to
  pre-feature behaviour. The `api_type` flag can only be *read* inside the secondary branch, because
  that is the only place the binding identity (`modelConfig`) is re-fetched
  (`directGetModel`, `:540`) and the model name substituted.
- `directGetModel` is the execution-resolution read (`handler_groups.go:818`, row-identity, bypasses
  claims) — the same read a future primary placement would use.

### Options
1. **Secondary-only (recommended).** `api_type` is a property of the secondary binding; read at
   `:541`/`:545` inside the `useSecondary` branch; passed into provider construction at `:614`.
   Primary path untouched.
2. **Primary + secondary (column on the model row read unconditionally at `:606-611`).** Larger
   surface: every model row would carry an `api_type` that the primary path honours; more blast
   radius, changes primary behaviour for any model whose flag is set.
3. **Both via a per-binding struct** (over-engineering for v1 — the schema has no structured binding
   today; research-backend §1 shows the secondary binding is one string).

### Recommendation
**Option 1 — secondary-only.** Ship `api_type` as a property of the secondary binding only.

**(i) Primary behaviour stays byte-for-byte unchanged, pinned by:**
- the code path (`useSecondary=false` ⇒ `:536-563` skipped; `internalModel` falls through `:609`);
- the existing coordinator spawn/flag matrix (`race_coordinator_test.go:1290-1300`,
  `handler_lb_phase5_test.go:837-968`) which pins that only `modelTypeSecond` sets the flag;
- a **new regression test** on the primary attempt asserting it constructs the chat-completions
  provider and posts `{baseURL}/chat/completions` (the `newProviderClient` seam stub already exists
  at `race_executor.go:45`, swarmed in `cache_layer_separation_test.go:419-423` et al.);
- the streaming golden/parity harness (`real_streaming_golden_test.go`, `real_streaming_parity_test.go`)
  re-run to prove no CC-wire drift.

**(ii) A future Primary placement would need:** (a) a new column on `models` (e.g. `upstream_api_type`,
  or reuse the same column semantics if a later ruling makes the flag row-wide — the Leader's 2026-12-09
  ruling defers this: a future primary flag gets its own name then), (b) one read of
  it at **`:606-611`** (unconditional, from the same `directGetModel` row), (c) passing it into
  `newProviderClient` at `:614`. That is the documented one-line follow-up — no coordinator or
  executor restructuring.

**(iii) Exact sentence the delivery report must carry (ADDENDUM 1 A3):**
> "The backend treats `api_type` as a property of the **secondary upstream binding only**; the primary
> path is unchanged and constructs the chat-completions provider exactly as today (byte-for-byte,
> pinned by the primary-attempt regression + streaming golden tests). If the primary binding must also
> speak `/v1/responses`, that requires a new column and a single read at `race_executor.go:606-611` —
> a one-line follow-up, not a redesign."

_W12 supersession annotation (round 3): "one-line follow-up" is true ONLY of the FE insertion; the
sentence should not imply the backend side is one line — a Primary flag needs new-column backend plumbing
(full 14-SELECT-literal lock-step + DTO + FE payload enumerations). Both await the Emperor (see
Rollback/§Rulings, "Primary follow-up — stated honestly")._

### Consequences & risks
- The Responses adapter is reachable **only** when the secondary hedge fires (idle timeout). This is
  the honest v1 scope; D-4 explains how the dev leg exercises it deterministically.
- Requires the D-4 knob understanding (the hedge is the only trigger) — coupled decision.

### What would change the recommendation
If the brief (main body; §3 was supplied verbatim in the follow-up and concerns the streaming wire, not
the primary path) requires the **primary** upstream itself to speak Responses (e.g. a model whose
primary is responses-only), Option 1 is insufficient and Option 2 (primary column + `:606-611` read)
becomes mandatory. The D-1 report sentence itself STANDS as planned (Leader, 2026-12-09: not a framed
question, no objection — see §Rulings).

---

## D-2. Insertion depth — provider-internal vs ProtocolAdapter vs hybrid

### Question
Where does the CC↔Responses translation live: inside a Responses-speaking `Provider` (D2 precedent),
at the `ProtocolAdapter` layer, or a hybrid?

### Evidence
- **Provider interface** (interface.go:13-26): `Name/ChatCompletion/StreamChatCompletion/IsRetryable`.
  A Responses provider implements it and emits the SAME `StreamEvent` vocabulary (content/tool_call/
  thinking/done/error) and the SAME `ChatCompletionResponse` — translation is internal (research-prov §1).
- **Coordinator/executor know only `Provider`** (`race_executor.go:613-617` constructs it; the call
  sites `:717-725`/`:692-698` call `ChatCompletion`/`StreamChatCompletion`). Nothing above the
  provider is protocol-aware.
- **No adapter registry exists** — **and the plan's "no precedent" claim is over-stated (S21a).** The
  two client lanes are route-keyed (`/v1/chat/completions` → handler.go:661; `/v1/messages` →
  handler_anthropic.go:91); `ProtocolAdapter` has zero production construction sites (only
  `ToStoreMessages`, handler_functions.go:107). BUT a production **proxy-layer request-body mutation in
  the race lane DOES exist**: the MiniMax translator gate (`race_executor.go:642-690`) rewrites `bodyMap`
  before conversion. That is precedent for body *flavour* mutation only — not for URL/SSE/error/framing
  swaps. The strongest adapter variant, a **transport shim** beneath the provider's HTTP client, leaves
  the relay untouched but is a strictly worse A (same kernel, split error/usage ownership, one hop
  further from the vocabulary) — record it as examined and refuted (research-prov §5).
- **R3 layering**: `pkg/providers` must not import `pkg/proxy/translator` *types* (interface.go:53-58);
  provider→translator import is HELPER-ONLY (`openai.go:20-31`). A Responses provider inside
  `pkg/providers` must mirror its own entry types locally (the `ReasoningDetailEntry` precedent,
  interface.go:59-65).
- **Factory/knob precedent**: `NewProvider(providerType, apiKey, baseURL)` (factory.go:52-166); flavour
  flags `openCodeGo`/`openCodeZen` are PRIVATE, factory-set-only struct fields (factory.go:118/:134) read
  by the kind-checked attribution seam (`openai.go:104-110`). **Correction to the earlier draft's
  "flavour flags preserved" claim (`decisions.md:167-168`):** that is only achievable if the
  ResponsesProvider EMBEDS the `*OpenAIProvider` built by `NewProvider(providerType,…)` — a standalone
  struct cannot reach the private flags (B1). The base-URL path is composed INSIDE the provider
  (`openai.go:126`/`:217-221`), never by the caller (research-backend §7).
- **Testability**: httptest at the provider layer is the established harness (`lightllm_test.go:74/155/206`,
  `openai_reasoning_test.go:233-273`); the `newProviderClient` seam (`race_executor.go:45`) is the
  established stub point for executor-level tests.
- **Anthropic-lane analogy**: the Anthropic lane translates in the `translator` package + handler
  (`translator/response.go`, `incremental_stream.go`) — but that is a full CLIENT-protocol lane
  (Anthropic clients in, CC up), whereas this commission swaps the UPSTREAM protocol under a CC client
  protocol. The provider seam is the analogue of the MiniMax repair/translate gate
  (`race_executor.go:642-690`), not of the Anthropic lane.
- **MiniMax gate is keyed on MODEL IDENTITY, not the constructed provider** (`raceIntProviderIsMiniMax(cfg,
  req.modelID)`, race_executor.go:82); it fires `TranslateRequestBody` (:648-652) + the `ReasoningSplit`
  setter (:668-674) independent of `api_type` — so a MiniMax model with a `responses` secondary would get
  translator mutations AND a ResponsesProvider unless the gate is skipped (S1).

### Options
1. **Provider-internal Responses-speaking `Provider`** — a new file `pkg/providers/responses.go`
   implementing `Provider` (embedding the flavoured `*OpenAIProvider`); request translation,
   SSE→`StreamEvent`, error→`ProviderError`, usage→`Usage` all inside `pkg/providers`.
   Coordinator/executor/buffer/relay untouched.
2. **Proxy-layer translator (two variants — both refuted, S21a):** (a) a byte-exact bidirectional SSE
   re-framing shim with a registry (the plan's "replicate the raw-relay" reading — B's weakest); (b) a
   **transport shim** beneath the provider's HTTP client that leaves the relay untouched — examined and
   refuted: it is A's kernel relocated one hop further from the vocabulary it translates, with split
   error/usage ownership and no selection key. `ProtocolAdapter` (`adapter.go:26-56`) is client-facing
   shaped (no upstream-response hook, no selection key, no construction site).
3. **Hybrid** — new factory entry `responses` returning a variant of `OpenAIProvider` (a
   `responsesWire` flag like `openCodeGo`) whose `ChatCompletion`/`StreamChatCompletion` append
   `+"/responses"`. Keeps the shared header/error/HTTP plumbing but put `if` branches into the
   1,133-line god-provider with dual parsing paths — the embedding in Option 1 avoids that.

### Recommendation
**Option 1, constructed via Option 3's mechanism — corrected per B1/B2/S1.** Concretely:
- Implement **`type ResponsesProvider struct { *OpenAIProvider; apiType string; … }`** in
  `pkg/providers/responses.go` — it EMBEDS the flavoured `*OpenAIProvider` and overrides `Name()` to
  return the real `providerType`; request translation, SSE→`StreamEvent`, error→`ProviderError`,
  usage→`Usage` live in the new file. The embedded base is the single source of identity/headers/error
  plumbing (setHeaders openai.go:288-299, handleError shape :310-367), which it owns with its own
  `/responses` path (`pkg.baseURL+"/responses"`), never by the caller.
- **Construction (B1):** a new factory function `NewProviderWithAPIType(providerType, apiKey, baseURL,
  apiType string)` calls `NewProvider(providerType, apiKey, baseURL)`, type-asserts `*OpenAIProvider`,
  and returns `&ResponsesProvider{OpenAIProvider: base, apiType: apiType}`. This preserves the private
  flavour flags (`openCodeGo`, factory.go:134). Prefer the new function over changing `NewProvider`'s
  signature (keeps ~14-16 test stubs byte-stable).
- **Capability widening (B2):** the concrete-type assertions that would otherwise silently skip a
  standalone ResponsesProvider must be widened to capability interfaces — `AttachOpenCodeGoAttribution`
  (`opencodego.go:334`), `SetDebugContext`/`SetRepairer` (`internal_handler.go:392/:399`), and the
  non-stream repairer wiring (`race_executor.go:709`). `ResponsesProvider` delegates these to the
  embedded base's kind-checked methods. Without this the responses lane loses OpenCode attribution
  (`x-opencode-session`/UA), debug-buffer saving, and non-stream tool repair.
- **MiniMax exclusion (S1):** enforce at the FACTORY — `providerType == minimax && apiType == "responses"`
  ⇒ construction error (mirroring the typesafe/9router not-implemented posture, factory.go:84/:162) —
  AND skip the executor's MiniMax translation gate when `useResponses` (the gate is model-identity-keyed,
  race_executor.go:82/:648-674). Add WARN-only at POST/PUT for known-incompatible providers
  (minimax/9router/anthropic/gemini/typesafe). Do NOT add a general provider allowlist at validation.
- **Seam (one call, N-seam):** add `newProviderClientWithAPIType` next to `newProviderClient`
  (race_executor.go:45); its empty-`apiType` path routes through the `newProviderClient` VAR (not
  `providers.NewProvider`) so existing test stubs keep applying on the shared call site. **NFR-3 — the
  read is HOISTED, not "at the construction seam":** `api_type` is READ in the secondary branch
  (`race_executor.go:536-563` — `directGetModel` `:540`, the read beside the `:545` swap) and the VALUE
  is carried to the construction call (`:614`); the construction seam receives an already-read value.
  Keep `pkg/providers` self-contained (mirror entry types locally; no
  translator type imports).

### Consequences & risks
- Blast radius: one new provider file (~600-800 lines) + a factory function + the executor seam read
  + additive interface fields (D-6/D-3) + capability-interface widening (B2) + tests.
  Coordinator/buffer/relay/relay-masker untouched.
- The route-keyed lanes mean the Responses adapter needs no new dispatch branch (it rides the existing
  race lane under a swapped provider).
- Testability: httptest at the provider (canned Responses JSON + Responses SSE) + the
  `newProviderClientWithAPIType` stub at the executor. Both established. Stub BOTH `newProviderClient`
  and `newProviderClientWithAPIType` in seam tests; no `t.Parallel()` on seam-swapping tests.

### Request-side correctness the provider cannot fix alone (B3/B4/S4)

`convertToProviderRequest` (`race_executor.go:1199-1341`) is the LOSSY boundary: it drops `top_p`,
`reasoning_effort`, `metadata`, `max_completion_tokens`, `response_format`, `parallel_tool_calls`, `user`,
`seed`, `stream_options`, and **MANGLES `tool_choice`** via `TranslateOpenAIToolChoiceToAnthropic`
(`none→auto`, `required/any→any`, named→`{type:"tool",name}`, `:1331-1334`). `Extra` is `json:"-"` and
populated only from a literal `body["extra"]` key (a dead wire surface). So the fixes live in the EXECUTOR,
gated on `useResponses`, mirroring the proven `ReasoningSplit` setter (`:682-690`):
- **B4 (RULED — additive interface widening):** add `ReasoningEffort string` + `Metadata map[string]any`
  (omitempty; nil ⇒ byte-identical) to `pkg/providers.ChatCompletionRequest`; set them (plus `TopP`, and
  `max_completion_tokens → MaxTokens` fallback) via gated typed setters when `useResponses`.
- **R2 (RULED) — `tools[].strict`:** add `Strict *bool json:"strict,omitempty"` on `ToolFunction`
  (interface.go:85-95) + READ it in the request build (allowlist builder) + a golden pin. Same additive
  acceptance as B4 (nil ⇒ byte-identical; `strict` is currently DROPPED by the converter, :1307-1330).
- **B3:** gate `TranslateOpenAIToolChoiceToAnthropic` OFF when `useResponses` (the decision is known at
  `:536-563`, BEFORE conversion at `:667`) and map the CC-native `tool_choice` domain natively.
- **S4 / W13 — image `detail`: CORRECTED — parity is preserved by NOT propagating.** Client-supplied image
  `detail` is NOT populated on ANY lane today: `ImageURL.Detail` exists on the type
  (interface.go:118-122) but no construction site populates it, and the race-lane converter sets ONLY
  `URL` (race_executor.go:1225-1232). The responses request build therefore does the same (URL-only
  `input_image`), the image-`detail` propagation item is DROPPED from the golden, and the golden asserts
  the CC-native shape (no fabricated `detail`).

### What would change the recommendation
If a future requirement needs CLIENT-facing Responses support (clients POSTing `/v1/responses` to the
proxy), that is a client-lane concern requiring a route + adapter — out of scope here (the brief is an
*upstream* adapter + a protocol SELECTOR, not a new inbound route).

---

## D-3. Encrypted-reasoning passthrough

### Question
Where exactly does encrypted reasoning live, how is it surfaced to the client, how does it replay, and
how does it stay consistent with the single-winner reasoning rule and the MiniMax translator?

### Evidence
- **Typed carrier precedent**: `providers.ChatMessage` carries `ReasoningContent string`
  (interface.go:74) + `ReasoningDetails []ReasoningDetailEntry` (interface.go:81, request-side carry);
  `ReasoningDetailEntry{Type,ID,Format,Index,Text}` (interface.go:59-65) is a local mirror (R3,
  interface.go:53-58). `ChatCompletionRequest.ReasoningSplit *bool` (interface.go:49) is the additive-
  field precedent for a typed optional flag.
- **THE REPLAY IS DEAD WITHOUT THE `Data` FIELD (B5).** `ReasoningDetailEntry` has NO `Data` field
  (interface.go:59-65) and `HydrateReasoningDetails` (openai.go:997-1033) extracts only
  `type/id/format/index/text` — the encrypted `data` is silently dropped on hydration. Adding the field
  + extraction is a REQUIRED Phase-1 task, not an implicit consequence. (The break is at hydration, NOT
  at `parseOpenAIMessages`, which is request-log-only.)
- **Client→upstream replay**: `parseOpenAIMessages` extracts `reasoning_content` into
  `store.Message.Thinking` (adapter_helpers.go:68-71) — store-side is text-only; `store.Message`
  carries only `Thinking` (memory.go:97-104). The race-lane request hydration goes through
  `convertToProviderRequest` (race_executor.go:1199) which hydrates `chatMsg.ReasoningContent` (:1267-1270)
  and `chatMsg.ReasoningDetails = providers.HydrateReasoningDetails(msg)` (:1279; helper openai.go:997-1033).
- **Single-winner rule** (openai.go:189-201): on the RESPONSE side, `reasoning_details` non-empty WINS
  and `reasoning_content` is ignored; details nilled for omitempty (no leak).
- **MiniMax translator** strips `reasoning_content` → `reasoning_details` with Type `"reasoning.text"`
  (`minimax.go:105-133`), gated by `raceIntProviderIsMiniMax(cfg, req.modelID)`
  (race_executor.go:82/:660). A Responses provider (opencode) is NOT MiniMax, so the gate does not fire
  on the responses lane — but a client could still send BOTH fields.
- **thinkingSink invariant** (internal_handler.go:32-41, capture :98-100, enforced :379-396): thinking
  bytes NEVER go to the client `ResponseWriter` as raw CC chunks on the internal lane — they ride
  `delta.reasoning_content`, captured by the buffer.
- **`handleInternalStream` thinking arm** (race_executor.go:1054-1080): emits ONLY `delta.reasoning_content`
  — there is no `reasoning_details` streaming rail today (D-3's recommendation adds ONE: a dedicated
  CC chunk before the finish chunk in the done arm :1082-1156, riding `Response.Message.ReasoningDetails`).
- **Responses wire**: encrypted reasoning arrives as an `output` item of `type:"reasoning"` carrying
  `encrypted_content` (and `id`); requires `include:["reasoning.encrypted_content"]` in the request and
  is typically paired with `store:false`.

### Options
1. **Typed additive field(s) on `ReasoningDetailEntry` — RULED (B5).** Add `Data string
   json:"data,omitempty"` to the local mirror; represent encrypted reasoning as a
   `reasoning_details` entry with `type:"reasoning.encrypted"`, `id:"rs_…"`, `data:"<base64>"`.
   Client-facing CC key: **`reasoning_details`** (NOT `reasoning_content` — that is text-only). The
   Phase-1 task ALSO adds `"data"` extraction to `HydrateReasoningDetails` (openai.go:1018-1033) + a
   round-trip pin — without it the replay is dead.
2. `provider_specific_fields` key — extra nesting, no typed precedent, ignored by the single-winner rule.
3. Drop encrypted reasoning entirely (text-only) — loses Responses continuity; the brief explicitly
   asks for passthrough.

### Recommendation
**Option 1 — RULED (B5).** Exact wire shapes:
- **Client-facing assistant message (CC JSON):**
  `{"role":"assistant","content":"…","tool_calls":[…],"reasoning_details":[{"type":"reasoning.encrypted","id":"rs_abc","data":"<base64>"}]}`
  — an additive entry type in the EXISTING `reasoning_details` array; `Data` is the new omitempty field on
  `ReasoningDetailEntry` (local mirror, R3-safe; the typed openai marshaler emits `reasoning_details` on
  the wire — marshal sites `openai.go:124`/`:217`, the earlier ":1272-1276" citation was DEAD — the file
  is 1,133 lines).
- **Outbound Responses input item** (replay): when the client echoes the assistant message, the
  Responses request translator emits a **`reasoning`** input item BEFORE the assistant message /
  tool-call items:
  `{"type":"reasoning","id":"rs_abc","encrypted_content":"<base64>"}` (plus `summary:[]` if the
  upstream requires it). `store:false` is set ALWAYS (privacy — no server-side state; a malicious client
  supplying `store:true`/`previous_response_id` is ignored — S22). `include:
  ["reasoning.encrypted_content"]` is set UNCONDITIONALLY (S2 — a replay-only trigger never fires on a
  fresh conversation, so turn 1 would return no `encrypted_content` and continuity breaks from the start;
  Leg-B B3 probes that a non-reasoning upstream ignores rather than 400s it).
- **Replay path:** client echo → `parseOpenAIMessages`/`convertToProviderRequest` hydrates
  `ChatMessage.ReasoningDetails` (each entry's `Type`/`ID`/`Data`) → the ResponsesProvider's request
  translator emits `reasoning` items for `reasoning.encrypted` entries (single-winner: the FIRST
  encrypted entry wins if several; matching the single-winner spirit) and **drops `reasoning_content`
  text** (Responses has no plain-text reasoning input channel — only `summary`).
- **Consistency with the single-winner rule (openai.go:189-201):** the parser-side winner rule is about
  response extraction; the encrypted entry lives in `reasoning_details`, so it is governed by the same
  "details win" rule (a `reasoning_content` string is never parsed into encrypted form). On the request
  side there is no winner rule today (`HydrateReasoningDetails` hydrates unconditionally); the
  Responses translator applies its own first-encrypted-wins selection to avoid duplicate reasoning items.
- **MiniMax interaction:** none on the responses lane (gate is MiniMax-only). On a MiniMax model a
  `reasoning.encrypted` entry would be inert (the MiniMax translator emits `reasoning.text` entries and
  ignores unknown types) — document that `api_type=responses` is only meaningful for
  OpenAI-compatible providers (opencode/…), never MiniMax.
- **Store persistence:** `store.Message` carries only `Thinking` (memory.go:97-104) — recommend
  **client-owned pass-through, NOT persisted** in v1 (mirrors today's reasoning continuity: the proxy
  never re-injects reasoning into a fresh upstream request; the client owns it). The request log keeps
  the text `thinking`; the encrypted blob is not stored. Document this in the plan.
- **thinkingSink invariant preserved:** the encrypted blob is captured from `response.output_item.done`
  (`type:"reasoning"`) into the typed `ReasoningDetails` entry on the assembled response — it is NEVER
  emitted as a `thinking` StreamEvent (opaque bytes on the text channel would corrupt
  `delta.reasoning_content`). On the streaming wire it surfaces ONLY as the dedicated
  `delta.reasoning_details` chunk described below, never as reasoning_content text.
- **Streaming encrypted continuity (REQUIRED — brief §3, binding):** `store:false` means a STREAMING
  multi-turn tool loop cannot keep reasoning continuity without the encrypted blob, so non-stream-only
  would fail backend AC 3 for streaming clients — it is NOT an acceptable v1 limitation. The mechanism
  is small because the `done` StreamEvent already carries `Response *ChatCompletionResponse`
  (interface.go:157):
  1. The ResponsesProvider captures the encrypted entry from `response.output_item.done`
     (`item.type=="reasoning"`, `encrypted_content`, `id`) into
     `Response.Choices[0].Message.ReasoningDetails` — entry `type:"reasoning.encrypted"`, `id`,
     `data` (the `Data` field from Option 1).
  2. `handleInternalStream`'s done arm (race_executor.go:1082-1156) gains **lane-guarded executor touch
     #1 of FOUR** (Issue 3 — the executor-touch budget on the responses lane is FOUR, each with a CC-lane
     byte-identity twin test; the earlier "exactly ONE" and then "TWO" claims are both superseded):
     emit a
     **dedicated CC chunk immediately BEFORE the finish chunk — RULED
     (Leader 2026-12-09)** (chosen over folding into the finish chunk's `delta` — the finish chunk's
     `delta` is `{}` today; folding details there would couple two concerns and perturb that chunk's
     shape for every path, whereas the dedicated rail keeps the finish chunk byte-identical to today's and
     matches the non-stream shape).
     - **Nil-guard (B6):** the guard is `event.Response != nil && len(event.Response.Choices) > 0 &&
       event.Response.Choices[0].Message != nil && len(...Message.ReasoningDetails) > 0` — the degenerate
       usage-only done (`openai.go:495-509`) has NIL `Choices` and flows through this shared arm for ALL
       providers, so an unguarded `Choices[0]` read panics production streams.
     - **Emission method (B7):** emit via `buf.AddContent` (NOT `buf.Add`) — an encrypted-reasoning-only
       stream must pass the coordinator's `HasModelContent` winner gate (`race_coordinator.go:1333`;
       `usableModelOutput`/`responseHasUsableContent` already count `reasoningDetails`,
       race_executor.go:806-817).
     - **Insertion point:** after `toolCallBuffer.Flush()` (race_executor.go:1084-1098) and BEFORE the
       final-chunk `buf.Add` (:1115-1128).
     Exact client-facing chunk JSON:
     ```json
     data: {"id":"chatcmpl-<id>","object":"chat.completion.chunk","created":<unix>,"model":"<model>","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.encrypted","id":"rs_abc","data":"<base64>"}]},"finish_reason":null}]}
     ```
     followed by the unchanged finish chunk (`delta:{}` + `finish_reason` + optional `usage`,
     :1115-1145), then `data: [DONE]\n\n`.
  2b. **Lane-guarded executor touch #2 of FOUR (T1.18c) — initial-role emission from the thinking +
      tool_call arms.** Today the role chunk fires ONLY in the content arm: `firstChunk` is declared at
      `race_executor.go:884`, consumed at `:930-947`, and flipped `false` only at `:976` — the tool arm
      (:993-1010) and thinking arm (:1054-1080) emit deltas with NO `role` key, and `openai.go:563-564`
      drops empty content deltas (so a leading empty-content delta never fires the content arm either).
      `StreamEvent` has NO role carrier (interface.go:150-158). A responses stream that is REASONING-FIRST
      or TOOL-FIRST would therefore reach the client with no `delta.role` — violating brief §3 ("on
      `response.created` or the first content/tool/reasoning delta, emit
      `choices[0].delta={"role":"assistant"}`"). Fix: in the thinking + tool_call arms, when the responses
      lane is active and this is the stream's first emitted delta, prepend the initial-role emission
      (`delta={"role":"assistant"}`) — **LANE-GUARDED so non-responses lanes stay byte-identical.**
      Goldens: reasoning-first stream, tool-first stream, and a non-vacuity RED arm (remove the
      role emission → RED).
  3. **D2 pin stays satisfied:** interface_test.go:159 ("StreamEvent carries no details") holds because
     the details ride inside `Response.Message`, NOT a new `StreamEvent` field — no interface change.
  4. **Relay unchanged:** `streamResult` (handler.go:1619+) is protocol-opaque — it writes buffered
     chunks verbatim (per-event group `sseMasker` touches only `model`); NO relay change.
  5. **Not persisted:** `extractStreamChunkContent` (handler_helpers.go:500-543) ignores
     `delta.reasoning_details`, so the request log does not store the blob — consistent with
     "client-owned, not persisted".
  6. **Replay:** the client assembles `delta.reasoning_details` into its assistant message and echoes it
     back → `HydrateReasoningDetails` (openai.go:997-1033, WITH the new `data` extraction from B5) → the
     Responses request translator emits the `reasoning` input item (see the replay bullet above). On
     non-responses lanes, strip `reasoning.encrypted` entries from `ChatMessage.ReasoningDetails`
     post-hydration (S3) so the blob never re-marshals into outbound CC bodies to MiniMax/other upstreams.
     **W6 carve-out — the strip is an explicit, TESTED behaviour, not an accident:** pinned by
     `TestNonResponsesLane_StripsEncryptedReasoningDetails` plus a ONE-ENTRY encrypted fixture inside the
     primary byte-identical pin (so the exact CC bytes of a chat-completions request carrying an encrypted
     detail are proven unchanged by the strip).
  7. **Unit pin (B13):** a golden SSE test for the dedicated reasoning_details chunk — MASK the volatile
     `id`/`created` fields (normalize or compare a masked structure; the done-arm final chunk embeds
     `chatcmpl-<UnixNano>` + `time.Now()`, race_executor.go:1114-1121) or the pin flakes on first run —
     plus the existing `real_streaming_golden_test.go` harness re-run to prove no drift on the
     non-responses path.
  8. **Non-stream assembly (S5):** the ResponsesProvider builds `Choices[0].Message` ITSELF and must NOT
     call `populateReasoningFromDetails` (openai.go:919-961 — it NILS `ReasoningDetails` at :960, dropping
     the blob). Build `reasoning_content` from summary text and keep the encrypted entry in
     `ReasoningDetails`.

### Consequences & risks
- Additive `Data` field + new entry type; nil/empty ⇒ byte-identical CC for every existing client
  (omitempty). The dedicated pre-finish chunk only appears when encrypted details exist (responses lane).
- Streaming encrypted continuity is delivered via the additive `delta.reasoning_details` emission — no
  relay change, no new `StreamEvent` field (D2 pin intact).
- **Executor touch count (Issue 3 — final):** **FOUR lane-guarded touches** on the responses lane — all
  **STREAM-RENDERER-SCOPED (FR-TOUCH-1): every touch lives inside `handleInternalStream`**
  (race_executor.go:863-1196), each
  with a CC-lane byte-identity twin test: (1) the done-arm `delta.reasoning_details` chunk (above);
  (2) the initial-role emission in the thinking + tool_call arms (T1.18c, 2b above); (3) the terminal
  usage-details carrier — the hand-built `map[string]int` at `race_executor.go:1133-1137` must carry the
  nested breakdowns on the responses lane (D-6); (4) in-stream error typing — the error arm must preserve
  the typed `*ProviderError` (D-9). Non-responses lanes stay byte-identical (all four are lane-guarded;
  regression scope = the four twin tests + the primary byte-identical pin). No relay/buffer/coordinator
  change.
- If the upstream insists on `summary` on the reasoning item, the translator must include it
  (verified at the dev leg).

### What would change the recommendation
Nothing in this commission — the dedicated-chunk placement is **ruled (Leader 2026-12-09)**. The only
rejected variant is folding `reasoning_details` into the finish chunk's `delta` (zero architectural
difference — a one-line placement alternative — but rejected to keep the finish chunk byte-identical). If
streaming `reasoning_details` later proves to need per-delta emission (not just the final capture), the
provider would emit them from `output_item.done` mid-stream — still inside `handleInternalStream`'s
existing chunk-render loop, still no relay change.

---

## D-4. Forcing the secondary path — MOCK and REAL

### Question
How is the secondary path forced in mocks and in the real dev leg, and what exactly does each layer
prove?

### Evidence (worktree-verified)
- **The hedge trigger** (race_coordinator.go): Case 2 fires iff
  `!shouldSpawn && !spawnedCredFailover && c.cfg.RaceParallelOnIdle && len(c.requests) == 1` (`:935`);
  then, if the main request is `statusRunning` with no first byte for `> c.cfg.IdleTimeout` (`:942`), or
  `statusStreaming` and `IsIdle(c.cfg.IdleTimeout)` (`:950`), it sets `shouldSpawn`, and on
  `triggerIdleTimeout` spawns **BOTH** `modelTypeSecond` and (if `len(c.models) > 1`) `modelTypeFallback`
  (`:969-974`).
- **The knobs**: `race_parallel_on_idle` (default **true**, config.go:301; env `RACE_PARALLEL_ON_IDLE`
  at :646) and `idle_timeout` (default **60s**, config.go:266; env `IDLE_TIMEOUT` at :617-622; min 1s
  at :359-360). Both ride the **ConfigSnapshot**, which is rebuilt per request from `ConfigMgr.Get()`
  (`handler.go:129-131` `Clone()` → `c.ConfigMgr.Get()`; `Clone` called per request at `handler.go:423`).
  Therefore both are **HOT — `PUT /fe/api/config` applies without a restart** (the HOT-knob contract
  documented at config.go:114/131/181/229; the coordinator's `c.cfg` is the per-request snapshot,
  passed at `handler.go:1182`).
- **The flag**: `SetUseSecondaryUpstream(true)` only at spawn (`race_coordinator.go:514-517`); read at
  `race_executor.go:515`; the branch swaps `internalModel` (`:545`) and publishes
  `race_secondary_model_used` (`:549-561`).
- **The construction seam**: `newProviderClient(provider, apiKey, baseURL)` (:613-617; package var
  `= providers.NewProvider` :45, test-stubbable).

### Options
1. **Env-gated Go integration test executing the secondary branch directly** — build a request with
   `useSecondaryUpstream=true` (or drive a 1-model coordinator through a stubbed `newProviderClient`
   that returns a real httptest-backed Responses provider) and call `executeInternalRequest`. For the
   REAL leg, the same harness reads model+credential from the isolated dev store in-process.
2. **Coordinator-level test via the `newProviderClientWithAPIType` seam** — set
   `RaceParallelOnIdle=true`, `IdleTimeout=1s` in the test ConfigSnapshot (test precedent:
   `race_coordinator_test.go:25`), stub a provider that sleeps > idle, assert `modelTypeSecond` spawn +
   `UseSecondaryUpstream` + `race_secondary_model_used`.
3. **Dev-instance end-to-end with the idle knob lowered** so the hedge fires against the real upstream.

### Recommendation (layered — each layer proves a different thing)
- **Layer 1 — provider unit + executor seam (CI, deterministic).** httptest Responses server (canned
  JSON + SSE) → `ResponsesProvider` unit tests (non-stream, stream-to-`[DONE]`, tool-call round-trip,
  error mapping). Then an executor test at `newProviderClientWithAPIType` proving
  `executeInternalRequest` with `useSecondaryUpstream=true` reads the secondary model + api_type and
  posts `/responses`. **Proves:** translation fidelity + the secondary branch wiring. **Cannot prove:**
  real upstream acceptance, or the idle hedge firing.
- **Layer 2 — coordinator hedge (CI, mocked).** `RaceParallelOnIdle=true` + `IdleTimeout=1s` +
  stub slow provider → assert `modelTypeSecond` spawns, flag set, event published. **Proves:** the idle
  hedge → secondary spawn chain. **Cannot prove:** translation (stubbed) or real upstream.
- **Layer 3 — REAL dev leg (ADDENDUM 2, bounded).** Preferred real-leg trigger = **Option 1 against
  the real dev store** (an env-gated integration test / `go run` harness that sets
  `useSecondaryUpstream=true` and executes `executeInternalRequest`), because the real upstream is
  FAST and a 60s (or even 3s) idle wait races a swift main attempt — the main would usually WIN, and
  the secondary would never run. A deterministic real run therefore drives the secondary branch
  directly; the *production* hedge is proven by Layer 2. If the team still wants the coordinator hedge
  live, lower `idle_timeout` to 2-3s via env/PUT and accept flakiness + two concurrent calls per
  request.

**LIVE-ROW RULE (W4): Leg B READS THE LIVE PRIMARY ROW — the literals below are the EXPECTED shape, not
assumptions.** The 2026-12-02 project note records `coding-free2` **DISABLED on primary** with
`internal_model` **`hy4-flash-free`**; ADDENDUM 2 names provider `opencode` / upstream model
`subq-savant-1.4-free`. Therefore step 0 of the real leg is: READ the live `coding-free2` row (actual
provider / upstream model / credential / enabled state) through the proxy's own store surface, then:
- set `enabled=true` on the **DEV copy ONLY** (never on primary);
- confirm free tier (no paid-spend concern) from the live row;
- **report any discrepancy against ADDENDUM 2 plainly** — the upstream model the dev copy points at may be
  **`hy4-flash-free`, not `subq-savant-1.4-free`** (or the provider may differ). The dev copy uses the
  LIVE row's actual values for `internal_model`/`secondary_upstream_model`; `subq-savant-1.4-free` below
  reads "the live row's upstream model name".

**Exact real-leg flow (dev model `coding-free2-responses-test`: credential = copied opencode
credential, `internal_model`/`secondary_upstream_model` = the LIVE row's upstream model name — expected
`subq-savant-1.4-free` per ADDENDUM 2, possibly `hy4-flash-free` per the 12-02 note, `api_type` =
`responses` (RULED name — D-5)):**
1. `executeInternalRequest` enters, `useSecondary=true` (:515).
2. Secondary branch (:536-563): `directGetModel` (:540) fetches the row; guard requires BOTH
   `SecondaryUpstreamModel != ""` AND `InternalModel != ""` (:541) — both set (from the LIVE row's values).
3. `ResolveInternalConfigWithAffinity(req.modelID, req.conversationKey)` (:543) — the SAME primary-pool
   resolution (credential inherited, base URL inherited).
4. `internalModel = modelConfig.SecondaryUpstreamModel` (:545) — the live row's upstream model name.
5. Read `modelConfig.APIType` ("responses") at the seam; `:606-611` finalizes provider/
   apiKey/baseURL/internalModel; `newProviderClientWithAPIType(..., "responses")` (:614) builds the
   ResponsesProvider; the request translator POSTs `{baseURL}/responses`.
- **What races in the real dev model (if the coordinator hedge is used):** the main attempt (chat wire,
  `internal_model=subq-savant-1.4-free`, SAME credential/base URL) runs concurrently with the secondary
  (responses wire, same model). That is **two concurrent calls to one free-tier account per request** —
  rate-limit/quota interaction is likely; bound to one request, expect a 429. The Layer-1 harness
  (secondary-only) avoids this entirely.
- **Observables proving the responses attempt was ACCEPTED by the upstream:**
  - attempt log `[SECONDARY] Using secondary upstream model … for model …` (`:546-547`);
  - `race_secondary_model_used` event (`:549-561`);
  - `[DEBUG] Race attempt N calling internal provider: opencode (model=subq-savant-1.4-free, baseURL=…)`
    (`:628`);
  - request-log entry status `success` with HTTP 200;
  - ACCEPTED = the POST `/responses` returns 200 + a stream that reaches `response.completed` (or a
    `data: [DONE]`-equivalent terminal). A 404/405 = the upstream does not serve `/responses` (parity leg).

### Consequences & risks
- The real leg proves the wire path end-to-end; the production trigger (idle hedge) is proven only by
  mocks — state this plainly in the RESULTS doc (ADDENDUM 2 rules 4 and 7).
- Two concurrent calls if the hedge is used live — rate-limit caveat.

### What would change the recommendation
If the real leg must exercise the coordinator hedge (not the direct executor), Layer 3
uses Option 3 (idle knob), accepting flakiness and the 2-call interaction; the mocked Layer 2 still
carries the deterministic hedge proof.

---

## D-5. Schema placement + migration shape

### Question
Where does the flag live (column vs JSON), what is it named, and what is the migration shape?

### Evidence
- The secondary binding is the single column `models.secondary_upstream_model` (021,
  `sqlite/021_…up.sql:1`, `postgres/…:1`; Go `config.go:388-389`). An `api_type` attaches as a sibling
  TEXT column (research-backend §1/§8a).
- **Migration house styles**: `TEXT NOT NULL DEFAULT ''` (021/027) vs nullable TEXT + `coalesce`
  (031; `sqlite/031_…up.sql:6-15,39-40`, `postgres/031_…:6-11`). Both satisfy A2 (absent/null/empty ⇒
  default chat_completions; no rewrite on read; additive).
- **Latest migration = 035** (both dialects, `migrate.go:108`). Next = **036**. Registry append is
  MANDATORY — the slice `migrations` at `migrate.go:24-109` is NOT a directory scanner; seven comments
  document the trap (`:53-89`, `:96-102`). File pair in BOTH dialect dirs; down files exist from 022
  onward (`031` precedent: down is a MANUAL artifact, not auto-run).
- **DTO silent-drop**: `server.go` decodes with plain `json.NewDecoder` (POST :1071-1077, PUT :1614-1621)
  — no `DisallowUnknownFields`. An `api_type` absent from the `Model` DTO (`server.go:47-80`) is
  silently dropped (the struct doc :40-46 even documents this).
- **21→22 lock-step — the authoritative site enumeration (B9 + Approver round-4 Issue 2; reconciled to
  the phases worker's verified table in `phase1-plan.md` §B `:57-67`).** Counting method (stated):
  `grep -n "FROM models\|INTO models\|UPDATE models SET"` over non-test files → 22 grep-visible starts;
  − 6 exclusions (2 DELETE literals, 2 group-claim 2-column SELECTs, the 2 `modelSelectQuery` composer
  strings) = **16 grep-visible**; **+ 2 strict-read consts** (`modelSelectColumnsPG/SQLite` — pure
  column-list strings with no `FROM models`/`INTO models`/`UPDATE models SET` text, so INVISIBLE to that
  grep) = **18 distinct SQL string literals**. `TestStore_ColumnSiteCount` is an **AST walk** pinning
  **count == 18**, every literal contains `api_type`, and literal **#15** (the PG INSERT,
  `querybuilder.go:94`) contains `api_type = EXCLUDED.api_type`. Breakdown: **14 SELECT** (8 querybuilder
  + 4 store inline + 2 strict-read consts) **+ 4 write** (INSERT PG, INSERT SQLite, UPDATE PG, UPDATE
  SQLite). The `EXCLUDED` set-list is **EMBEDDED inside write literal #15** — an edit WITHIN that literal,
  **not a separate site**. The Approver's **17** mis-split the write side (4 write literals, not 2) and
  double-counted `EXCLUDED`:
  - **14 SELECT column-list literals** (each gains `coalesce(api_type, '')`; dialect arms are separate
    literals): `querybuilder.go` `GetModelByID` `:194-212`, `GetModelByName` `:218-236`, `GetAllModels`
    `:242-260`, `GetEnabledModels` `:266-284` (PG+SQLite arms = 8 literals); `store.go` `getModelRowByID`
    (SQLite `:1115-1121` + PG `:1124-1130`) and `GetModelByName` (SQLite `:1199-1205` + PG `:1208-1214`) —
    **one site per function, both arm spans listed inside the row (the earlier draft's "+ :1124-1130" /
    "+ :1208-1214" phrasing double-counted the arms as extra sites — eliminated)** (4 literals); the
    shared strict-read consts `modelSelectColumnsPG` `store.go:1346-1351` / `modelSelectColumnsSQLite`
    `:1353-1358` (2 literals — these feed the cache decorator's strict fill; omit them and every
    model-dependent request 503s).
  - **4 write literals (#15-#18):** INSERT PG `querybuilder.go:94-119` — literal **#15**, which EMBEDS the
    `ON CONFLICT DO UPDATE SET` `EXCLUDED` set-list `:102-118` as an edit WITHIN the literal
    (`api_type = EXCLUDED.api_type` joins the per-column set list); INSERT SQLite `:121-125` (INSERT OR
    REPLACE carries the column via the full-row replace); UPDATE PG `:136-158`
    (`secondary_upstream_model = $16` at `:152`); UPDATE SQLite `:160-180` (`= ?` at `:175`).
  - **6 scan lists × 21 `&dbModel.*` targets** (starts re-verified round 4: `:1007/:1134/:1218/:1416/
    :1499/:1549`): `scanModelsContext` `:1007-1029`, `getModelRowByID` `:1134-1155`, `GetModelByName`
    `:1218-1239`, `getModelStrict` `:1416-1437`, `GetTruncateParams` `:1499-1520`, `GetFallbackChain`
    `:1549-1570`.
  - **3 dummy scans × 21 `&dummy`:** `store.go:1636`, `:1784`, `:1862`; **2 bind lists** `:1656-1678`
    (20 args) / `:1803-1824` (19 + id); **1 struct** `dbModelRow` starts `store.go:523` (`:523-556`);
    **4 mapping sites** `:1034`, `:1161`, `:1245`, `:1374`.
  - **The outage path:** `modelSelectColumns*` → `modelSelectQuery` → `GetModelStrict`/`GetModelByNameStrict`
    (`:1455/:1461`) → the cache decorator's single-row fill (`modelscache/models.go:520/:559/:910`).
    Scan-at-22 with SELECT-at-21 = `sql: expected 21 destination arguments in Scan, not 22` →
    `markUnhealthy()` → **503 `config_store_unavailable` on every model-dependent request**. The 22-col
    matrix test MUST run through `GetModelStrict`/`GetModelByNameStrict` (the only path that catches the
    consts omission). No `SELECT *` exists in `pkg/store/database`; `modelscache/copy.go:62` is `cp := *m`
    (field propagates).
  - **Stale citations corrected:** the earlier draft cited scans at `:1152/:1236/:1517/:1567` — the actual
    scan starts are above (B9, re-verified round 4).
- **Validation pattern**: the secondary gate already requires `internal=true` (`config.go:1129-1134`,
  store mirror `store.go:2089-2094`, POST `server.go:1259-1267`, PUT `:1817-1825`) and is rejected on
  image-gen/decision/group (`config.go:260-261/:309-310`, `group.go:78-79`, POST `server.go:1131-1134`).
- **FE**: the literal brief says persisted `api_type`; the FE control binds to an `api_type` form
  control and the FE `Model` type is flat (`types.ts:140-189`, secondary at :170). The kind precedent
  (`types.ts:155`, absent ⇒ `'chat'`) is the additivity template.

### Options
1. **Literal `api_type`** for both column and JSON/DTO key — **RULED (Leader 2026-12-09)**. Consistent with
   the phased plan and ADDENDUM 1 A1/A3, which literally name a persisted `api_type` and an `api_type`
   form control; the FE `Model` type is flat so no form-control↔model-field mapping is forced.
2. **`secondary_upstream_api_type`** — **REJECTED by ruling — do not rename.** (It would mirror the
   sibling `secondary_upstream_model` and keep the `api_type` key free for a future Primary placement, but
   the ruling holds that secondary-only suffices so the collision concern is moot; a future primary flag
   gets its own name then. A differing JSON key would also force an FE mapping between the `api_type`
   control and the model field — an extra drift point.)
3. JSON blob on the model row (no precedent; the schema is flat-TEXT; over-engineering).

### Recommendation
**Option 1 — literal `api_type TEXT NOT NULL DEFAULT ''`** (column AND JSON/DTO key) — **RULED (Leader
2026-12-09)**, with:
- Values: `""` | `"chat_completions"` | `"responses"` (`""` ⇒ `chat_completions`, A2).
- Consistent with the phased plan (`plan-overview.md` / `phase1-plan.md`, which plan against `api_type`)
  and the brief's literal wording; the FE radio group binds directly to an `api_type` form control with
  no mapping layer.
- Migration **036** in BOTH dialects — **PG idempotent (B10):** `ALTER TABLE models ADD COLUMN IF NOT
  EXISTS api_type TEXT NOT NULL DEFAULT '';` — **precedent VERIFIED (round 4, re-checked): `003`
  (`003_add_internal_fields.up.sql:2-7`, `models`) and `005` (`005_add_credentials.up.sql:10`) are the
  on-models precedents; `002` (`configs`), `006` (`configs`), `020`/`022`/`023`/`034` (`auth_tokens`)
  also use the form; `007_add_tool_repair.up.sql:3` LACKS it (plain `ADD COLUMN`) and is NOT a
  precedent** — because DDL and
  `recordMigration` are separate NON-transactional `ExecContext` calls (`migrate.go:144`, then `:167`) —
  a kill in that window leaves the column present but 036 unrecorded, so the next boot re-runs and dies
  on `duplicate column name`. SQLite has no `IF NOT EXISTS` for `ADD COLUMN` — keep the 021 plain form and
  note the residual window as DEV-ONLY. Down file = `ALTER TABLE models DROP COLUMN api_type;` plus the
  operator note `DELETE FROM schema_migrations WHERE version='036'` between down/up (S10 — without it a
  hand-run down leaves the row and the next boot silently skips the re-add).
- Registry: append `{"036", "036_add_api_type.up"}` to `migrate.go`.
- Plumbing: `dbModelRow` field; all 14 SELECT literals (+`coalesce(api_type,'')`), 6 scans, 3 dummy scans
  21→22, 2 bind lists, 1 struct, 4 mappings, INSERT/UPDATE — the full B9 list above.
- Admin: add `APIType string` (JSON `api_type,omitempty`) to the `Model` DTO (`server.go:47-80`), POST
  mapping (`:1511-1531`), PUT mapping (`:2037`), copy (`:2303`), `modelConfigToDTO` (`:2285-2307`); FE
  `types.ts` sibling to :170 + `ModelForm` state/hydration/payload + `ModelsTab.handleSaveModel` data
  type (both payload types must enumerate it or tsc breaks — research-frontend §Gotcha 1).
- Validation — **TWO SURFACES, EXPLICITLY DISTINCT (Issue 1, Leader ruling — the earlier draft pinned
  unknown values two mutually exclusive ways):**
  - **WRITE (POST/PUT) — strict:** absent/null/empty ⇒ ACCEPTED (normalized `chat_completions`); any
    OTHER unknown value ⇒ **400 reject** (`{error: …}`, house style) — the FE emits only the two tokens,
    so a 400 is the honest contract for hand-built payloads. Enforced in `models.Validate`
    (§:1129-1134 neighbourhood) + `ValidateKindRules` kind rejections (inherits image-gen/decision/group
    gates) + store mirror (`store.go:2089-2094`) + server POST/PUT gates (:1259-1267/:1817-1825 twins).
    **Test: `TestAPITypeValidation_UnknownRejected`** (asserts the 400 on the write path).
  - **READ/SERVE — defensive:** absent/null/empty ⇒ `chat_completions` (NO rewrite on read — the stored
    value flows through untouched); an unknown PERSISTED value (legacy/hand-inserted row) ⇒
  **`chat_completions` + server-log WARN** — never crash a read, never serve a garbage protocol. This is
    the `NormalizeAPIType` helper's ONLY surface (B-1): it applies on the **EXECUTOR read path**
    (`directGetModel` → the secondary branch, race_executor.go:536-563) — the **admin GET stays RAW by
    design** (returns the stored value verbatim; it does NOT normalize — AC-VAL-1 read-side surface is
    the serve path, not the admin API). **Test:
    `TestNormalizeAPIType_UnknownValueToChatCompletionsWithWarn`** (asserts the normalized value + the
    WARN on the read path). Both tests live; each pinned to ITS surface — the write test does not assert
    read behaviour and vice versa.
  - The known-incompatible-provider WARN (minimax/9router/anthropic/gemini/typesafe + `responses`) is
    **SERVER-LOG-ONLY** — no FE surface, no rejection. Add `api_type` to the
  `kind_rules_parity_test.go` `marshalBrokenModel` payload builder (`:148-165`) or every parity case
    silently omits it (S11). The factory refusal in D-2's S1 is the narrow runtime
    backstop. **TRACKED OPEN ITEM (not this commission; owner: the delivery report):**
  `handleValidateModel` (`server.go:2309-2374`) never calls `ValidateKindRules`, so the FE validate
    button reports `responses`-without-secondary as valid — pre-existing gap, now tracked rather than
    fixed here.
- Rollback: additive column ⇒ **image-only rollback**; down file is a manual operator artifact.
- **Alternative (Option 2) — REJECTED by ruling — do not rename.** `secondary_upstream_api_type` would be
  a single-token rename across the FIVE coupling points (migration column, `ModelConfig` json tag, DTO
  json tag, `types.ts`, both FE payload types); the Leader ruled the literal `api_type` stands. Recorded
  here only as the rejected alternative.

### Consequences & risks
- **Lock-step or outage:** the 18 SQL literals (14 SELECT + 4 write) + 6 scans + 3 dummy scans + binds must move together;
  omitting a SELECT literal (esp. `modelSelectColumnsPG/SQLite`) while the scan expects 22 columns →
  strict-fill error → `markUnhealthy()` → **503 `config_store_unavailable`** on every model-dependent
  request (B9). The matrix test through the strict reads is the guard.
- The DTO must gain the field FIRST or the FE value is silently dropped (HIGH risk).
- **PUT is a full-row replace, not a merge** (`server.go:2027-2048`): an absent `api_type` yields `""` and
  clears a stored `responses`. Pre-existing contract for every field; the FE's always-send write covers
  the FE — document it for direct API clients.
- The literal `api_type` name consumes the natural key for a future Primary placement; if that lands,
  D-1/A3 uses a differently-named column (e.g. `upstream_api_type`) — document at that time.

### What would change the recommendation
Nothing in this commission — ruled (Leader 2026-12-09).

---

## D-6. Usage detail tokens

### Question
Should `cached_tokens`/`reasoning_tokens` detail breakdowns be mapped, and how, without breaking the
chat_completions byte-compat?

### Evidence
- `providers.Usage` = 3 ints (`interface.go:143-147`); `store.Usage` = 3 ints (`memory.go:107-111`);
  `TokenUsage` = 3 ints (race_request.go:34-38 via `SetUsage` :334-347).
- Consumers of `Usage` (must stay byte-compatible):
  - final-chunk injection `race_executor.go:1130-1145` (reads only the 3 ints; writes CC-keyed
    `prompt_tokens/completion_tokens/total_tokens`);
  - non-stream map re-extraction `handler.go:2162-2177` (reads only the 3 CC keys);
  - `store.Usage` persistence (memory.go:107-111);
  - async error meter (does NOT consume usage — upstream_error_observability pins);
  - FE display types (`types.ts`).
- Responses reports `input_tokens`/`output_tokens` (+ `input_tokens_details.cached_tokens`,
  `output_tokens_details.reasoning_tokens`, `total_tokens`) (research-prov §8).

### Options
1. **Responses-specific usage carrier with the detail sub-objects** — RULED (R1 as T1.14a, mechanism
   refined by Issue 4): the breakdowns are mapped on a responses-specific decode (dedicated
   `ResponsesUsage` struct or opaque passthrough), NOT by widening the shared `providers.Usage` the CC
   decode hydrates (a shared widening would re-emit CC upstreams' own `*_tokens_details` — the
   `opencodego_test.go:53/:75/:77` fixtures prove such bytes exist on the CC lane today).
2. Drop detail tokens (LOSES the brief §2-mandated breakdown — rejected).
3. Extend `store.Usage` + metering (bigger, persists new columns — out of scope).

### Recommendation
**Option 1 — RULED (R1, Leader 2026-12-09) as T1.14a; mechanism REFINED by the Issue-4 ruling
(responses-ONLY usage decode).** The breakdown mapping is BUILT — mapped-when-present /
byte-identical-when-absent — but the detail fields **must NOT flow through the SHARED CC
decode/re-marshal path** (`openai.go:153-156` decode into `ChatCompletionResponse` →
`race_executor.go:738` `json.Marshal(resp)` → `handler.go:2121-2123` verbatim write). Reason: CC upstreams
ALREADY emit `*_tokens_details` (the verbatim deepseek fixture at `opencodego_test.go:53` carries
`prompt_tokens_details.cached_tokens` + `completion_tokens_details.reasoning_tokens`; chunk-15/16 at
`:75`/`:77` carry them on-stream) — a shared-struct widening would hydrate those into the new fields and
RE-EMIT them on the CC lane, changing bytes for traffic that never opted in. So "nil ⇒ byte-identical"
holds on the CC lane **BY CONSTRUCTION** (the CC decode path never sees the fields), not by omitempty on
a shared struct:
- **Responses-specific decode (Issue 4):** a dedicated responses usage carrier (a `ResponsesUsage` struct
  with the detail sub-objects) OR opaque passthrough of the terminal usage object — **the detail fields
  live on a RESPONSES-SCOPED decode type, NOT the shared `providers.Usage` — so the shared CC
  decode/re-marshal never hydrates them** (the zero-leakage fixture below pins that outcome). The
  ResponsesProvider decodes `input_tokens_details.cached_tokens` / `output_tokens_details.reasoning_tokens`
  into THAT carrier only; the 3 ints stay the source of truth for meter/store/final-chunk
  (`TokenUsage`/`store.Usage` — the additive detail fields are client-facing only, never persisted in v1).
- **CC-lane byte-identity fixture:** reuse the `opencodego_test.go:53`/`:75`/`:77` shapes (which carry
  real `*_tokens_details`) as the CC-lane leakage fixture — assert the served CC bytes are IDENTICAL with
  the widening compiled in (zero leakage through the shared decode/re-marshal).
- **Usage-decode sweep (pkg/decision + pkg/imggen) — DONE, read-only, this round:** `pkg/decision` has its
  OWN independent typed usage (`DecisionResponse.Usage` Input/Output tokens — `converter.go:77-115`,
  consumed at `group.go:388-389`/:719-724); it NEVER decodes `providers.ChatCompletionResponse.Usage`.
  `pkg/imggen` has NO usage decode site at all. ⇒ **no other decode site exists; no leakage task
  required** (sweep recorded; re-run if either lane gains a CC-usage decode).
- **Non-stream golden + explicit streaming-carrier decision (R1):** the non-stream golden asserts the
  CC-keyed breakdown fields appear when the responses upstream supplies them and are ABSENT when it does
  not. **STREAMING CARRIER — Issue 3 (touch #3 of FOUR):** the hand-built
  `finalChunk["usage"] = map[string]int{...}` at `race_executor.go:1133-1137` can hold ONLY the 3 flat
  ints — on the responses lane it must widen to carry the NESTED breakdown objects
  (`prompt_tokens_details`/`completion_tokens_details`) inside the terminal `response.completed` chunk's
  `usage` object. That is **lane-guarded executor touch #3** (CC-lane byte-identity twin: the chat-lane
  final chunk keeps its exact 3-int shape). Absent details ⇒ the usage object carries only the 3 ints ⇒
  byte-identical to today's shape.
- **NOT covered by B4:** this is its OWN widening with its own acceptance. B4's ruling covers
  `ReasoningEffort`/`Metadata` on `ChatCompletionRequest` only.

### Consequences & risks
- The shared `providers.Usage` struct is NOT widened (Issue 4) — CC-lane byte-identity is structural, not
  omitempty-dependent; all existing consumers keep reading the 3 ints.
- Detail tokens are not stored/metered in v1 — document (a follow-up could extend `store.Usage`).

### What would change the recommendation
If metering must account for cached/reasoning tokens, extend `store.Usage` + a migration (out of scope;
re-plan).

---

## D-7. `model` field in translated responses

### Question
Should the translated CC response echo the upstream `response.model` or mask to the client-requested
model, and how does the group `sseMasker` interact?

### Evidence
- OpenAI chat lane non-stream: `patchTopLevelModelField(finalBody, groupMaskTarget(rc))` at
  `handler.go:2141-2146` — masks the top-level `model` to the CLIENT-REQUESTED string ONLY for GROUP
  requests; non-group requests are byte-identical to upstream (the upstream echo survives).
- OpenAI chat lane streaming: `sseMasker := newSSEModelMasker(groupMaskTarget(rc))` at `handler.go:1660`
  — per-complete-event mask, group-only; non-group = unchanged (comment :1651-1660).
- Anthropic lane: `anthropicResp["model"] = originalModel` (`translator/response.go:38`) — ALWAYS masks.
- `ChatCompletionResponse.Model` (interface.go:125-132) is what the provider decodes; the OpenAI provider
  decodes the upstream `model` verbatim.

### Options
1. **Echo `response.model`** (mirror the OpenAI provider's verbatim decode) — group requests still masked
   by the existing masker.
2. Always mask to the client-requested model (Anthropic-lane rule) — breaks the OpenAI-lane convention.
3. Drop the field — no.

### Recommendation
**Option 1 — echo `response.model` into `ChatCompletionResponse.Model`.** The Responses upstream returns
`response.model` (the model it served); setting it verbatim mirrors the OpenAI lane's decode and lets the
existing group `sseMasker`/`patchTopLevelModelField` mask group traffic to the client string exactly as
today. Non-group chat clients see the upstream echo (same semantics as the chat lane). The Anthropic-lane
always-mask rule does NOT apply (different lane).

### Consequences & risks
- The upstream `response.model` may be the upstream internal name (`subq-savant-1.4-free`) rather than the
  client-requested id — acceptable and consistent with the chat lane; groups are masked.
- If clients depend on seeing the requested model string, they rely on the group mask (which is why groups
  exist); document.

### What would change the recommendation
If non-group responses must always show the client-requested model (a stronger contract
than today's chat lane), switch to a client-requested mask — but that diverges from the chat lane and
should be a deliberate, whole-proxy change, not adapter-local.

---

## D-8. Lane scope — Anthropic / decision / imggen vs `api_type`

### Question
Do the Anthropic (/v1/messages), decision, or imggen lanes consume the secondary binding / api_type, and
what happens when a model with `api_type=responses` is requested via those lanes?

### Evidence (worktree-verified — grep `UseSecondaryUpstream|SecondaryUpstreamModel|SetUseSecondaryUpstream`
across `pkg/proxy pkg/decision pkg/imggen pkg/models pkg/store/database`, non-test)
- The ONLY consumers are in the race lane: `race_coordinator.go:516` (set), `race_executor.go:515/:541/:545/:558`
  (read + swap + event), `race_request.go:368-380` (accessors).
- **Zero** matches in `handler_anthropic.go`, `pkg/decision`, `pkg/imggen`.
- The Anthropic lane's internal requests go through `InternalHandler.executeWithResolved`
  (`internal_handler.go:~360-400`), which builds the provider DIRECTLY at `providers.NewProvider`
  (`:378`, verified) — no secondary flag, no api_type, no coordinator. `attemptAnthropicModel`
  (`handler_anthropic.go:959`) is a sequential model loop with no race coordinator / `modelTypeSecond`.
- Decision (`pkg/decision/*`) and imggen build their own upstream HTTP clients / handlers (research-backend §7,
  factory.go:155-162 notes the decision handler builds its own client).

### Options
1. **v1: Anthropic/decision/imggen IGNORE `api_type`** (chat-only); document the behaviour. The Responses
   adapter is reachable ONLY via the race lane's secondary hedge.
2. Extend the Anthropic lane to honour the secondary binding + api_type (bigger: the lane has no secondary
   hedge; would need the same flag plumbing + a coordinator-equivalent).
3. Block `api_type=responses` on models reachable by those lanes (over-restrictive; a model can be both).

### Recommendation
**Option 1.** A model with `api_type=responses` requested via `/v1/messages` (or decision/imggen) is served
`chat_completions` against `internal_model` — `api_type` is ignored on those lanes (it only parameterizes the
SECONDARY binding, which those lanes never consume). Document this explicitly in the plan and the delivery
report. This behaviour STANDS as planned (Leader 2026-12-09: not a framed question, no objection — see
§Rulings).

### Consequences & risks
- Users who set `api_type=responses` and call the model via `/v1/messages` get chat_completions behaviour —
  surfaced in the FE helper text (the control lives in the secondary-upstream section, which is chat-lane).
- Extending the Anthropic lane is a separate commission.

### What would change the recommendation
If Responses support is ever required on the Anthropic (or decision/imggen) lane, expand scope; the
Anthropic lane needs its own secondary-binding plumbing (it has none today).

---

## D-9. Error + advance-block mapping table

### Question
How do Responses HTTP statuses / in-stream events map through `ProviderError` → CC error envelope →
advance-block → async meter?

### Evidence
- `ProviderError{Provider,StatusCode,Message,Retryable,BufferID + RetryAfter/ErrorType/ErrorCode}`
  (interface.go:179-190); OpenAI `handleError` decodes `{error:{message,type,code}}` only
  (openai.go:314-321), retryable = 429/500/502/503/504 (:329-335), Retry-After parsed (:352-354).
- Error envelope writers: `sendErrorUpstream` (handler.go:623-627, v208 passthrough) is the PRE-first-byte
  path. The POST-commit wire shape is written by `streamResult`'s Done-case inline envelope
  (`handler.go:1791-1823`), NOT by `sendSSEErrorUpstream` (handler.go:650-658) — same wire shape
  (`data: {error…}`, then no `[DONE]`), but the upstream type/code passthrough differs (S8: correct the
  record, don't change the path — pre-existing and shared with all providers).
- Advance block: `clientAttributableStatuses = {400,413,415,422}` (cred_failover_class.go:181-186);
  `memberAdvanceBlocked` (cred_failover_class.go:202-210): cancelled ⇒ true; `reasonClassModelNotInPlan`
  ⇒ false (:206-208 carve-out); else status-in-set. 401/403 deliberately absent (rotate+advance);
  429 is limit-class (skip cache).
- Async error meter fingerprint = `sha256(type|code|status)` (excludes message).

### Recommendation — the MAPPING TABLE

| Responses source | ProviderError {StatusCode, Message, Retryable, ErrorType, ErrorCode, RetryAfter} | CC envelope | Advance-block | Async meter |
|---|---|---|---|---|
| Non-stream HTTP 4xx/5xx `{"error":{code,message,type}}` or `{"code","message"}` | StatusCode=status; Message=error.message else RAW body; Retryable=status∈{429,500,502,503,504}; ErrorType/ErrorCode from body; RetryAfter from header | pre-first-byte → `sendErrorUpstream` (status + upstream type/code) | 400/413/415/422 ⇒ BLOCK (except model-not-in-plan 400 ⇒ advance); 401/403 ⇒ advance; 429 ⇒ limit-class (skip cache, advance); 5xx ⇒ advance | feeds `sha256(type\|code\|status)` |
| In-stream `response.failed` (payload `response.error{code,message}` / `response.status`) | same mapping from `response.error` (Message fallback = event JSON) — **StatusCode survives ONLY with touch #4 (typed pass-through; `fmt.Errorf`-without-`%w` at :1184-1190 zeroes it, Issue 5)** | post-commit → `streamResult` Done-case inline `data:{error…}` envelope at handler.go:1791-1823 (200 already sent; error inside stream, NO `[DONE]`) | same as status (WITH touch #4; without it ⇒ status 0 ⇒ neither blocked nor eligible) | same |
| In-stream `error` event (`{type:"error", code, message, param}`) | StatusCode = event-implied (use 502 default unless `code` maps); Message=message; Retryable by class — same touch-#4 dependency | post-commit → `streamResult` Done-case inline envelope (handler.go:1791-1823) | same | same |
| `response.incomplete` (`status:"incomplete"`, `reason:"max_output_tokens"`) | **NOT an error** — map to `finish_reason:"length"` with the content/usage received | normal 200 / finish chunk | — (success semantics) | — |
| `response.completed` | success — usage captured (D-6) | normal | — | — |

- **Pre-first-byte vs post-commit:** before the first client byte, a failure takes the HTTP-status path
  (`sendErrorUpstream`, handler.go:623-627); after content has started, it is surfaced by `streamResult`'s
  Done-case inline `data: {error…}` envelope (`handler.go:1791-1823`) — content-so-far + ONE error event +
  **no `[DONE]`**. (`sendSSEErrorUpstream` handler.go:650-658 is a different writer with the same wire
  shape; the stream lane routes through the Done-case path — S8.)
- **TYPED-ERROR LOSS (Issue 5 — blocking; lane-guarded executor touch #4 of FOUR):** the in-stream error
  arm (`race_executor.go:1184-1190`) wraps with `fmt.Errorf("provider stream error: %s", errMsg)` — **NOT
  `%w`** — so the typed `*ProviderError` (and its StatusCode) is reduced to a string; downstream
  `errors.As` FAILS ⇒ the stored status is **0** ⇒ the failure is **neither advance-blocked nor
  rotation-eligible** (`race_reason.go:179-230` `classifyAttemptFailure`, `:275-299`
  `parseUpstreamReturnedStatus`). Fix on the responses lane: preserve the typed error (`%w` or a typed
  pass-through) so the status survives classification. **Test:
  `TestResponsesLane_InStream400_IsAdvanceBlocked`** — a 400-class in-stream `response.failed` must
  classify advance-BLOCKED (client-attributable), not status-0-unknown.
- The provider returns a `ProviderError` for both paths; `handleInternalStream` surfaces it
  (:1184-1190 — WITH the touch-#4 typing fix) and the coordinator's failure path closes the buffer with
  the error.
- **Retryable set:** `{429,500,502,503,504}` with `Retry-After` parsed (reuse `parseRetryAfter`, openai.go:730-753).
- **Decode caution:** the Responses error decode needs its OWN branch (the CC-only decode at openai.go:314-321
  would miss `response.failed`); the `isModelNotInPlanBody`/vocabulary checks run over `ProviderError.Message`
  (raw body fallback) so message-carried classification keeps working (research-prov §7).

### Consequences & risks
- Mis-mapping `response.incomplete` as an error would break finish-reason semantics — keep it success.
- The model-not-in-plan carve-out is message-based — ensure the raw body reaches `ProviderError.Message`
  for the opencode 400 family (v209 precedent).

### What would change the recommendation
If the Responses upstream surfaces quota in a nested JSON string (the 9router img-gen POK precedent), the
classifier needs the nested-JSON parse — verify at the dev leg and extend `ClassifyQuotaBody` if needed.

---

## D-10. Reasoning delta + tool-call index mapping

### Question
How do Responses stream events map to the internal `StreamEvent`/CC delta shapes?

### Evidence
- CC delta keys the relay/accumulator understand: `delta.content` (handler_helpers.go:518-524),
  `delta.reasoning_content|reasoning|thinking` (:525-543), `delta.tool_calls[].{index,id,type,function}`
  (:546-570).
- `handleInternalStream` renders: content (:925-975), tool_call (:977-1052, provider index preserved
  :984-992), thinking → `delta.reasoning_content` (:1054-1080), done + usage injection (:1082-1156,
  usage :1130-1145), finish_reason validated against {stop,tool_calls,length,content_filter} (:1109-1113).
- Tool-call first-delta rule: id accumulates only when non-empty (openai.go:645-647), name when non-empty
  (:650-652); arguments concatenated via `argumentsBuilders` (:653-665); done assembly sorted by index
  (:424-453).
- `SeenToolCallIDs map[string]int` (normalizers/interface.go:13-16) is the in-tree id→index precedent.
- openai.go stream tolerance: finish-without-`[DONE]` treated complete (:695-703); unknown lines skipped.

### Recommendation — the MAPPING TABLE (◆ = corrected per B8/S6/S7)

| Responses event | Internal output |
|---|---|
| `response.created` / `in_progress` / `queued` | **IGNORE** (known, no output) ◆ |
| `response.content_part.added` / `.done` | **IGNORE** ◆ |
| `response.output_text.delta` | `delta.content` (string delta) |
| `response.output_text.done` | **SUPPRESS** ◆ — carries the FULL text; naive emission doubles client output |
| `response.reasoning_summary_part.added` | **IGNORE** ◆ |
| `response.reasoning_summary_text.delta` **and** `response.reasoning_text.delta` | emit `delta.reasoning_content` (thinking StreamEvent). **Single-winner (S6):** after the FIRST `reasoning_summary_text.delta`, ignore `reasoning_text.delta` for the stream (summary-deltas-wins; golden emits both) |
| `response.reasoning_summary_text.done` / `reasoning_text.done` | **SUPPRESS** ◆ |
| `response.output_item.added` (`type:"message"`) | **IGNORE** (text flows via `output_text.delta`) ◆ |
| `response.output_item.added` (`type:"reasoning"`) | **IGNORE** (the encrypted entry is captured on `output_item.done`, not here) ◆ |
| `response.output_item.added` (`type:"function_call"`, `item_id`, `call_id`, `name`) | assign monotonic positional `index` N on FIRST sight of `item_id` (SeenToolCallIDs precedent); emit `delta.tool_calls:[{index:N, id:call_id, type:"function", function:{name, arguments:""}}]` — **id+name ride the FIRST delta** (openai.go:645-652) |
| `response.function_call_arguments.delta` (`item_id`, `delta`) | `delta.tool_calls:[{index:N, function:{arguments:<verbatim string delta>}}]` (arguments concatenated verbatim, kept a JSON string). Defensive (S9): an unseen `item_id` ⇒ synthesize index + emit |
| `response.function_call_arguments.done` | no-op (args already concatenated; done assembly reads the builder) |
| `response.output_item.done` (`type:"message"`) | **IGNORE** ◆ |
| `response.output_item.done` (`type:"function_call"`) | assembly source for the done-response `Message.ToolCalls` (openai.go:424-453). Defensive (S9): a never-streamed name ⇒ emit a late `{index,id,function:{name}}` delta |
| `response.output_item.done` (`type:"reasoning"`) | capture `encrypted_content`+`id` into `Response.Choices[0].Message.ReasoningDetails` (entry `type:"reasoning.encrypted"`); surfaced to the client as a dedicated `delta.reasoning_details` CC chunk immediately before the finish chunk (D-3), then replayed as a `reasoning` input item on the next turn. **NO summary re-emit.** |
| `response.completed` | `StreamEvent{Type:"done", Response}` carrying usage (input/output/total → 3 ints; breakdowns → D-6 touch #3 carrier). **Finish-reason precedence (FR-S7, the brief's literal order, one sentence): `tool_calls` (any `function_call` in the output) takes precedence over `length` (incomplete due to `max_output_tokens`), which takes precedence over `stop`.** **Return immediately** (terminal latch, S7) ◆ |
| `response.incomplete` (max_output_tokens) | done with `finish_reason` = "length" (semantic success) |
| `response.failed` / `response.error` | `StreamEvent{Type:"error", Error: ProviderError}` (D-9) |
| `response.cancelled` | **error event** ◆ — must NOT map to done/stop |
| unknown `type` | forward-skip + **WARN-once**; a **loud** protocol-mismatch error only if `dataLines > 0 && recognized == 0` ("dispatch on JSON `.type`?" — S7) ◆ |
| `stream_options.include_usage` | Responses has NO such field — usage always rides `response.completed`; the translator always captures it (map to the existing final-chunk injection :1130-1145). Strip `stream_options` from the outbound body (S12); `include_usage` is effectively always-on. |

- **Dispatch-trap failure signature (R5):** a CC struct unmarshals every Responses `data:` frame into a
  zero-value `ChatCompletionResponse` (no `id/object/choices/usage`) → zero events → EOF → "stream ended
  without [DONE]" — indistinguishable from truncation. The loud `recognized == 0` guard (S7) is what makes
  this diagnosable; dispatch on the JSON `.type` field exclusively.
- `response.output_item.added` for `type:"message"` items → ignore (text flows via `output_text.delta`).
- Parallel tool calls: assign indices by first-sight order; out-of-order `output_index` is tolerated
  (first-sight wins). Pin with a parallel-call golden test.

### Consequences & risks
- Argument-string concatenation and index assignment are the highest-fidelity risks (see §Risks 1-2).
- Finish-reason must stay within the validated set (:1109-1113) or the chunk is rejected.

### What would change the recommendation
If the upstream emits `event:` lines (it should not — Responses is pure `data:` framing, research-prov
cross-cutting 6), the parser must key on the JSON `type` field of `data:` payloads, not `event:` names
(the OpenAI lane ignores `event:` upstream, openai.go:525-532).

---

## D-11. REAL-upstream dev leg (ADDENDUM 2)

### Question
What is the exact mechanism for the isolated dev store, the credential copy, the wire-shape check, the
bounding, the tool-support caveat, and separate reporting?

### Evidence (worktree-verified)
- **Store selection**: `DATABASE_URL` decides (connection.go:69-95). Unset ⇒ SQLite at
  `os.UserConfigDir()/llm-supervisor-proxy/config.db` (:92-99, honors `$HOME/.config` under HOME
  quarantine). `sqlite:<path>` prefix ⇒ SQLite at an ARBITRARY path (:80-86). PostgreSQL otherwise (the
  live cluster path). Therefore an isolated dev store = `DATABASE_URL=sqlite:/tmp/<session>/dev.db`
  (explicit) **and** `HOME=$(mktemp -d)` (hermetic; POK `gate-01-hermetic-home-quarantine`).
- **Credentials are ENCRYPTED AT REST**: `crypto.InitEncryption()` (encryption.go:50-52; key from the
  `INTERNAL_ENCRYPTION_KEY` env var — `EnvEncryptionKey`, encryption.go:17 — or the `.encryption_key` key
  file, encryption.go:19, checked AFTER the env var), `crypto.Encrypt/Decrypt` (:99/:131); the store
  decrypts in process (`store.go:2299/:2338/:2394/:2441`). The admin GET MASKS the key (`maskAPIKey`
  server.go:2943/:2960/:3061/:3130).
  So the secret cannot be transferred via the admin GET (masked) — this dictates the copy mechanism.
- **Admin surfaces**: `GET/POST /fe/api/credentials` (server.go:2951), credential detail (:3040);
  `GET/POST /fe/api/models` (server.go:1004-1554), model detail PUT (:1574+). Pod-direct `/fe/api/*`
  bypasses the edge oauth2-proxy, and the in-binary OAuth2 gate is dormant by default (blueprint
  Auth topology) — so a dev instance's own `/fe/api/*` is reachable pod-direct/localhost.

### Recommendation
**Isolated dev store (mechanism):** start the dev proxy with
`DATABASE_URL=sqlite:/tmp/<session>/dev-config.db`, `HOME=$(mktemp -d)`, an explicit `PORT` (never
9797). **The dev proxy needs NO source key** (RF-1): the piped **plaintext** credential is written
through the dev-store surface (`POST /fe/api/credentials` or the store package against the dev DB), which
encrypts with the dev instance's OWN key — or rests plaintext-at-rest on the scratch DB if no dev key is
configured (encryption.go:49-50). NEVER the real `~/.config` DB, NEVER the live `DATABASE_URL`.

**Credential copy (mechanism — RULED R4: the master key NEVER leaves any pod):**
- **PREFERRED PATH — in-pod decryption on the BACKUP (daoduc) pod.** The daoduc pod mirrors the primary's
  data (deliberate 2026-11-17 resync) and is not serving the live ensemble lane. Run the store package
  INSIDE the pod (read-only against the pod's own DATABASE_URL) to decrypt the `coding-free2` credential
  row in-process; the plaintext is piped via a **no-echo stdin hand-off DIRECTLY into the dev-store
  write** (pod → `kubectl exec` pipe → dev-host writer reading stdin that performs the dev INSERT /
  POST /fe/api/credentials) — never a file, never a log, never a transcript. **The in-pod helper is
  STRICTLY READ-ONLY on the daoduc DB: no `InitializeAll`, no `RunMigrations` — booting via
  `InitializeAll` would run migration 036 against the LIVE daoduc DB before the S5a anchor; read-only
  store access/queries only** (phase3-plan.md §B2 states the same). **NO key extraction
  anywhere**: there is NO `kubectl exec … printenv INTERNAL_ENCRYPTION_KEY` step, the master key is never
  read out of any pod, never written to any file, never echoed anywhere.
- **Fallback if the row is missing/differs on backup:** primary is the only source ⇒ **read-only in-pod
  decryption on the PRIMARY pod ONLY if it does not violate the "do not touch the primary" fence**
  (read-only store read, no live-store write, no request-path impact); **otherwise HOLD Leg B and
  escalate to the Emperor for explicit go.**
- **Secret hygiene unchanged:** id/marker references only in anything written down; truncated
  sha256 prefix + length only if observation is unavoidable; the dev copy is labeled
  `coding-free2-responses-test`; never a file, log, or transcript.
- **Credential id REMAP**: the dev model's credentials list references the NEW dev credential id (assigned
  by the dev store on insert), NOT the primary id.
- **PRIMARY with NO key configured:** if the PRIMARY/BACKUP runs WITHOUT any key (env unset and no
  `.encryption_key` file ⇒ plaintext at rest, encryption.go:49-50), the at-rest value IS the plaintext —
  the R4 in-pod path still applies unchanged (the in-pod store read returns the plaintext; pipe it
  without echo straight into the dev-store write; never materialize it in a shell variable, file, log, or
  transcript), and the dev proxy needs no key. Shell-variable materialization of the plaintext (the old
  "(B) re-entry" route) is FORBIDDEN — it is the exact env-capture pattern the house has been burned by
  3×; the R4 stdin pipe replaces it.

**Model copy:** create the dev model `coding-free2-responses-test` on the DEV proxy (POST `/fe/api/models`
or a store insert): `internal=true`, provider/credential = the copied opencode credential,
`internal_model`/`secondary_upstream_model` = the LIVE row's upstream model name (W4 — read the live row
first; expected `subq-savant-1.4-free`, possibly `hy4-flash-free`),
`api_type=responses` (RULED name — D-5). Set `enabled=true` on the DEV copy ONLY. **WRITE ONLY TO DEV** —
the live-store-mutation fence stands (never touch the primary/live model or credential rows).

**Scope: CONFIRMED dev-only by Leader ruling 2026-12-09** — isolated dev store, READ primary / WRITE dev
only, no live smoke on primary, mocked suite carries backend AC #2 if the real model lacks function
calling, separate reporting per ADDENDUM 2 rule 7.

**Owner:** devops/tester on the EXPERT team (per project `team_routing`).

**Wire-shape verification FIRST — reachability before the probe (B12):** the copied ciphertext carries the
API key ONLY — **`BaseURL` is a separate plaintext column and does NOT travel** (secondary resolution
inherits the primary credential's baseURL via `resolveWithCredential`, `store.go:2675-2691` →
`credential_resolution.go:36-39`; 9router credentials are cluster-internal). So: (1) **B1.5 pre-check** —
`GET {baseURL}/models` from the dev host, recorded, BEFORE the `/responses` probe; (2) **third arm** — a
DNS/connect failure = a TRANSPORT problem (fix: in-cluster throwaway pod, or `internal_base_url` override +
public host, then re-probe), **NEVER** parity; only a REACHED host's 404/405 is a valid chat-only verdict;
(3) then issue ONE probe `POST {baseURL}/responses`. Observe `ProviderError.StatusCode` (404/405 ⇒
chat-only) in the attempt log / request log. **ACCEPTED = HTTP 200 + a stream reaching
`response.completed`.** On a valid 404/405: switch to the **parity/baseline leg** — prove
`api_type=chat_completions` is byte-unchanged against the SAME real upstream — and say so PLAINLY in the
report (never report a responses-path pass if `/responses` was never accepted).

**Bounding (harmonized with REAL-7/S15):** ≤4–6 calls total; ONE per-call timeout (hard context deadline,
e.g. ≤60s per call) independent of the 5-min client default; small `max_output_tokens` (e.g. 32-64);
**no retry-storm on 429** (single attempt per call, report the observed rate rather than a clean-looking
pass).

**Tool-support caveat (backend AC #2):** if `subq-savant-1.4-free` lacks function calling, state it
explicitly; backend AC #2 (multi-turn tool calling) is proven by the MOCKED suite; the real leg covers
(a) plain non-streaming completion, (b) streaming to `data: [DONE]`, (c) tool round-trip IF supported. Do
NOT fabricate a tool leg.

**Separate reporting:** a RESULTS doc separating the mocked suite from the real-request test, naming: the
wire path actually exercised, the provider/model used, and what the real run proved that the mocks could
not (ADDENDUM 2 rule 7). Include observed rate/status for any flakiness.

### Consequences & risks
- The credential-hygiene mechanism (ciphertext via the proxy's own store package + shared key) is the
  ONLY safe route given at-rest encryption + masked GET; it must be followed exactly. The
  `INTERNAL_ENCRYPTION_KEY` is a MASTER secret handled with identical hygiene (no echo/log/file/transcript).
- The real leg may land on the parity path (fine — report it honestly).

### What would change the recommendation
If the encryption key differs per host or is not extractable, (B) becomes necessary (with stricter env
discipline) — but prefer (A) and escalate if blocked.

---

## RISKS (top 21)

| # | Risk | Severity | Mitigation | Owning phase |
|---|------|----------|------------|--------------|
| 1 | Tool-call **argument-string concatenation** fidelity (Responses per-`item_id` deltas vs CC positional index) | HIGH | Monotonic index on first sight; concatenate verbatim; golden SSE pins | Backend adapter (D-2/D-10) |
| 2 | **Index collisions** on parallel/out-of-order tool calls | HIGH | First-sight assignment (SeenToolCallIDs precedent); parallel-call golden test | Backend adapter (D-10) |
| 3 | **Encrypted replay ordering** (reasoning item must precede assistant/tool items) | MEDIUM | Emit `reasoning` item BEFORE assistant; golden pin | Backend adapter (D-3) |
| 4 | **Reasoning single-winner** interplay (`reasoning_details` vs `reasoning_content`) | MEDIUM | Encrypted entry type distinct; drop text on responses lane; document | Backend adapter (D-3) |
| 5 | **Race interaction** on the real dev model (2 concurrent calls/request, free-tier 429) | MEDIUM | Layer-1 secondary-only harness for the wire proof; bound to 1 request if hedge used | Dev leg (D-4/D-11) |
| 5b | **Request-side starvation** (`reasoning_effort`/`metadata`/`top_p`/`max_completion_tokens` dropped by `convertToProviderRequest`; `tool_choice` Anthropic-mangled) | HIGH | Gated typed setters when `useResponses` (B4 RULED) + gate `TranslateOpenAIToolChoiceToAnthropic` off on the responses branch (B3) | Backend adapter (D-2) |
| 6 | **DTO silent-drop** (`api_type` dropped by server.go decoder if not in `Model`) | HIGH | Add field to DTO + mappings + copy + FE types + payload types; tsc parity | Admin/FE (D-5) |
| 7 | **Migration registry trap** (036 files inert without `migrate.go` append) | HIGH | Append `{"036", …}`; test schema_migrations records 036 + column exists | Schema (D-5) |
| 8 | **Strict-read 503 outage** (18 SQL literals — 14 SELECT incl. `modelSelectColumnsPG/SQLite` + 4 write — + 6 scans + 3 dummy scans drift) | HIGH | Grow ALL 18 literals+scans in lock-step (`TestStore_ColumnSiteCount` pins count == 18); matrix test THROUGH `GetModelStrict`/`GetModelByNameStrict`; `coalesce(api_type,'')` everywhere (B9/S10) | Schema (D-5) |
| 9 | **FE payload-type drift** (`ModelForm.onSave` + `ModelsTab.handleSaveModel` data type both enumerate fields) | MEDIUM | Add in both; tsc parity gate | FE (D-5) |
| 10 | **Gate determinism** (vitest from `pkg/ui/frontend`; tsc baseline exact parity; double-build determinism) | MEDIUM | Follow `phase2-gate.sh` steps 4/5/7 exactly | Verification |
| 11 | **Held-primary ship risk** (primary rollout may be held by the known Hetzner node outage) | LOW/MED | S5 entry condition (ruled §Rulings): render diff + `kubectl get nodes` (k3s-agent-x8) + rollback anchor; HOLD S5 on pre-flight fail, never force | Deploy/§Rulings |
| 12 | **Credential-hygiene** on the real leg (live credential → transcript) | CRITICAL | R4: master key NEVER leaves any pod — in-pod decryption on the backup (daoduc) pod via the store package, plaintext piped no-echo DIRECTLY into the dev-store write; no plaintext materialization; sha256 prefix + length only if observed | Dev leg (D-11) |
| 13 | **Leg-B false parity** (a DNS/connect failure misread as "upstream lacks /responses") | HIGH | B1.5 baseURL-reachability pre-check before the probe; third arm = transport problem (fix/re-probe), NEVER parity (B12) | Dev leg (D-11) |
| 14 | **D-3 done-arm nil-panic** (degenerate usage-only done has nil `Choices`) | HIGH | Nil-guard `Response/Choices/Message` before reading `ReasoningDetails` (B6) | Backend adapter (D-3) |
| 15 | **PG-unverified at S5** (036 never run against real PostgreSQL; PG-path tests skip — `phase2-gate.sh:39` never sets `TEST_DATABASE_URL`) | HIGH | R3 (phase3 A5 / `AC-SCH-3` / `AC-PG-1`): throwaway-PG smoke (036 up+down + strict-read) REQUIRED before S5; no reachable throwaway PG ⇒ HOLD S5 + escalate | Schema/Ship (D-5/Rollback) |
| 16 | **Master key leaves a pod** (env-extraction routes materialize the master secret off-cluster) | CRITICAL | R4 (phase3 B2 in-pod decryption / REAL-6): key NEVER leaves any pod — in-pod decryption (backup/daoduc preferred; primary read-only only if the fence permits, else HOLD + escalate); no key extraction in ANY form, `printenv` included | Dev leg (D-11) |
| 17 | **Anchor unverified** (S5 gated on an unverified/never-run revision) | HIGH | R5 (phase4 S5a / `AC-SHIP-1` / `FR-ANCHOR-1`): the anchor step (S5a; "S9" RETIRED) BEFORE S5; anchor = verified-running daoduc state; daoduc down/unhealthy or pool degraded ⇒ HOLD + escalate (external human action) | Ship/§Rulings |
| 18 | **Role chunk missing on reasoning/tool-first streams** (firstChunk flips only in the content arm :884/:930-976; tool/thinking arms emit no role) | HIGH | Executor touch **#2 of FOUR** (T1.18c): initial-role emission in the thinking + tool_call arms, lane-guarded; goldens reasoning-first + tool-first + non-vacuity RED | Backend adapter (D-3) |
| 19 | **Live-row drift** (`coding-free2` DISABLED on primary; `internal_model` may be `hy4-flash-free`, not ADDENDUM-2's `subq-savant-1.4-free`) | MEDIUM | W4: Leg B READS THE LIVE ROW first; `enabled=true` on the DEV copy only; discrepancies reported against ADDENDUM 2, never assumed away | Dev leg (D-4/D-11) |
| 20 | **Typed in-stream error lost** (`fmt.Errorf` without `%w` at `race_executor.go:1184-1190` ⇒ `errors.As` fails ⇒ status 0 ⇒ neither advance-blocked nor rotation-eligible) | HIGH | Issue 5 = executor touch **#4 of FOUR**: preserve the typed `*ProviderError` (`%w` or typed pass-through) on the responses lane; `TestResponsesLane_InStream400_IsAdvanceBlocked` (`race_reason.go:179-230/:275-299`) | Backend adapter (D-9) |
| 21 | **CC-lane usage leakage** (a shared-`providers.Usage` widening would re-emit CC upstreams' own `*_tokens_details` — the `opencodego_test.go:53/:75/:77` fixtures carry them today) | HIGH | Issue 4: responses-ONLY usage decode (dedicated carrier / opaque passthrough); shared CC decode/re-marshal (`openai.go:153-156` → `race_executor.go:738` → `handler.go:2121-2123`) untouched; CC-lane byte-identity fixture on those shapes; sweep DONE — pkg/decision has its own typed usage (converter.go:77-115), pkg/imggen has none | Backend adapter (D-6) |

Regression scope for the FOUR lane-guarded touches (Issue 3): each touch ships a CC-lane byte-identity
twin test; the four twins + the primary byte-identical pin are the regression boundary.

Bonus (LOW): MiniMax gate interaction — `api_type=responses` only meaningful for OpenAI-compatible
providers; factory refusal `minimax+responses` + skip the executor gate on `useResponses` + WARN at
POST/PUT (S1); document, never attach responses to MiniMax.

---

## Rollback / compatibility posture

- **PG SMOKE REQUIRED BEFORE S5 (R3 — RULED):** a throwaway PostgreSQL — a docker container, or a
  throwaway DB on the local dev postgres (**NEVER `ensemble_dev`, NEVER any live DB**) — MUST run
  `RunMigrations` 036 **up AND down** + a strict-read smoke (22-col SELECT/scan matrix through
  `GetModelStrict`/`GetModelByNameStrict`) BEFORE the daoduc deploy. If no throwaway PG is reachable ⇒
  **HOLD S5 and escalate**; "PG-unverified at S5" is NOT an accepted residual risk under `Recreate`.
  (Note: `phase2-gate.sh:39` unsets `DATABASE_URL` and never sets `TEST_DATABASE_URL`, so PG-path tests
  SKIP today — the smoke is the only PG verification that exists.)
- **Ship shape — NO coexistence (B11):** daoduc runs `internalOAuth2.enabled=true` ⇒ `strategy: Recreate`,
  `maxSurge: 0`, `replicaCount: 1` (`values.yaml:175`/`:3`) — the old pod is KILLED before the new starts.
  A failed boot migration is a FULL backup-host outage (not a stalled rollout), and recovery is
  `helm rollback` — itself a second Recreate (~23s + pull). The `ALTER TABLE` ACCESS EXCLUSIVE lock has
  exactly one client on a ~36-row table with a catalog-only default, so it is bounded. **S5 entry
  condition (ruled §Rulings):** proceed S1–S4 (merge/promote/CI/digest); GATE S5 (daoduc deploy) on a
  `helm template` render diff (ONLY image differs) + `kubectl get nodes` (k3s-agent-x8 health) + rollback
  anchor confirmed. If pre-flight fails, HOLD S5 and report — never force a rollout on a degraded pool
  under `Recreate`.
- **Rollback anchor ORDER (R5 — RULED; W10): the anchor step (canonically **S5a**; "S9" is RETIRED) runs
  BEFORE S5** — the anchor is the
  VERIFIED-RUNNING daoduc state, not an unverified/never-run revision. If daoduc is down/unhealthy or the
  node pool is degraded at pre-flight ⇒ HOLD S5 and escalate (node recovery is an external human action —
  `never_auto_ask_back`).
- **S6 scope (W11) — TWO probe tracks (Leader ruling; the single-track version probed edge URLs the
  chart does not route):** `/healthz` is on NEITHER ingress (`ingress-public.yaml:46-55` routes
  `/oauth2` + `/v1`; `ingress-protected.yaml:41-56` routes `/` Exact + `/ui` + `/fe/api`) — an edge
  `llm.daoduc.org/healthz` would 404 in every mode and read as deploy failure, inviting an unnecessary
  `helm rollback` (a second Recreate outage window). The tracks:
  - **(1) Edge track:** `GET https://llm.daoduc.org/v1/models` → **200** (`/v1` IS routed by
    `ingress-public.yaml`; `/v1/models` is PUBLIC BY DESIGN — unauth 200 expected, not a leak).
  - **(2) Pod-direct track** (`kubectl port-forward` pod/<pod> 14330:4321, then localhost):
    `/healthz` → **200**; `/fe/api/version` → **the new version string**; `/ui` index → **the new
    `index-<hash>.js` bundle hash**. Pod-direct sidesteps the OAuth-gating question entirely — do NOT
    claim `/fe/api/version` is edge-gated (unconfirmed; the daoduc edge proxy is parked per the
    2026-12-07 operating record).
  - The responses path is NOT exercised on daoduc; a free-tier model call is allowed ONLY if it involves
    **no live-store CONFIG-row write** (models/credentials/tokens rows — the fence is CONFIG-row writes,
    not "no live-store write" broadly). A live `api_type` flip on daoduc would be a live-store CONFIG-row
    mutation = `never_auto_ask_back` — never part of S6.
- **Schema**: `ADD COLUMN api_type … TEXT NOT NULL DEFAULT ''` is purely additive ⇒ **image-only
  rollback**; the down file is a MANUAL operator artifact (`DELETE FROM schema_migrations WHERE
  version='036'` between down/up — the operator note S10). No data rewrite; every legacy row reads `''` ⇒
  `chat_completions` (A2). (The `secondary_upstream_api_type` rename was REJECTED by the Leader ruling
  2026-12-09 — the column name is the literal `api_type`; the rollback posture is unaffected.)
- **Rollback safety (OLD image on NEW schema) — proven, not coalesce-derived:** `RunMigrations` never
  rejects an unknown applied version (`migrate.go:112-119`, `:203-224`; `GetAppliedMigrations` `:284` is
  test-only) — a 035 image boots against a `schema_migrations` holding 036 unaware; its explicit OLD
  column lists omit `api_type`, old INSERTs hit `DEFAULT ''`, old UPDATEs preserve it. **The safety comes
  from the explicit old column lists + that runner behaviour, NOT from `coalesce`** (coalesce is house
  style; it is not what makes rollback safe). Latent DEV-ONLY caveat: SQLite `INSERT OR REPLACE`
  (`querybuilder.go:121`) would reset `api_type`; PG `ON CONFLICT DO UPDATE` preserves it.
- **Primary follow-up — stated honestly (W12):** the FE insertion for a Primary flag is one line
  (`ApiTypeRadioGroup` after Upstream Model Name), but a Primary flag needs BACKEND plumbing — a new
  column ⇒ the FULL lock-step (14 SELECT literals + scans + binds + DTO + FE payload enumerations) again.
  Both await the Emperor; neither is in this commission (D-1/A3 stands as planned).
- **Wire**: absent/`''`/`chat_completions` ⇒ the chat path is byte-identical (nil additive fields,
  omitempty). The primary path is untouched (D-1).
- **FE**: absent ⇒ default `chat_completions` (kind precedent); `useApi.updateModel` merge carries the
  field once it is in `Model` + payload types.
- **Store**: new column must not break strict-fill reads (whole-`ModelConfig` cache values; strict reads
  treat any error as "snapshot unusable" — `store.go:1464-1467`) — hence the 14-literal lock-step (B9).

---

## Rulings (Leader, 2026-12-09) — all three planned defaults STAND

**Ruled / confirmed 2026-12-09.** All three framed questions resolved in favour of the planned defaults:

- **D-5 naming → `api_type` (brief-literal) — RULED.** "the brief + ADDENDUM A1 specify the persisted key
  `api_type` literally, and the D-1 evidence shows secondary-only suffices — no primary flag is needed in
  this commission, so the naming-collision concern is moot. If a primary flag ever lands, it gets its own
  name then. Do NOT rename to `secondary_upstream_api_type`."
- **D-3 streaming placement → dedicated `delta.reasoning_details` chunk immediately before the finish
  chunk — RULED.** "keeps the finish chunk byte-identical to today's (zero regression risk for existing
  stream consumers) and gives encrypted reasoning its own rail, matching the non-stream shape."
- **Real-leg scope → dev-only CONFIRMED.** "isolated dev store, READ primary / WRITE dev only, no live
  smoke on primary, mocked suite carries backend AC #2 if the real model lacks function calling, separate
  reporting per ADDENDUM 2 rule 7."

### Round 2 rulings (Architect's two blocking questions — both ACCEPTED, defaults STAND)

- **B4 ACCEPTED — additive `ChatCompletionRequest` interface widening.** Add `ReasoningEffort`/`Metadata`
  (omitempty; nil ⇒ byte-identical) to `pkg/providers.ChatCompletionRequest`, set via gated typed setters
  when `useResponses`. "The alternative re-opens the statelessness leak; nil-safe additive fields keep the
  primary path byte-identical by construction." (This IS an interface change on `pkg/providers` — accepted;
  `Extra` cannot carry these, it is `json:"-"`.)
- **Ship S5 entry condition RULED.** "proceed S1–S4 (merge/promote/CI/digest); GATE S5 (daoduc deploy) on
  a `helm template` render diff + `kubectl get nodes` (k3s-agent-x8 health) + rollback anchor confirmed.
  If pre-flight fails, HOLD S5 and report — never force a rollout on a degraded pool under `Recreate`."

### Round 3 rulings (R1–R5 — BINDING, recorded verbatim)

- **R1 — BUILD usage breakdowns** (brief §2 mandates mapping `input_tokens_details.cached_tokens` /
  `output_tokens_details.reasoning_tokens` when present). Implement D-6 Option 1 as **T1.14a**: additive
  `pkg/providers` widening, mapped-when-present / byte-identical-when-absent, non-stream golden + an
  explicit streaming-carrier decision. Note in D-6: this widening is NOT covered by B4.
- **R2 — ADD `tools[].strict`** (brief §1 lists `strict` in the flatten mapping). Add
  `Strict *bool json:"strict,omitempty"` on `ToolFunction` + read it in the request build + golden — same
  additive acceptance as B4 (nil ⇒ byte-identical).
- **R3 — PG SMOKE REQUIRED BEFORE S5.** A throwaway PostgreSQL (docker container, or a throwaway DB on
  the local dev postgres — NEVER `ensemble_dev`, NEVER any live DB) must run `RunMigrations` 036 up+down +
  a strict-read smoke before the daoduc deploy. If no throwaway PG is reachable → HOLD S5 and escalate;
  "PG-unverified at S5" is NOT an accepted residual risk under Recreate.
- **R4 — MASTER KEY NEVER LEAVES ANY POD.** `INTERNAL_ENCRYPTION_KEY` is never extracted from a pod,
  never written to any file, never echoed anywhere. Preferred Leg-B path: in-pod decryption on the BACKUP
  (daoduc) pod — it mirrors primary's data and is not serving the live ensemble lane — using the store
  package inside the pod, plaintext piped via a no-echo stdin hand-off DIRECTLY into the dev-store write
  (never a file, never a log, never a transcript). If the credential row is missing/differs on backup and
  primary is the only source: read-only in-pod decryption on the primary pod ONLY if it does not violate
  the "do not touch the primary" fence; otherwise HOLD Leg B and escalate to the Emperor for explicit go.
  Secret hygiene stands: id/marker references only; truncated sha256 prefix + length only if observed;
  label the dev copy `coding-free2-responses-test`.
- **R5 — ROLLBACK ANCHOR = VERIFIED RUNNING STATE.** Order the anchor step (canonically **S5a**; the
  round-3 recording used the now-RETIRED label "S9") BEFORE S5. The
  anchor is the verified-running daoduc state (not an unverified/never-run revision). If daoduc is
  down/unhealthy or the node pool is degraded at pre-flight → HOLD S5 and escalate (node recovery =
  external human action, `never_auto_ask_back`).

_Note: the D-1 report sentence and the D-8 lane behaviour were **not** among the framed questions and stand
as planned (no objection raised) — they are not rulings._

### Former open items (now ruled / standing)

1. **D-5 naming** — **RULED: literal `api_type`** (column AND JSON/DTO key). The former alternative
   (`secondary_upstream_api_type`) is **REJECTED** — do not rename (see the ruling above).
2. **D-1 report sentence (ADDENDUM 1 A3)** — **STANDS as planned** (not a framed question; no objection):
   the delivery report carries ("secondary-only; primary byte-for-byte; future Primary = column + read at
   `race_executor.go:606-611`").
3. **D-3 streaming encrypted continuity** — **RULED: dedicated `delta.reasoning_details` chunk immediately
   BEFORE the finish chunk** (details ride `Response.Message`; no relay change, no new `StreamEvent`
   field). Folding into the finish chunk's `delta` is the rejected alternative.
4. **D-8 Anthropic-lane behaviour** — **STANDS as planned** (not a framed question; no objection):
   `/v1/messages` (and decision/imggen) IGNORE `api_type` (chat-only) in v1; the Responses adapter is
   reachable only via the race lane's secondary hedge.
5. **Live-smoke question** — **CONFIRMED dev-only**: isolated dev store, READ primary / WRITE dev only, no
   live smoke on primary; mocked suite carries backend AC #2 if the real model lacks function calling;
   separate reporting per ADDENDUM 2 rule 7.

---

## Anything I could not verify

- The **brief §3 streaming requirement** was supplied verbatim in the follow-up (initial role chunk,
  text/reasoning/tool-call deltas, completion capture incl. `encrypted_content`, error mapping) and is
  now reflected in **D-3 (streaming encrypted continuity via a dedicated `delta.reasoning_details`
  chunk)** and **D-10 (the full streaming event→delta mapping table)**.
- The **actual upstream wire behaviour** of opencode `POST /responses` for the live row's upstream model
  (expected `subq-savant-1.4-free` per ADDENDUM 2, possibly `hy4-flash-free` per the 12-02 note — W4)
  (accept/reject; `summary` requirement; encrypted-content shape; tool support; whether the gateway
  ignores rather than 400s `include:["reasoning.encrypted_content"]` on a non-reasoning model) is
  UNVERIFIED — that is precisely the dev leg's job (D-11), and the reconciliation must not assume a pass.
- **Leg B reachability (B12):** the copied ciphertext does NOT carry `BaseURL` (separate plaintext column;
  secondary resolution inherits the primary credential's baseURL). Whether the dev host can reach that
  baseURL (cluster-internal for 9router) is a RUNTIME pre-check (B1.5 `GET {baseURL}/models`), not a
  read-only fact — a connect/DNS failure is a transport problem, never a chat-only verdict.
- Exact **encryption-key provisioning** on both hosts (whether `INTERNAL_ENCRYPTION_KEY` is identical or
  key-file based) was not inspected beyond the mechanism (encryption.go:40-97 — env var checked FIRST
  :52-56, key file `.encryption_key` only as fallback :40-47, unset ⇒ plaintext passthrough :49-50). Under
  R4 this matters LESS: the master key never leaves any pod, so the operator needs only to confirm the
  daoduc pod can read its own store in-process (it can — the proxy does it every request) and whether the
  daoduc row matches the primary row (the W4 live-row read answers that first). **RF-1 correction:** R4
  forbids extracting the key from a pod in ANY form — INCLUDING a piped-stdin→child-env hand-off; what is
  piped is the **plaintext credential**, straight into the dev-store write (which encrypts with the dev
  instance's own key, or rests plaintext on the scratch DB).
- **UNVERIFIED EXTERNALS — carried as verification items, not assumptions:**
  - **PG fast-default** (`NOT NULL DEFAULT ''` catalog-only on PG≥11; no in-repo PG version pin) — verified by the **R3 throwaway-PG smoke (`AC-SCH-3`)** before S5.
  - **Real upstream `*_tokens_details` population** — whether the opencode responses upstream actually populates `input_tokens_details`/`output_tokens_details` (and with what shapes) is dev-leg observable (D-11); the D-6 golden asserts mapped-when-present / absent-when-absent either way.
  - **Exact Responses in-stream error shape** — the precise payload of `response.failed`/`error` (field names, nesting) is dev-leg observable; the D-9 mapping table's Message-fallback (raw body) keeps classification working regardless.
- No builds/tests/git were run (contract); all citations are read-only worktree reads.

## F5 — hydration refinement (accepted requirement-superset)
`ModelForm` hydrates `api_type` with a strict ternary — `=== 'responses' ? 'responses' : 'chat_completions'` — instead of the plan's `??` fallback. This is an accepted superset of the plan: corrupt or empty persisted values are coerced to the `chat_completions` default rather than being fed into a write the backend would reject. It is behaviour-neutral for every value the store can legitimately hold (`api_type` is `TEXT NOT NULL DEFAULT ''`). Adjudicated in the Tidier pass (2026-12-10, iteration 001).

---

## References

- `research-backend-binding.md` — secondary binding schema (§1), migrations/registry trap (§2), store CRUD
  21→22 (§3), validation (§4), admin DTO silent-drop (§5), request-path seam (§6), factory (§7), add-a-flag
  precedent (§8), deltas vs prior plan (§10).
- `research-provider-reasoning.md` — Provider interface (§1), openai.go parser/stream/error (§2), factory
  (§3), reasoning machinery (§4), adapters/no-registry (§5), SSE seam (§6), error path/advance-block (§7),
  usage (§8), tool calls (§9), tests (§10), cross-cutting notes.
- `research-frontend.md` — FE stack (§1), ModelForm secondary section (§2), types (§3), API client (§4),
  form-control conventions/no-radio precedent (§5), test setup (§6), defaults precedent (§7), gates (§8).
- **`architecture-recommendation.md` (69a6e14, 378 lines)** — the Architect's round-2 correction layer this
  revision aligns to: §1 placement matrix (A/B/C), §2 Focus-1 construction (B1/B2/S1/S21a), §3 request
  translation (B3/B4), §4 SSE (B6/B7/B8/S5-S9), §5 reasoning (B5/S2/S3), §6 schema (B9/B10/S10/S11), §7 FE
  (B14/S16-S20), §8 test (B12/B13/S12-S15), §9 ship (B11/S5), §10 checklist (B1-B14/S1-S22), §11 adjudications.
  **Anchor correction (round 3):** the AR's B8 cites `decisions.md:671-716` — that was the PRE-round-2
  position; the D-10 mapping table now lives at **`decisions.md:853-894`** (shifted by the round-2
  insertions; re-located again after the round-3 insertions). Chase B8 at the new range.
- Worktree lines verified: `race_coordinator.go:430-539, 880-985`; `race_executor.go:496-621, 620-730,
  725-790, 880-1011 (firstChunk decl :884, role chunk :930-947, content-arm flip :976, tool arm :993-1011
  no role), 1054-1080 (thinking arm no role), 1130-1146, 1260-1280, 1199`; `handler.go:100-185, 1168-1190,
  1648-1662, 1791-1823, 2131-2150, 2160-2180`; `internal_handler.go:30-42, 360-402`; `handler_anthropic.go:505-560,
  959`; `openai.go:124-128, 186-210, 215-223, 310-336, 424-456, 490-512 (degenerate usage-only done, nil
  Choices), 561-568 (empty-content drop), 640-656, 995-1035`; `adapter_helpers.go:60-75`;
  `cred_failover_class.go:178-212`; `opencodego.go:330-340` (concrete-type assert :334); `interface.go:59-65,
  112-123 (ImageURL.Detail never populated), 141-158`; `memory.go:93-115`; `connection.go:60-110`;
  `config.go:55-80, 260, 266, 301, 359-360, 610-630`; `server.go:1067-1078, 1611-1622, 2027-2048,
  2941-2962, 2950-3130`; `store.go:1007-1029, 1115-1130, 1134-1155, 1199-1214, 1218-1239, 1346-1358
  (modelSelectColumns consts), 1416-1437, 1499-1520, 1549-1570, 1636/1784/1862 (dummy scans), 1674/1820,
  2089-2094`; `querybuilder.go:94-100, 100-120 (PG upsert EXCLUDED set-list — a distinct edit point inside the PG INSERT literal), 121-125,
  136-180, 194-284`; `migrate.go:98-108, 112-119, 203-224`; `normalizers/interface.go:1-17`;
  `translator/response.go:30-45`; `crypto/encryption.go:17-19,40-97` (env var `INTERNAL_ENCRYPTION_KEY` :17
  checked FIRST :52-56, key file `.encryption_key` :19 only as fallback :40-47, unset⇒plaintext :49-50);
  `.agents/tester/phase2-gate.sh:31-41` (hermetic preamble; `:39` unsets `DATABASE_URL`, no
  `TEST_DATABASE_URL` ⇒ PG tests skip).
- Prior plan precedent: `.agents/shared/planning/secondary-upstream-model/`,
  `.agents/shared/planning/minimax-reasoning-details/`, `.agents/shared/planning/opencode-go-provider/`,
  `.agents/shared/planning/real-streaming-default/`.
