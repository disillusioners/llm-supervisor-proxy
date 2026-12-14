# Phase 5: Hardening Test Matrix + Gates

## Objective

Deliver the full test matrix (T4–T11 + T6b, plus T1–T3, which land in P1 (phase1 tasks 7–9)), run all gates with cache-pinned HOME isolation, and produce the ship-ready evidence. T7 is a ship gate, not polish. T11 (D8 characterisation) proves every legacy class is wire-identical on deploy.

## Files Owned (sole writer: Phase 5)

| # | File | Change |
|---|------|--------|
| 1 | New test files for T4–T11 + T6b only (NEW files) | Switching matrix (+ cred-failover wire assertion), tool-output table with RED mutant, `/v1/messages` route test, marker test, capability predicate table (+ copy cases), D8 characterisation test (direct + group-member) |
| 2 | `pkg/ui/frontend/scripts/dual-wire-browser-gate.mjs` (NEW, P5-owned) | Browser harness driver launched with the absolute Chromium path and `NODE_PATH` puppeteer; runs the T10 scenario (create/save/reload, minimax refusal, HOT flip) |

**Preconditions (P5):** (cache pinning details — `GOMODCACHE`/`GOCACHE`/`npm_config_cache` — are in the Gates block below, not here)
- Browser preflight: `node -e "require('puppeteer')"` + `launch({executablePath})` with Chromium `/home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome` and `NODE_PATH=/home/nea/.nvm/versions/node/v24.23.0/lib/node_modules/@mermaid-js/mermaid-cli/node_modules` (puppeteer stays the choice; playwright-core also exists).
- `npm ci --offline` in `pkg/ui/frontend` (offline-cached, 274 pkgs) — FE `node_modules` absent in the worktree.
- `npm test` MUST be exact-match green: `tsc-baseline.test.ts` asserts 18 errors / 9 files, per-file counts, AND the file key-set (`toEqual`). "Zero net-new reds" is NOT the AC — any count delta in either direction fails. (B5 site 4 — phase5.)
- `npx tsc --noEmit` annotated `baseline-compared only` (correct for the standalone command).
- W1 note (documented): on the chat path, object/null tool content becomes `""` after conversion (`convertToProviderRequest` maps only `string`/`[]interface{}`; the D5 normaliser runs after conversion and sees nil → `""`). The T6 converter-on column reuses `responsesMapToolOutput`'s rendering (`responses.go:495-535`: text parts joined `\n`, image parts single-line JSON, empty ⇒ `""`). This is pre-existing and wire-safe; T6 asserts the realistic post-conversion body. Do NOT move the normaliser onto the raw `bodyMap` (minimal change on the critical substrate).
- T10 gate command: preflight (above) + run the browser harness with absolute Chromium path and `NODE_PATH` (puppeteer); assert create/save/reload + minimax refusal + HOT flip on an EXISTING row via PUT.

**Fences (bind here):** no paid probes; no secrets in outputs (paths only).

## Ordered Tasks

