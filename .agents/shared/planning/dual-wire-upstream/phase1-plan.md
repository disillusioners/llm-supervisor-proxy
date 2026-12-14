# Phase 1: Wire Core (D1 + D6 + D5 call site + providers capability + pinned test rewrites)

## Objective

Make the main leg of every attempt honour the attempted row's `api_type` (D1), relocate the `[API-TYPE]` marker to after provider construction so it reports the wire actually used (D6), apply the chat-wire tool-output normaliser at the single call site (D5), add the providers capability seam + exported predicate, and rewrite the **three** pinned tests (`race_api_type_model_level_test.go:355`, `race_executor_api_type_test.go:242`, `race_responses_seam_test.go:267`) **in the same commit as D1**. After this phase the race path speaks the row's wire on every leg and logs one marker per attempt (zero markers on a construction-failure attempt — acceptable, the error path is the signal).

## Files Owned (sole writer: Phase 1)

| # | File | Change |
|---|------|--------|
| 1 | `pkg/proxy/race_executor.go` | D1: drop `mc.SecondaryUpstreamModel == ""` at `:686` (keep `!secondaryLeg` at `:685` and `mc.APIType != ""`); D6: remove pre-construction `[API-TYPE]` log at `:688-690`, emit one marker after construction `~:745` with fields `client_model/internal_model/leg/wire/provider/norm/source`; D5: apply `NormalizeChatToolOutput` to `Role=="tool"` messages after `convertToProviderRequest` (`~:798-830`), gated `!useResponses` + converter |
| 2 | `pkg/providers/openai.go` | `ChatToResponsesConverter() bool` method on `OpenAIProvider` (cf. pkg/providers/capabilities.go:28-30) |
| 3 | `pkg/providers/factory.go` | Set converter flag true for opencode-go only; export `ResponsesWireSupported(providerType)` (lowercased provider comparison); `wrapResponsesProvider` consumes the same predicate (single source of truth) |
| 4 | `pkg/providers/responses.go` | `NormalizeChatToolOutput(content any, converter bool) any` beside `responsesMapToolOutput` (`responses.go:495`); reuses its rendering (text parts joined `\n`, image parts single-line JSON, empty ⇒ `""`) |
| 5 | `pkg/proxy/race_api_type_model_level_test.go` | Rewrite T1 + new T2 golden (same commit as D1) |
| 6 | `pkg/proxy/race_executor_api_type_test.go` | Rewrite T3 (same commit as D1) |
| 7 | `pkg/proxy/race_responses_seam_test.go` | Rewrite `TestResponsesLane_PrimaryPath_ByteIdentical` at `:267` + comment block `:306-321` (same commit as D1) |

## Ordered Tasks

