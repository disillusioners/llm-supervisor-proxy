# Plan Overview: Dual-Wire Upstream Support

Date: 2026-12-14
Author: planner[v2] via plan-creation worker
Status: Ready for Review
Design authority: `.agents/shared/planning/dual-wire-upstream/architecture-recommendation.md` (DESIGN GATE PASS, 2026-12-14)
Worktree: `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-dual-wire`
Branch: `feature/dual-wire-upstream` @ `83cfc22` (`origin/latest`)

## Objective

Make every attempt the proxy makes use the upstream API wire protocol declared by the **row it is actually attempting** (the requested model, that row's secondary, or a fallback hop), instead of inheriting the client-sent model's declaration; and emit one `[API-TYPE]` marker per attempt naming the model and the wire actually used. No migration, no restart, no live-store writes; deploy is image-only.

## Scope

### In Scope

- Wire-core fix in `pkg/proxy/race_executor.go` (D1 guard deletion, D6 marker relocation, D5 chat-wire tool-output normalisation call site).
- New capability seam in `pkg/providers` (`NormalizeChatToolOutput`, optional `ChatToResponsesConverter` interface) and factory predicate export (`ResponsesWireSupported`).
- `/v1/messages` seam in `pkg/proxy/internal_handler.go` (D4 swap to `NewProviderWithAPIType` + marker).
- Server-side save-time validation in `pkg/ui/server.go` — census: **four gate locations, three of them writes**: POST `:1333`, PUT `:1920`, COPY `:2335` (via `handleModelCopy` `:2220`) are writes; `handleValidateModel` `:2446` is a dry-run gated for parity (advisory WARNs retained).
- UI corrections in `pkg/ui/frontend` (`ModelForm.tsx`, `ApiTypeRadioGroup.tsx`, `ModelsTab.tsx`, `FallbackChainEditor.tsx`, `types.ts`, new `src/utils/apiType.ts` helper, FE tests, `tsc-baseline.txt`).
- Full test matrix T1–T11 + T6b, gates, ship steps.

### Out of Scope

- Live-store config writes (no `coding-free2` re-enable; operator decision, §10 of design).
- Promoting the advisory four (`9router`, `anthropic`, `gemini`, `typesafe`) to hard refusal — leader decision = NO (design §D7c; leader overrides design §D7c parenthetical — see the "Leader decision" section).
- POK `api-type-02` supersede — at ship, leader/curator, not before.
- Expanding the converter flag to `opencode-Zen` / `x.ai` / `neuralwatt` — post-ship, one-line each.
- Schema migration in either direction (none required).
- `/v1/messages` secondary-name swap (predates this design; unaffected).
- UI test-connection probe (`pkg/ui/server.go:2619`, `providers.NewProvider`) — scope-out with rationale: a connectivity probe that sends no tool content and does not affect request-path wire selection; a responses row's Test button probes the chat wire (known residual, post-ship follow-up). (Note 5.)
- `pkg/models/config.go` `ValidateAPIType` — explicitly NOT edited (validates kind + value only; provider identity unavailable there). Recorded as a non-edit (§3.3).

### Adjacent features deliberately excluded

- Anthropic native passthrough path (`handler_anthropic.go:1016-1064`) — `api_type` does not apply there.
- Image-generation / decision lanes — rejected by `ValidateAPIType` (kind guard).

## Phases

| Phase | Name | Objective | Owning files (count) | ACs | Coupling | Status |
|-------|------|-----------|----------------------|-----|----------|--------|
| 1 | Wire core | D1 guard deletion + D6 marker + D5 call site; providers capability + factory predicate; **three** pinned test rewrites (race_api_type_model_level_test.go:355, race_executor_api_type_test.go:242, race_responses_seam_test.go:267) in the **same commit** as D1 | 7 | T1,T2,T3,T8 (marker), T9 (predicate) | tight with P2,P3 | pending |
| 2 | `/v1/messages` seam | D4 swap to `NewProviderWithAPIType` + marker on both stream/non-stream paths; refusal semantics | 2 | T7 (ship gate) | tight with P1 | pending |
| 3 | Server-side validation | Gate four gate locations — three writes (POST `:1333`, PUT `:1920`, COPY `:2335` via `handleModelCopy` `:2220`) + dry-run `:2446` — on exported predicate; hard 400 ONLY for a RESOLVED minimax-family provider (skip on unresolved credential; unknown type → WARN, never 400); WARN retained; `ValidateAPIType` unchanged | 2 | T9 (save-time), T10 (save refused) | tight with P1 | pending | **Precondition:** the gate is consulted only when the row's `api_type == responses` (mirror the `server.go:2430` early return). `minimax` + `chat_completions` ⇒ **accepted** (no gate, no WARN). On a resolved credential, hard 400 requires **minimax-family AND `api_type == responses`**.
| 4 | UI | Corrected helper text, `main`/`secondary` readout, per-row wire badge, FE tests, `tsc-baseline.txt` | 6 | T10 (browser) | loose with P1 | pending |
| 5 | Hardening test matrix + gates | T4–T11 + T6b full matrix, make test / npm test / tsc / build, cache-pinned isolation, browser harness | 2 (new test files + harness driver) | T4,T5,T6,T7,T6b,T8,T9,T10,T11 | tight with P1–P4 | pending |

## Coupling Map

| | P1 | P2 | P3 | P4 | P5 |
|---|---|---|---|---|---|
| P1 | — | tight (provider seam) | tight (exported predicate) | loose (effective-wire semantics) | tight |
| P2 | tight | — | independent | independent | tight |
| P3 | tight | independent | — | loose (save-time 400 surfaces in UI) | tight |
| P4 | loose | independent | loose | — | tight |
| P5 | tight | tight | tight | tight | — |

## File-Ownership Matrix (one writer per file — no file appears in two phases)

| File | Phase (sole writer) | Change summary |
|------|---------------------|----------------|
| `pkg/proxy/race_executor.go` | P1 | D1 drop `mc.SecondaryUpstreamModel == ""` at `:686` (keep `!secondaryLeg` `:685` and `mc.APIType != ""`); D6 remove pre-construction `[API-TYPE]` log `:688-690`, emit one marker after construction `~:745` with `client_model/internal_model/leg/wire/provider/norm/source`; D5 apply `NormalizeChatToolOutput` to `Role=="tool"` messages after `convertToProviderRequest` `~:798-830`, gated `!useResponses` + converter |
| `pkg/providers/openai.go` | P1 | `ChatToResponsesConverter() bool` method on `OpenAIProvider` (cf. pkg/providers/capabilities.go:28-30 `DebugContextSetter`/`RepairerSetter` pattern) |
| `pkg/providers/responses.go` | P1 | `NormalizeChatToolOutput(content any, converter bool) any` beside `responsesMapToolOutput` (`responses.go:495`); reuses responsesMapToolOutput rendering (text parts joined `\n`, image parts single-line JSON, empty ⇒ `""`) |
| `pkg/providers/factory.go` | P1 | Set converter flag opencode-go only; export `ResponsesWireSupported(providerType)`; `wrapResponsesProvider` consumes the same predicate (single source of truth) |
| `pkg/proxy/race_api_type_model_level_test.go` | P1 | Rewrite T1/T2 (same commit as D1) |
| `pkg/proxy/race_executor_api_type_test.go` | P1 | Rewrite T3 (same commit as D1) |
| `pkg/proxy/race_responses_seam_test.go` | P1 | Rewrite `TestResponsesLane_PrimaryPath_ByteIdentical` at `:267` + comment block `:306-321` (same commit as D1) |
| `pkg/proxy/internal_handler.go` | P2 | `:378` swap to `providers.NewProviderWithAPIType(provider, apiKey, baseURL, models.NormalizeAPIType(h.config.APIType))` + marker after construction; both stream + non-stream paths; refusal = factory's clear error |
| `pkg/proxy/handler_anthropic.go` | P2 | B2 carrier: derive `leg` from `modelIndex` at `:672` (`0` ⇒ `main`, `>0` ⇒ `fallback`); set via `WithAttemptLeg` at the construction site `:1322` (fed from `:1173`); consumed at the marker after `:378`. No cred-failover **leg label**; the failover **retry still happens** and **re-emits the marker** (≤2 `[API-TYPE]` markers per request). |
| `pkg/ui/server.go` | P3 | Gate four locations: POST `:1333`, PUT `:1920`, COPY `~:2325` (before `AddModel` `:2335`, via `handleModelCopy` `:2220`), dry-run `:2446`; `:2413-2443` is the advisory map + `warnAPITypeIncompatibleProvider` (NOT a write site); retain advisory WARN (minimax entry dead at the three writes); add gate to dry-run validate endpoint |
| `pkg/ui/server_api_type_test.go` | P3 | Owner assigned; no edit expected — pins `:691` (anthropic) and `:742` (copy, source cred openai) stay green |
| `pkg/ui/frontend/src/components/config/ModelForm.tsx` | P4 | Corrected helper text; `main`/`secondary` readout (`main = NormalizeAPIType(row.api_type)` always; `secondary = row.secondary ? same : n/a`); remove old "binds to the secondary leg" wording |
| `pkg/ui/frontend/src/components/config/ApiTypeRadioGroup.tsx` | P4 | Helper-text alignment with new semantics |
| `pkg/ui/frontend/src/components/config/ModelsTab.tsx` + `FallbackChainEditor.tsx` | P4 | Per-row wire badge so a fallback hop's wire is visible as the landed row's wire |
| `pkg/ui/frontend/src/types.ts` | P4 | Update `:147-150` / `:183-187` docs that still describe the OLD secondary-leg precedence |
| `pkg/ui/frontend/src/utils/apiType.ts` (new) | P4 | Shared FE `NormalizeAPIType` helper for the `main`/`secondary` readout |
| FE unit tests + `tsc-baseline.txt` | P4 | T10 assertions; tsc exact-match (18/9, per-file counts + file key set) |
| Test files for T4–T11 + T6b | P5 | New tests only (NEW files) — switching matrix, tool-output table, `/v1/messages` route test, marker test, capability predicate table (+ copy cases), D8 characterisation |
| `pkg/ui/frontend/scripts/dual-wire-browser-gate.mjs` | P5 | NEW browser harness driver (P5-owned) — launched with absolute Chromium path + `NODE_PATH` puppeteer |

**Cross-phase test-edit protocol:** an edit to a phase-owned test file is made by that phase's owner only; P5 discovers and routes, never writes another phase's file. If hardening work in P5 reveals a T1/T2 golden must change, the edit is routed back to P1's owner as a follow-up commit (reopen P1) — P5 never edits a P1/P2/P4-owned test file.

## Commit-boundary rule (critical)

> **THREE bug-pinning tests must be rewritten, and all three MUST land in the SAME COMMIT as the D1 guard edit in `race_executor.go:686`**:
> 1. `pkg/proxy/race_api_type_model_level_test.go:355` — rewrite to the new truth (chat row with secondary → main leg stays chat golden; responses row with secondary → main leg `/v1/responses`).
> 2. `pkg/proxy/race_executor_api_type_test.go:242` — rewrite to the POSITIVE assertion: primary leg of a responses row emits the `[API-TYPE]` marker with `wire=responses` (and a chat row emits `wire=chat_completions`, `source=default`).
> 3. `pkg/proxy/race_responses_seam_test.go:267` `TestResponsesLane_PrimaryPath_ByteIdentical` — rewrite `:267` AND its now-false comment block `:306-321` to assert the NEW truth: main leg with a secondary + `api_type=responses` → upstream `/v1/responses`, seam `"responses"`, diverges from the `""` control; keep `seamConfigNoSecondary` as the byte-identical control (usage at `:322+`).
>
> **Explicit ONE-commit grouping:** ONE commit = `race_executor.go:686` guard edit + all THREE test rewrites. D5 / D6 / providers / factory work MAY land in preceding commits; the guard edit may NOT land without the three rewrites. Otherwise CI fails half-landed and the flip lands incomplete. P1 is not "done" until that single commit exists. State this as a hard gate in P1's exit criterion.

## Capability predicate truth table (P1 owns; P3 consumes)

`ResponsesWireSupported(providerType)` → **false ONLY for a minimax-family provider** (case-insensitive); **true for `9router`, `anthropic`, `gemini`, `typesafe` and every other provider type — including unknown types.** The predicate is itself consulted ONLY when `flatPrimaryCredential` returns a resolved credential; on a nil/unresolvable credential the gate is SKIPPED entirely (mirror `server.go:2434-2435`) — never panic, never 400. An unknown provider-type string on a resolved credential is advisory (WARN), never a refusal. Rationale: the predicate mirrors the **wrap step** (`wrapResponsesProvider`, factory.go:202 decl / :203-204 body); the four are refused earlier by `NewProvider` construction (factory.go:56-61, :80-84, :155-162), a request-time fact surfaced as an advisory WARN at save. 'No drift' is scoped to the wrap step. Provider compared **lowercased** (precedent `server.go:2437`); the advisory map's minimax entry (`server.go:2413-2419`) becomes dead at the three write locations (of the four gate locations) once the hard gate precedes it. (Notes 6, 12.) **Precondition:** the gate is consulted only when the row's `api_type == responses` (mirror the `server.go:2430` early return). `minimax` + `chat_completions` ⇒ **accepted** (no gate, no WARN). On a resolved credential, hard 400 requires **minimax-family AND `api_type == responses`**.

## Risks (carried forward from design §8, verbatim-grounded)

- 🔴 The three bug-pinning tests (incl. `race_responses_seam_test.go:267`) must be rewritten in the same commit as D1 — otherwise CI fails and the flip lands half-done.
- 🔴 `/v1/messages` + live translator + Responses stream is unproven. Honouring the wire without T7 would ship an untested stream path; T7 is a required gate, not optional polish.
- 🟡 Advisory WARN text (P3) must state the row WILL be refused at request-time construction (not "may fail") for the four (9router/anthropic/gemini/typesafe).
- 🟡 Capability list in two places until P3 lands (`server.go:2413` vs factory) — drift risk is why the predicate is exported.
- 🟡 minimax × responses now fails on every leg (previously only the secondary leg failed at construction). Clearer and correct; must appear in release notes.
- 🟢 D6 marker cardinality: a responses attempt that fails at construction returns before the marker → zero markers (acceptable; the error path is the signal). On success exactly one marker per attempt; a cred-failover retry is a second attempt (≤ 2 per request).
- 🟢 `Norm` semantics on the responses wire are `wire_stringify`, not `none` — a reader must not conclude "no normalisation happened".

## Leader decision (overrides design §D7c parenthetical)

> **Hard-refuse at save ONLY for a RESOLVED minimax-family provider** (case-insensitive; the one type refused at the WRAP step). **The gate is consulted only when `flatPrimaryCredential` returns a resolved credential; on a nil / unresolvable credential identity it SKIPS entirely — never panic, never 400. An unknown provider-type string on a resolved credential is advisory WARN, never 400.** **KEEP the advisory WARN (non-blocking) for `9router`, `anthropic`, `gemini`, `typesafe`** — no hard refusal on *unproven* absence. Record this as a leader decision in the plan. **Precondition:** the gate is consulted only when the row's `api_type == responses` (mirror the `server.go:2430` early return). `minimax` + `chat_completions` ⇒ **accepted** (no gate, no WARN). On a resolved credential, hard 400 requires **minimax-family AND `api_type == responses`**.

Residual: a save accepted under WARN can still fail at request time for a non-wrappable base — surface that in the WARN text (P3 task).

## Gates (all must pass — except the two quarantined pkg/mcp httpbin-403 tests, acceptable-red by the rule below)

Cache dependencies (state explicitly): Go module cache + build cache (pinned), npm cache (pinned, 274 pkgs offline-cached), toolchain (cached path).

```bash
REAL_HOME="$HOME"
export PATH="$REAL_HOME/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local
# Pin the caches to their REAL locations BEFORE the redirect (go.mod has 3 direct + 18 indirect external deps, no vendor/)
export GOMODCACHE="$REAL_HOME/go/pkg/mod"
export GOCACHE="$(cd "$REAL_HOME" && env GOFLAGS= go env GOCACHE)"   # resolve from the real HOME, then freeze
export HOME="/tmp/llmproxy-home-$$"; mkdir -p "$HOME"                   # Go-suite isolation ONLY (config.json rewrite hazard)
# RULE: `make test` is acceptable-red ONLY on the two pkg/mcp httpbin-403 tests (.agents/tester/QUARANTINE.md:11);
#       ANY OTHER failing test = gate failure. `go build ./cmd` is a SEPARATE, UNCONDITIONAL step — never chained on make test.
make test
go build ./cmd
export HOME="$REAL_HOME"                                               # restore BEFORE the FE block
export npm_config_cache="$REAL_HOME/.npm"                               # npm cache lives under the real HOME
cd pkg/ui/frontend && npm ci --offline && npm test && npx tsc --noEmit   # baseline-compared only
```
(If `go env GOCACHE` cannot be resolved from the real HOME in your verification, fall back to the default `$REAL_HOME/.cache/go-build` — state which.)

- `make test` (6 import guards + census gate + `go test ./...`): acceptable-red ONLY on the two pkg/mcp httpbin-403 tests (QUARANTINE.md:11); ANY OTHER failure = gate failure. `go build ./cmd` = separate unconditional step, green required.
- **`make test` is acceptable-red ONLY on the two `pkg/mcp` httpbin-403 tests (`QUARANTINE.md:11`); any OTHER failure = gate failure. `go build ./cmd` runs as a separate unconditional step and must be green. No build or vet step anywhere in this plan may be chained onto a test step with `&&`.**
- `npm ci` offline (cache hit, zero registry fetches) — P5 exit criterion.
- `npm test` (includes `src/utils/__tests__/tsc-baseline.test.ts` — enforcing tsc gate: 18 errors / 9 files, per-file counts + file key set exact).
- `npx tsc --noEmit` — baseline-compared only.
- P5 browser preflight + gate command: `node -e "require('puppeteer')"` + `launch({executablePath})` with Chromium `/home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome` and `NODE_PATH=/home/nea/.nvm/versions/node/v24.23.0/lib/node_modules/@mermaid-js/mermaid-cli/node_modules` (puppeteer stays the choice; playwright-core also exists); then run the browser harness literally:
  ```bash
  NODE_PATH=/home/nea/.nvm/versions/node/v24.23.0/lib/node_modules/@mermaid-js/mermaid-cli/node_modules \
    node pkg/ui/frontend/scripts/dual-wire-browser-gate.mjs \
    --chromium /home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome
  ```

## Ship steps (exact, ordered)

1. Re-verify origin tips and rollback anchor immediately before every merge-forward/ship step (tip drift is real on this repo).
2. Merge `feature/dual-wire-upstream` → `latest` (`--no-ff`).
3. Promote `latest` → `master` (`--no-ff`; gate exact parents p1=prior master tip, p2=latest tip; verify `tree(promo)==tree(latest)`).
4. WAIT for CI.
5. Verify image digest (registry-side, IMAGEID vs OCI index).
6. Deploy BACKUP daoduc via standing flow (Helm, backup first).
7. Quick probe on `llm.daoduc.org`.
8. Push the DAODUC pin only (the FIRST push of the two-step daoduc-first sequence; the second push — primary — happens only after the ask-back deploy).
9. PRIMARY = ask-back (never auto). No live-store config writes (`coding-free2` stays DISABLED). Rollback = image-only (no migration in either direction).

## Fences (restate)

- No live-store writes (binds in P3: no live-store writes there; `coding-free2` stays DISABLED).
- No deploy state until the ship step.
- No dcs pins until the ship step.
- No paid probes (binds in P5: no paid upstream probes).
- No secrets in outputs (paths only, never values) (binds in P5).
- No editing `.go`/`.ts`/`.tsx` source in this planning pass — markdown only.

## Post-ship decisions-pending (design §10 — NOT plan tasks)

1. `coding-free2` re-enable — backup host first, cheapest live proof of 400→200. Live-store write ⇒ needs Emperor/leader.
2. Promote advisory four to hard refusal? Recommended NO until a non-paid probe shows `/responses` absent.
3. POK `api-type-02` supersede at ship (leader/curator), not before.
4. Expand converter flag to `opencode-Zen` / `x.ai` / `neuralwatt` once proven.

## Test matrix (design §7, encoded as ACs)

**Commission-letter ↔ T-id mapping** (keeps the design's T-ids authoritative; do not renumber):

| Commission letter | Design T-id(s) | Meaning |
|---|---|---|
| (a) two-way switching per leg | T1, T2, T3, T4 (a)(c)(d)(e)(f) | chat→Responses upstream AND Responses→chat upstream |
| (b) tool-output table on chat wire | T6 (RED mutant) | {string, text-parts, image-parts, object, null} |
| (c) hermetic `coding-free2` repro | T5 | main leg WITH secondary + `api_type=responses` → `/v1/responses` + string `function_call_output.output` |
| (d) model_A(chat) → fallback → model_B(responses) carrying tool-output turn | T4 (b) | SECOND leg outbound body is a Responses body with STRING tool output |
| (e) reverse direction (Responses→chat) | T4 (c) | |
| (f) `/v1/messages` seam (SHIP GATE) | T7 | buffered + live-translator modes |
| (g) real-browser UI switch | T10 | |

**Note (P4/P5):** P4/P5 test filenames must be enumerated explicitly at commit time (no glob additions that could silently match another phase's file) — the aggregate-glob rows above are placeholders.

| ID | Test | Owning phase | Assertion |
|----|------|--------------|-----------|
| T1 | Rewrite `race_api_type_model_level_test.go:355` | P1 | chat_completions row with secondary → main leg `/v1/chat/completions`, seam `""` (v211 chat golden retained) |
| T2 | New golden (same file) | P1 | responses row with secondary → main leg `/v1/responses`, seam `"responses"` |
| T3 | Rewrite `race_executor_api_type_test.go:242` (+ `race_responses_seam_test.go:267`) | P1 | scope "api_type not consulted" to chat rows only; responses row now emits marker; seam test rewritten to new truth |
| T4 | Switching matrix (hermetic httptest, assert upstream path) | P5 | (a) chat→chat · (b) chat→fallback→responses carrying a tool-output turn → the hop's outbound body is a Responses body AND its `function_call_output.output` is a string (not a parts array) · (c) responses→fallback→chat · (d) main leg of responses+secondary → `/v1/responses` · (e) its secondary leg → `/v1/responses` · (f) reverse: chat_completions+secondary must not flip |
| T5 | Hermetic `coding-free2` repro | P5 | main leg with secondary + `api_type=responses` → upstream receives `/v1/responses` and a string `function_call_output.output` |
| T6 | Tool-output table | P5 | {string, text-parts, image-parts, object, null} × {chat converter on/off, chat pass-through, responses} → exact marshalled body per column. Nil semantics by column: `convertToProviderRequest` maps only `string`/`[]interface{}`, so object/null leave `Content=nil`. **Chat pass-through** column → marshals as `null` (raw nil preserved). **Chat converter-on** column → `NormalizeChatToolOutput(nil, true)` = `""`. **Responses** column → `responsesMapToolOutput(nil)` = `""` (`responses.go:496-497`). Pre-existing, wire-safe. RED mutant is a codified full-path assertion on the marshalled outbound body that flips RED if the D5 call site is deleted. |
| T7 | `/v1/messages` route (SHIP GATE) | P2/P5 | responses row + httptest `/v1/responses` SSE upstream → upstream hit is `/responses`, Anthropic-shaped output, buffered AND live-translator modes; **explicit string assertion on `function_call_output.output`** in the fixture (responses wire on `/v1/messages`) |
| T8 | Marker | P5 | exactly one `[API-TYPE]` per attempt **that reaches provider construction** (zero on construction failure — `race_api_type_doomed_attempt_test.go:64`); field values correct for main/secondary/fallback/cred-failover; `wire` from `NormalizeAPIType(seamAPIType)` (seam `""` ⇒ `chat_completions`); `source` from the RAW row flag (`mc.APIType != ""` ⇒ `row_flag`, else `default` — caution: secondary leg's apiType is always non-empty, race_executor.go:603); `norm` from the normalisation actually applied; cred-failover asserts `wire=responses` on a responses row; HOT flip: flip `api_type` on an EXISTING row via PUT then assert the next request's marker `wire=` changed (same server, no restart) |
| T9 | Capability predicate | P5 | **refusal-OUTCOME equivalence** with `wrapResponsesProvider` on minimax + unknown (the save gate lowercases `:2437` while `wrapResponsesProvider` compares raw `factory.go:203`; outcomes are consistent because a case-variant type is refused by `NewProvider`'s default arm `factory.go:163-164`); the four (9router/anthropic/gemini/typesafe) are refused earlier by `NewProvider` construction and surfaced as advisory WARNs (`server_api_type_test.go:691` pins anthropic only; 9router/gemini/typesafe asserted by this new T9 file); **`minimax` + `chat_completions` ⇒ accepted (no 400, no WARN)**; save-time 400 requires minimax-family AND `api_type == responses`; save-time 400 matches; copy cases: responses+minimax source ⇒ 400; responses+opencode-go source ⇒ 201 + APIType carried; copy of a chat row ⇒ unchanged (`server_api_type_test.go:742` stays green — source cred openai) |
| T10 | Browser | P4/P5 | create responses row on opencode-go cred → save → reload shows responses + `main=responses · secondary=n/a`; switch provider to minimax + responses → save refused 400; HOT flip on an EXISTING row via PUT then next request's marker `wire=` changed (same server, no restart); harness driver `pkg/ui/frontend/scripts/dual-wire-browser-gate.mjs` (NEW, P5-owned) run with the literal command in plan-overview Gates / phase5-plan.md |
| T6b | `/v1/messages` tool-output string (B3) | P5 | `/v1/messages` + opencode-go cred + `api_type=""` + a `tool_result` carrying a non-text block ⇒ outbound tool message `content` is a **string** (converter path on the `/v1/messages` chat wire; `internal_handler.go` `convertRequest` `:1144`, content switch `:1164/:1165`, `default:` → `""` `:1180-1184`). One AC per inbound route per wire (chat converter-on, responses). |
| T11 | D8 characterisation | P5 | `api_type ∈ {"", chat_completions, responses}` × `secondary ∈ {none, some}` × `{direct, group-member}` → wire identical to pre-change for every legacy class; the **single flip** only for `responses + secondary (direct main leg)`; group-member rule: wire read from the MEMBER row (`race_coordinator.go:444` `modelID = c.models[0]` → `:512`; `handler_groups.go:818-826` `directGetModel` → `GetModelNative(member)`). §4.1 "before" column is inherited inventory (AR F9, not re-queried) re-verified read-only on the backup host at ship time. |

## Research Insights

- D1 bug verified at `race_executor.go:685-692`, `:728-729`: guard `mc.SecondaryUpstreamModel == ""` makes `primaryAPIType` stay `""` → chat wire.
- D2 already implemented at `race_executor.go:603` (secondary inherits row's `api_type`).
- D3 covered by D1 edit; fallback hop reads its own row (`race_coordinator.go:460-482`, `SetUseSecondaryUpstream` only for `modelTypeSecond` at `:515-517`).
- D4 seam at `internal_handler.go:378` (plain `providers.NewProvider`) — swap to `NewProviderWithAPIType`.
- D5 capability seam beside `responsesMapToolOutput` (`responses.go:495`); chat wire preserves tool-content shape (`race_executor.go:1586-1625`, `openai.go:121`, `responses.go:314`).
- D7 hot path verified: `server.go:2137` → `modelscache/models.go:1095` write-through; `ConfigSnapshot.ModelsConfig` shared (`handler.go:177`).
- C2: `/v1/messages` already flattens array content to text (`internal_handler.go:1164-1185`) — no D5 call site needed there.
- C4: advisory map already exists at `server.go:2413-2419` with "never a rejection" comment.
- **Two policies (N2 — explicit framing, no single-point convergence claim):** `/v1/messages` **always** stringifies tool content at `convertRequest` (`internal_handler.go:1144-1185`); the chat route normalises **conditionally** at the D5 site (`!useResponses` + provider reports converter). Safety holds on both routes by different mechanisms.

## Design erratum — corrected in the design doc (2026-12-14)

History: the original enumeration listed two bug-pinning tests. Review found a third — `pkg/proxy/race_responses_seam_test.go:267` `TestResponsesLane_PrimaryPath_ByteIdentical` (RED under D1; its fixture carries a secondary at `:101` and asserts seam `[""]` at `:282`). The design doc was corrected on 2026-12-14 at `architecture-recommendation.md:235` (edit surfaces row 9) and `:269` (§8 risk 1) to read THREE and to name all three files. The plan and the design now agree; this note is retained as the audit trail.

## Open Questions

None blocking. Residual: whether any external log consumer greps `[API-TYPE]` positionally (design open question) — token-grep survives; no such consumer known in-repo.

## Anchor Verification Result

All design anchors verified against worktree HEAD `83cfc22` with no drift: `factory.go:187-211`, `:192-194`, `responses.go:314`, `:495-530`, `openai.go:121`, `race_executor.go:593-630`, `:685-692`, `:728-740`, `:745`, `:798-830`, `:1586-1625`, `race_coordinator.go:460-482`, `:515-517`, `internal_handler.go:378`, `:1144` (`convertRequest`), content switch starts `:1164/:1165`, `default:` → `""` `:1180-1184`, `handler_anthropic.go:672` → `:968` → `:1173` → `:1322` (B2 leg carrier), `models/config.go:241-258`, `ModelForm.tsx:688-704`, `ApiTypeRadioGroup.tsx`, `server.go:2137`, `:2413-2419`, `modelscache/models.go:1095`, `:1124`, `handler.go:177`, `race_responses_seam_test.go:124` (`seamConfigNoSecondary` defined), first used `:330`, `:267` (`TestResponsesLane_PrimaryPath_ByteIdentical`), `race_api_type_model_level_test.go:260` (`TestPrimaryLeg_EmptyAPIType_ByteIdenticalToV211` — witness, must stay GREEN). Corrected anchors recorded (Note 8): content switch start `:1164/:1165` (was cited as `:1168`-`1185`); `seamConfigNoSecondary` defined `:124`, first used `:330` (was `:322+`).
