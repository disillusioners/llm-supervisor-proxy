# 2026-11-30 — A status→policy map IS a classifier: the model-not-in-plan 400

**Context**: the 2026-11-30 OpenCode Go incident. A provider-side HTTP 400 ("Model hy4-flash-free
isn't included in OpenCode Go.") killed an ensemble worker twice because the proxy's fallback
never fired. Fix: an ADVANCE-only carve-out for that 400 flavour. Gate:
`RESULTS/2026-11-30-model-not-in-plan-fallback-shipgate.md`.

---

## 1. The root cause was one line of DATA, not logic

```go
var clientAttributableStatuses = map[int]bool{ 400: true, 413: true, 415: true, 422: true }
```

`memberAdvanceBlocked` consumed that map as if "400" meant one thing. It does not: **400 is
overloaded** — it is the client's malformed-request status AND the provider's
entitlement-rejection status AND the provider's plan-rejection status. A status→policy map
therefore silently makes a *semantic* decision (whose fault is it?) from a *syntactic* signal
(the number).

**Durable rule**: when a status code is overloaded across fault domains, the status map must
carry an escape hatch decided by BODY VOCABULARY, and the escape hatch must be a named class
(here `reasonClassModelNotInPlan`) so the operator-facing log/event vocabulary says what
actually happened instead of collapsing into `upstream_4xx`.

## 2. The contraction trap — substring matchers over natural language

`"isn't included in"` does **not** contain `"is not included in"`, and the reverse is also false.
A single-marker list would have matched only half the family, silently.

**Durable rule**: any natural-language marker list must (a) enumerate spelling variants
explicitly, and (b) carry a test that asserts the variants are NOT substrings of one another —
that assertion is what stops a future "simplification" from deleting a variant as "redundant".
The developer's `TestMemberAdvance_ModelNotInPlan400_BothContractionsMatch` does exactly this.

## 3. Sniff the RAW error, never the classified `Detail`

`failureReason.Detail` is **newline-flattened, secret-redacted and 160-rune-capped**
(`race_reason.go` `sanitizeReasonDetail`). It is a LOG field, not a data field. A body-sniffing
fix must read `*providers.ProviderError.Message` (always present) or `.ErrorCode` (present only
for JSON envelopes) at the classification site where the raw error is still in scope.

Corollary: **the Anthropic lane stores a different shape** (`arc.lastError []byte` — the raw
body, not a `ProviderError`), so a message-sniffing fix needs a SECOND adapter there. That is
why the fix ships `isModelNotInPlanRejection` (error adapter) AND `isModelNotInPlanBytes`
(bytes adapter). A single-adapter fix would have repaired the OpenAI lane and silently left
`/v1/messages` broken.

## 4. Three gates, one predicate — update them together or fix one lane only

The advance decision is made at THREE sites, and a carve-out in the shared predicate is what
keeps them consistent:

| site | lane | classifier |
|---|---|---|
| `race_coordinator.go` `hasAdvance && !memberAdvanceBlocked(failReason)` | model fallback chain | `classifyAttemptFailure` (error) |
| `handler.go` `!memberAdvanceBlocked(fr) && tryGroupReentry(rc)` | group member walk | `classifyAttemptFailure` (error) |
| `handler_anthropic.go` `memberAdvanceBlocked(classifyAnthropicFailure(arc))` | `/v1/messages` | **`classifyAnthropicFailure` (status + raw body)** |

The third is a SEPARATE classifier that must learn the new class independently. Any future
"this status should advance" change must be tested against all three lanes — my repro suite
pins exactly those three plus the JSON-envelope variant.

## 5. Prove a carve-out BOTH ways (the reusable technique)

A carve-out fix has two failure modes, and each needs its own mutation:

- **Too weak / not load-bearing** → disable the carve-out → the positive pins must go RED.
- **Too broad / an amnesty** → widen it to the whole family → the NEIGHBOUR's negative pins
  must go RED.

Both mutations here were single-hunk scratch edits, md5-verified before/after restore. Doing
only the first proves the code is reachable; only the second proves it is *narrow*. The second
is the one that catches the real regression risk (swallowing genuine client errors).

## 6. Anti-vacuity controls for "fallback should have fired"

A test asserting "the fallback fired" can be green for the wrong reason if the fallback is
unreachable. Every positive pin here is paired with a `TestControl_*` that runs the SAME shape
with an **advance-eligible 503** and asserts the fallback IS reached today. If a control ever
goes red, the positive pin is a false red (unreachable candidate), not a product defect.

## 7. Environment: the HOME-quarantine recipe leaks a module cache per run

`HOME=$(mktemp -d)` **without** pinning `GOPATH`/`GOMODCACHE`/`GOCACHE` makes Go re-download
~477M of module cache into `$HOME/go/pkg/mod`. 251 such dirs (~21G) filled the VM disk during
this gate and broke a `go test` link step. The PACKS.md note already says "pin them — overriding
HOME alone relocates the caches"; nothing enforces it. Reported as a critical resource anomaly.
**Durable rule**: the quarantine recipe is a 4-variable set (`HOME`, `XDG_CONFIG_HOME`,
`GOPATH`+`GOMODCACHE`+`GOCACHE`), never just `HOME`.