| # | Task | Depends On | Acceptance |
|---|------|------------|------------|
| 1 | Verify anchors at HEAD `83cfc22` for `race_executor.go:685-692`, `:728-740`, `:745`, `:798-830`, `:1586-1625`; record any drift | none | Anchors confirmed or corrected anchors recorded; no decision change |
| 2 | Implement D1: edit `race_executor.go:686` to `if mc := directGetModel(cfg, req.modelID); mc != nil && mc.APIType != "" {`; keep `!secondaryLeg` guard at `:685` and `mc.APIType != ""` | 1 | Diff shows only the `mc.SecondaryUpstreamModel == "" &&` clause removed |
| 3 | Implement D6 marker: remove pre-construction log at `:688-690`; add single marker emission after `providerClient` construction `~:745` with fields `client_model=%s internal_model=%s leg=%s wire=%s provider=%s norm=%s source=%s`. Derivation: `source` from the RAW row flag (`mc.APIType != ""` ⇒ `row_flag`, else `default`); `wire` from `NormalizeAPIType(seamAPIType)` (seam `""` ⇒ `chat_completions`); `norm` from the normalisation actually applied. Caution: the secondary leg's apiType is always non-empty (race_executor.go:603), so a naive derivation mislabels. `leg` ∈ {main,secondary,fallback,cred-failover}; `wire` post-construction; `norm` ∈ {none,chat_stringify,wire_stringify}; `source` ∈ {row_flag,default} | 1 | Exactly one `[API-TYPE]` line per attempt that reaches construction; no pre-construction marker remains |
| 4 | Implement providers capability: add `NormalizeChatToolOutput(content any, converter bool) any` beside `responsesMapToolOutput` (`responses.go:495`); add optional `ChatToResponsesConverter() bool` interface implemented by `OpenAIProvider` | 1 | Compiles; interface optional (nil-safe, matching `DebugContextSetter`/`RepairerSetter` pattern at `race_executor.go:967-971`) |
| 5 | Implement factory: set converter flag true for opencode-go only; export `ResponsesWireSupported(providerType)`; make `wrapResponsesProvider` consume the same predicate (refuse exactly what predicate refuses) | 4 | `go build ./...` passes; no drift between factory refusal and predicate |
| 6 | Implement D5 call site: after `convertToProviderRequest` (`~:798-830`), for each message with `Role=="tool"`, apply `NormalizeChatToolOutput(msg.Content, converter)` when `!useResponses` and provider reports converter | 4,5 | Gated correctly; chat rows without converter are byte-identical pass-through |
| 7 | Rewrite `race_api_type_model_level_test.go:355` (T1) and add T2 golden in the **same commit** as task 2 | 2 | T1: chat_completions row with secondary → main leg `/v1/chat/completions`, seam `""`; T2: responses row with secondary → main leg `/v1/responses`, seam `"responses"` |
| 8 | Rewrite `race_executor_api_type_test.go:242` (T3) in the same commit as task 2 | 2 | POSITIVE assertion: primary leg of a responses row emits the `[API-TYPE]` marker with `wire=responses`; a chat row emits `wire=chat_completions`, `source=default` |
| 9 | Rewrite `race_responses_seam_test.go:267` `TestResponsesLane_PrimaryPath_ByteIdentical` (+ comment block `:306-321`) in the same commit as task 2 | 2 | NEW truth: main leg with a secondary + `api_type=responses` → upstream `/v1/responses`, seam `"responses"`, diverges from the `""` control; keep `seamConfigNoSecondary` as the byte-identical control (usage at `:322+`) |
| 10 | Commit boundary gate: verify the single commit contains D1 edit + all THREE test rewrites; verify P1's `:355` rewrite does not disturb witness `race_api_type_model_level_test.go:260` `TestPrimaryLeg_EmptyAPIType_ByteIdenticalToV211` (must stay GREEN) | 7,8,9 | `git show --stat` of the commit lists all four files; CI green on `go test ./pkg/proxy/...` |

## Coupling

- **Tight with P2:** P2's `/v1/messages` seam consumes P1's `NewProviderWithAPIType` + exported predicate.
- **Tight with P3:** P3's server-side gate consumes P1's `ResponsesWireSupported`.
- **Independent of:** none within P1 (all tasks sequential within the phase).

## Risks (phase-specific)

- 🔴 Commit-boundary violation (task 10): if D1 lands without the three test rewrites, CI fails half-landed. Hard gate.
- 🟡 Capability list drift until P3 lands — mitigated by exporting the predicate in task 5.
- 🟢 D6 marker cardinality: a responses attempt that fails at construction returns before the marker → zero markers (acceptable; the error path is the signal).

## Exit Criterion

Phase 1 is complete when: (a) the D1 commit exists containing the guard edit + ALL THREE pinned test rewrites; (b) `go build ./...` and `go test ./pkg/proxy/... ./pkg/providers/...` pass with zero net-new reds (pre-quarantined `pkg/mcp` httpbin-403 pair excluded); (c) `ResponsesWireSupported` is exported and consumed by `wrapResponsesProvider`; (d) marker emitted exactly once per attempt with all seven fields. Record the commit SHA in the plan's ship-step re-verification.
