# Phase 2: `/v1/messages` Seam (D4)

## Objective

Make the `/v1/messages` route honour the resolved row's wire on both streaming and non-streaming paths by swapping the plain `providers.NewProvider` at `internal_handler.go:378` for `providers.NewProviderWithAPIType(..., models.NormalizeAPIType(h.config.APIType))`, emit the `[API-TYPE]` marker after construction, and fail the request with the factory's clear error when the factory cannot wrap the provider (minimax / non-`*OpenAIProvider`). T7 (responses row + httptest `/v1/responses` SSE upstream, buffered + live-translator modes) is a **ship gate**, not polish.

## Files Owned (sole writer: Phase 2)

| # | File | Change |
|---|------|--------|
| 1 | `pkg/proxy/internal_handler.go` | `:378` swap to `providers.NewProviderWithAPIType(provider, apiKey, baseURL, models.NormalizeAPIType(h.config.APIType))`; emit marker after construction; refusal semantics = factory's clear error; declare `attemptLeg string` field beside `config`/`resolver` (`:103-105`), set via `WithAttemptLeg(leg)` |
| 2 | `pkg/proxy/handler_anthropic.go` | B2 carrier: derive `leg` from the candidate loop var `modelIndex` at `:672` (`0` ⇒ `main`, `>0` ⇒ `fallback`); set `attemptLeg` via `WithAttemptLeg(leg)` at the construction site `:1322` (fed from `:1173`); consumed where the marker is emitted after `internal_handler.go:378`. This route has no secondary-name swap and no cred-failover **leg label** (D4 "Not in scope" — the secondary-name swap is absent) — `secondary` never occurs; the cred-failover **retry still happens** and **re-emits the marker** (≤2 `[API-TYPE]` markers per request); retries carry `leg=main`/`fallback` (the carrier derives `leg` from `modelIndex` only) — less granular than the chat path's explicit `cred-failover` label; log-triage only, no behavioural impact. |

## Ordered Tasks

| # | Task | Depends On | Acceptance |
|---|------|------------|------------|
| 1 | Verify anchors: `internal_handler.go:378` (plain `providers.NewProvider`), `:32` (`h.config` = `*models.ModelConfig`), `:1144` (`convertRequest`), content switch starts `:1164/:1165`, `default:` → `""` `:1180-1184`, `handler_anthropic.go:672` (candidate loop var `modelIndex`), `:968`, `:1173` (`NewInternalHandler`), `:1322` (construction site), `:103-105` (`NewInternalHandler` signature — no leg field today) | P1 (provider seam exported) | Anchors confirmed; `h.config` is per-attempt by construction (fresh handler per candidate); leg carrier line recorded |
| 2 | Implement D4 swap at `:378` using P1's `NewProviderWithAPIType` | 1 | Diff shows only the constructor change + marker; stream and non-stream both use the same `providerClient` |
| 3 | Add leg carrier: `WithAttemptLeg(leg)` on `InternalHandler` (set at `:1322` from `modelIndex` at `:672`); emit marker after `:378` with `leg` = `main`/`fallback` only | 1,2 | One marker per attempt on this route; `leg` truthful for fallback candidates |
| 4 | Implement refusal semantics: propagate factory error as request failure (no silent chat fallback); error message = factory's own wording | 2 | A minimax + responses row fails the request with the factory error; no upstream call |
| 5 | (P5-owned test) T7: responses row + httptest `/v1/responses` SSE upstream → upstream hit is `/responses`, Anthropic-shaped output, buffered AND live-translator modes; explicit string assertion on `function_call_output.output` | P1,P2,P4 | Recorded here as the ship-gate AC; test authored in P5 |

## Coupling

- **Tight with P1:** consumes `NewProviderWithAPIType` and the exported predicate.
- **Independent of P3/P4:** no shared files.

## Risks (phase-specific)

- 🔴 T7 is a ship gate, not polish: honouring the wire without it ships an untested stream path (live-translator + Responses stream is unproven).
- 🟡 Minimax × responses now fails on every leg (previously only the secondary leg failed at construction) — clearer and correct; must appear in release notes.

## Exit Criterion

Phase 2 is complete when: (a) the swap lands; (b) both stream and non-stream paths use the new constructor; (c) refusal propagates the factory error; (d) `go build ./...` and `go test ./pkg/proxy/...` pass with zero net-new reds. T7 itself is executed in P5 and must pass before ship.