| # | Task | Depends On | Acceptance |
|---|------|------------|------------|
| 1 | T4 switching matrix (hermetic httptest, assert upstream **path**): (a) chat→chat · (b) chat→fallback→responses carrying a tool-output turn → the hop's outbound body is a Responses body AND its `function_call_output.output` is a string (not a parts array) · (c) responses→fallback→chat · (d) main leg of responses+secondary → `/v1/responses` · (e) its secondary leg → `/v1/responses` · (f) reverse: chat_completions+secondary must not flip · cred-failover asserts `wire=responses` on a responses row | P1 | All six sub-cases pass |
| 2 | T5 hermetic `coding-free2` repro: main leg with secondary + `api_type=responses` → upstream receives `/v1/responses` and a **string** `function_call_output.output` | P1 | Passes |
| 3 | T6 tool-output table: {string, text-parts, image-parts, object, null} × {chat converter on/off, chat pass-through, responses} → exact marshalled body per column (nil semantics: pass-through → `null`, converter-on → `""`, responses → `""`); RED mutant is a codified full-path assertion on the marshalled outbound body that flips RED if the D5 call site is deleted | P1 | Table passes; mutant proves the test bites |
| 4 | T6b `/v1/messages` tool-output string (B3): `/v1/messages` + opencode-go cred + `api_type=""` + a `tool_result` carrying a non-text block ⇒ outbound tool message `content` is a **string** (converter path; `internal_handler.go` `convertRequest` `:1144`, content switch `:1164/:1165`, `default:` → `""` `:1180-1184`). One AC per inbound route per wire. | P2 | Passes |
| 5 | T7 `/v1/messages` route (SHIP GATE): responses row + httptest `/v1/responses` SSE upstream → upstream hit is `/responses`, Anthropic-shaped output, buffered AND live-translator modes; explicit string assertion on `function_call_output.output` | P2 | Passes in both modes |
| 6 | T8 marker: exactly one `[API-TYPE]` per attempt **that reaches provider construction** (zero on construction failure — `race_api_type_doomed_attempt_test.go:64`); field values correct for main/secondary/fallback/cred-failover; `wire` from `NormalizeAPIType(seamAPIType)` (seam `""` ⇒ `chat_completions`); `source` from the RAW row flag (`mc.APIType != ""` ⇒ `row_flag`, else `default`); `norm` from the normalisation actually applied; cred-failover asserts `wire=responses` on a responses row; HOT flip: flip `api_type` on an EXISTING row via PUT then assert the next request's marker `wire=` changed (same server, no restart) | P1,P2 | Passes |
| 7 | T9 capability predicate: **refusal-OUTCOME equivalence** with `wrapResponsesProvider` on minimax + unknown (the save gate lowercases `:2437` while `wrapResponsesProvider` compares raw `factory.go:203`; outcomes are consistent because a case-variant type is refused by `NewProvider`'s default arm `factory.go:163-164`); the four (9router/anthropic/gemini/typesafe) refused earlier by `NewProvider` construction and surfaced as advisory WARNs (`server_api_type_test.go:691` pins anthropic only; 9router/gemini/typesafe asserted by this new T9 file); **`minimax` + `chat_completions` ⇒ accepted (no 400, no WARN)**; save-time 400 requires minimax-family AND `api_type == responses`; save-time 400 matches; copy cases: responses+ minimax source ⇒ 400; responses+opencode-go source ⇒ 201 + APIType carried; copy of a chat row ⇒ unchanged (`server_api_type_test.go:742` stays green — source cred openai) | P1,P3 | Passes |
| 8 | T10 browser (Chromium `/home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome`; puppeteer via `NODE_PATH=/home/nea/.nvm/versions/node/v24.23.0/lib/node_modules/@mermaid-js/mermaid-cli/node_modules`): create responses row on opencode-go cred → save → reload shows responses + `main=responses · secondary=n/a`; switch provider to minimax + responses → save refused 400; HOT flip on an EXISTING row via PUT then next request's marker `wire=` changed. Gate command (literal): `NODE_PATH=/home/nea/.nvm/versions/node/v24.23.0/lib/node_modules/@mermaid-js/mermaid-cli/node_modules node pkg/ui/frontend/scripts/dual-wire-browser-gate.mjs --chromium /home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome` | P3,P4 | Passes |
| 9 | T11 D8 characterisation: `api_type ∈ {"", chat_completions, responses}` × `secondary ∈ {none, some}` × `{direct, group-member}` → wire identical to pre-change for every legacy class; the **single flip** only for `responses + secondary (direct main leg)`; group-member rule: wire read from the MEMBER row (`race_coordinator.go:444` `modelID = c.models[0]` → `:512`; `handler_groups.go:818-826` `directGetModel` → `GetModelNative(member)`). §4.1 "before" column is inherited inventory (AR F9, not re-queried) re-verified read-only on the backup host at ship time. | P1,P5 | Passes |
| 10 | Regression guard (must stay GREEN; P5 asserts, P1 does not edit): `pkg/proxy/race_api_type_doomed_attempt_test.go` `TestPrimaryLeg_DoomedAttempt_ZeroModelLookups` (`:64`) AND `pkg/proxy/race_api_type_model_level_test.go:260` `TestPrimaryLeg_EmptyAPIType_ByteIdenticalToV211` (verify P1's `:355` rewrite does not disturb it) | all | Passes (no edits) |
| 11 | Run gate block (cache-pinned, see plan-overview.md Gates) | all | Green |
| 12 | Run T10 browser gate command (preflight + harness) | P3,P4 | Green |

## Gates (exact commands)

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
- `npm ci --offline` completed offline (cache hit, zero registry fetches) — P5 exit criterion (capture the npm cache-hit log as the artefact).
- T10 browser gate command: preflight (`node -e "require('puppeteer')"` + `launch({executablePath})` with Chromium `/home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome` and `NODE_PATH=/home/nea/.nvm/versions/node/v24.23.0/lib/node_modules/@mermaid-js/mermaid-cli/node_modules`) then run the browser harness.

## Coupling

- **Tight with P1–P4:** every test depends on the implementation phases.

## Risks (phase-specific)

- 🔴 T7 unproven stream path — must pass before ship.
- 🟡 D5 blind spot — not a regression, but the live 400 class is not closed for unflagged converters.
- 🟢 Pre-quarantined `pkg/mcp` httpbin-403 pair is expected RED — do not re-triage.

## Exit Criterion

Phase 5 is complete when: (a) T4–T11 + T6b all pass; (b) all gates green except the two quarantined pkg/mcp httpbin-403 tests (acceptable-red per QUARANTINE.md:11); `go build ./cmd` green; `npm test` tsc-baseline exact-match (18/9, per-file + key set) — not merely zero net-new reds; (c) `npm ci --offline` completed with cache-hit log captured (zero registry fetches) as the artefact proving completed offline; (d) HOME isolation scoped to Go suite with caches pinned; (e) evidence recorded for ship-step re-verification.
