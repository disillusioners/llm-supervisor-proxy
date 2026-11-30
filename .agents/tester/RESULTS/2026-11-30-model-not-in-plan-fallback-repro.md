# 2026-11-30 — REPRO: provider-side "model not in plan" 400 is NOT absorbed by the proxy's fallback

**Commission**: Emperor 2026-11-30 — "when error like this happen the proxy fallback logic active and the error shouldn't reach our side."
**Role**: reproduction / diagnosis only. NO production code touched. NO commit.
**Worktree**: `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-model-not-in-plan-fallback`
**Base**: `fix/model-not-in-plan-fallback` @ `9c8d2d3` (origin/latest) — clean tree at start.
**Artefact**: `pkg/proxy/model_not_in_plan_repro_test.go` (NEW, 805 lines, UNCOMMITTED — the ship-gate pin).

---

## 1. Verdict

**REPRODUCED — the bug is real, deterministic, and affects all four fallback mechanisms.**

A provider-side HTTP 400 whose body says the model is not in the provider's plan is
classified **client-attributable** by the proxy, so the fallback logic NEVER fires and the
upstream's own message reaches the ensemble verbatim. The ensemble's `execution_error`
was exactly this.

**The decision site is one line of data**: `pkg/proxy/cred_failover_class.go:175` —
`clientAttributableStatuses = map[int]bool{ 400: true, … }` — consumed by
`memberAdvanceBlocked` (`:190`, `:194`), which gates the advance at all three levels.

---

## 2. Exact trigger conditions

The upstream must answer **HTTP 400** (any body). Nothing else about the request matters —
not the provider type, not the model name, not the chain/group shape.

| # | Condition | Where it bites |
|---|-----------|----------------|
| 1 | upstream HTTP status **400** | `pkg/proxy/race_reason.go:226` → `fr.Class = reasonClassUpstream4xx`, `fr.Status = 400` |
| 2 | the failure is **not** limit-class and **not** upstream-auth | `classifyCredFailure` → `credFailoverNone` ⇒ `rotationEligible == false` (no credential rotation either) |
| 3 | ⇒ `clientAttributableStatuses[400] == true` | `pkg/proxy/cred_failover_class.go:175` |
| 4 | ⇒ `memberAdvanceBlocked(fr) == true` | `pkg/proxy/cred_failover_class.go:190-195` |
| 5 | ⇒ advance refused at **all three** levels | `race_coordinator.go:891` (model chain) · `handler.go:1367` (group member walk) · `handler_anthropic.go:808` (Anthropic lane) |
| 6 | ⇒ terminal message = `lastError.Error()` | `race_coordinator.go:1638` ⇒ `"openai: " + upstream message` |

**The "openai: " prefix is OURS**, not the upstream's: `providers.ProviderError.Error()`
(`pkg/providers/interface.go:192`) = `Provider + ": " + Message`, and the opencode-go
flavour is still an `OpenAIProvider` whose `Name()` is `"openai"`. This confirms the
incident string is produced by the proxy exactly as reproduced below.

### Why the upstream's message cannot be used as-is today
`classifyAttemptFailure` (`race_reason.go:176`) keeps only `Class`, `Status` and a
**sanitised, newline-flattened, 160-rune-capped** `Detail` (`sanitizeReasonDetail`,
`race_reason.go:453-480`). The raw `*providers.ProviderError` (with `.Message` and
`.ErrorCode`) IS in scope inside that function — that is the clean hook for a fix.
The incident message is 133 chars, so it does fit the 160-rune detail window, but
sniffing the flattened `Detail` is the fragile option.

---

## 3. Captured evidence (verbatim, from the repro run)

### 3.1 Non-stream chat — `/v1/chat/completions`, `stream:false`

Chain `[hy4-flash-free → hy4-fallback]`, entry model's upstream = 400 + the incident body.

Proxy log:
```
[RACE] Starting race coordinator with 2 models: [hy4-flash-free hy4-fallback]
[RACE] Spawning main request (id=0, model=hy4-flash-free, trigger=)
[DEBUG] Race attempt 0 calling internal provider: opencode-go (model=hy4-flash-free, baseURL=http://127.0.0.1:34609, credential_id=mnp-cred-go)
[RACE] Request 0 failed: reason=upstream_4xx status=400 detail="openai: Model hy4-flash-free isn't included in OpenCode Go. See the models it includes at https://opencode.ai/console/go."
[RACE] Latest request 0 failed: reason=upstream_4xx status=400 detail="…"; advance ended — no untried target or client-attributable failure; chain end, terminal
[RACE] All requests failed
```
Caller received: **HTTP 400**
```json
{"error":{"type":"invalid_request_error","message":"openai: Model hy4-flash-free isn't included in OpenCode Go.\nSee the models it includes at https://opencode.ai/console/go."}}
```
Upstream calls: failing = **1**, healthy fallback = **0**.

### 3.2 Stream chat — `stream:true`  ← **the incident shape**

Caller received: **HTTP 200**, `Content-Type: text/event-stream` — the error travelled
**INSIDE the 200 SSE stream** (the 2026-11-23 glm-5.3 shape):
```
: connected

data: {"error":{"type":"server_error","message":"openai: Model hy4-flash-free isn't included in OpenCode Go.\nSee the models it includes at https://opencode.ai/console/go."}}
```
Upstream calls: failing = **1**, healthy fallback = **0**.

### 3.3 Group member walk

Group `hy4-group` = default member `hy4-flash-free` + one `backup_only` member.
```
[grouplb] group=hy4-group conv=41fb187a…→member=hy4-flash-free newlyBound=true
[RACE] Starting race coordinator with 1 models: [hy4-flash-free]
[RACE] Latest request 0 failed: reason=upstream_4xx status=400 …; advance ended — … chain end, terminal
```
Caller received: **HTTP 400** with the same message. Backup member attempted = **0**
(the handler's `memberAdvanceBlocked(fr)` gate at `handler.go:1367` refused the re-entry).

### 3.4 Anthropic lane — `/v1/messages`

```
[DEBUG ANTHROPIC] Creating InternalHandler for model: hy4-flash-free
[DEBUG ANTHROPIC] Internal request failed: openai: Model hy4-flash-free isn't included in OpenCode Go.
[grouplb] anthropic request da39c4ef…: client-attributable failure (status=400) — failing fast, no further members
All models failed for Anthropic request
```
Caller received: **HTTP 400**
```json
{"type":"error","error":{"type":"invalid_request_error","message":"openai: Model hy4-flash-free isn't included in OpenCode Go.\nSee the models it includes at https://opencode.ai/console/go."}}
```

### 3.5 JSON-envelope variant

The same rejection delivered as an OpenAI-shaped JSON envelope
(`{"error":{"message":"…","type":"invalid_request_error","code":"model_not_in_plan"}}`)
behaves **identically** (400 → terminal). The v208 passthrough does surface the upstream's
own envelope keys to the caller:
```json
{"error":{"type":"invalid_request_error","message":"openai: Model hy4-flash-free isn't included in OpenCode Go.\nSee the models it includes at https://opencode.ai/console/go.","upstream_error_type":"invalid_request_error","upstream_error_code":"model_not_in_plan"}}
```
⇒ the upstream's `code` is a usable discriminator **when the upstream sends JSON**, but it
is **absent** in the plain-text variant — a fix keyed on the code alone would miss the
plain-text case.

---

## 4. Baseline matrix — the must-not-swallow neighbours (pinned on TODAY's code)

Classification table (unit level, `pkg/proxy/model_not_in_plan_repro_test.go:739`):

| failure | class | status | `memberAdvanceBlocked` | `rotationEligible` | `classifyCredFailure` | chain advances today? |
|---|---|---|---|---|---|---|
| 400 "model not in plan" | `upstream_4xx` | 400 | **true** | false | none | **NO** ← the defect |
| 400 "Invalid API parameter" | `upstream_4xx` | 400 | **true** | false | none | **NO** (correct — client's fault) |
| 401 auth | `auth` | 401 | false | **true** | none | **YES** |
| 402 quota | `upstream_4xx` | 402 | false | true | `quota_exceeded` | **YES** |
| 429 `insufficient_quota` | `rate_limit` | 429 | false | true | `rate_limit` | **YES** |
| 503 | `upstream_5xx` | 503 | false | false | none | YES (control) |

End-to-end baseline (two-candidate config → chain advances; one-candidate → error reaches caller):

| upstream | two candidates | caller outcome (2 cand.) | one candidate → caller |
|---|---|---|---|
| 400 "model not in plan" | **NO advance** | **HTTP 400**, upstream message verbatim | HTTP 400 + message verbatim |
| 400 "Invalid API parameter" | **NO advance** | **HTTP 400**, exactly 1 upstream call | HTTP 400 + message |
| 401 | advance | HTTP 200, fallback content | **HTTP 502** `server_error` + `upstream_error_type=authentication_error` |
| 402 | advance | HTTP 200, fallback content | **HTTP 502** + `upstream_error_code=2067` |
| 429 `insufficient_quota` | advance | HTTP 200, fallback content | **HTTP 429** `{"type":"rate_limit","code":"rate_limit","message":"All models rate limited"}` |
| 503 | advance | HTTP 200, fallback content | (control only) |

**Invariants the fix must preserve**
1. A malformed-request 400 ("Invalid API parameter", the 2026-11-23 glm-5.3 shape) stays
   client-attributable → **no** chain advance, **no** group advance, **no** pool thrash.
2. A 401 / 402 / 429 keep advancing exactly as today.
3. With **no** second candidate the error **must** still reach the caller (nothing to fall
   back to — the ensemble must see a genuine dead end).
4. The upstream's message must not be swallowed when there IS an alternative — it must be
   absorbed by the fallback, not merely re-labelled.

---

## 5. The minimal repro test the fix must turn green

**File (uncommitted, in the worktree):**
`pkg/proxy/model_not_in_plan_repro_test.go`

| test | today | must become |
|---|---|---|
| `TestRepro_ModelNotInPlan400_FallbackChain_NonStream` | **FAIL** | PASS — fallback fires, caller 200 |
| `TestRepro_ModelNotInPlan400_FallbackChain_Stream` | **FAIL** | PASS — fallback fires, caller 200 + content |
| `TestRepro_ModelNotInPlan400_GroupMemberFallback` | **FAIL** | PASS — the other member serves, caller 200 |
| `TestRepro_ModelNotInPlan400_AnthropicLane_FallbackChain` | **FAIL** | PASS — fallback fires on `/v1/messages` |
| `TestRepro_ModelNotInPlan400_JSONEnvelopeVariant` | **FAIL** | PASS — same for the JSON body shape |
| `TestControl_GroupBackupMemberIsReachable_OnAdvanceEligibleFailure` | PASS | PASS (anti-vacuity: the backup member IS reachable) |
| `TestControl_ChainFallbackIsReachable_OnAdvanceEligibleFailure` | PASS | PASS (anti-vacuity) |
| `TestControl_AnthropicLaneFallbackIsReachable_OnAdvanceEligibleFailure` | PASS | PASS (anti-vacuity) |
| `TestBaseline_ModelNotInPlan400_SingleCandidate_ErrorReachesCaller` | PASS | PASS (must stay green) |
| `TestBaseline_MalformedRequest400_ClientAttributable_StillFailsFast` | PASS | PASS (must stay green) |
| `TestBaseline_MalformedRequest400_Group_FailsFast` | PASS | PASS (must stay green) |
| `TestBaseline_NonClientAttributableFailures_AdvanceTheChain` | PASS | PASS (must stay green) |
| `TestBaseline_NonClientAttributableFailures_SingleCandidate_ReachCaller` | PASS | PASS (must stay green) |
| `TestBaseline_ClassificationTable_AdvanceVsTerminal` | PASS | PASS — **will need updating**: the `model_not_in_plan_400` row's `advanceBlocked` flips to `false` when the fix lands |

The three `TestControl_*` tests are the **anti-vacuity guards**: with an advance-eligible
503 the same chain/group/Anthropic shapes DO reach the fallback today, so the RED tests are
satisfiable by a correct fix and are not false reds caused by an unreachable candidate.

### Harness properties (important for the fix author)
- **REAL** SQLite DB + REAL `ModelsManager` + REAL `Handler` + REAL providers
  (the `newProviderClient` stub is NOT used) ⇒ the `*providers.ProviderError` the
  classification sees is exactly the production one.
- The failing credential's provider type is **`opencode-go`** (the incident's provider);
  the healthy candidate uses a second credential on a second model.
- **HOME + XDG_CONFIG_HOME quarantined per test** before the config manager is built —
  the documented trap (`config.Load()` create-if-absent rewriting the operator's
  `~/.config/llm-supervisor-proxy/config.json` with the ambient PORT).
  **PROVEN**: the real file's md5 was byte-identical before and after the full
  `pkg/proxy` run (`5234b6264278a9cd91a37a8c7afbdd81`).
- The proxy's server log is captured per test — the `advance ended — … client-attributable
  failure; chain end, terminal` line is the direct evidence of the decision site.

---

## 6. Regression runs

| run | scope | result |
|---|---|---|
| A | `go test ./pkg/proxy/ -run 'TestRepro_' -count=1 -v` | 4/4 RED as designed (5th added later) |
| B | `go test ./pkg/proxy/ -run 'TestBaseline_\|TestControl_' -count=1 -v` | **all PASS** |
| C | `go test ./pkg/proxy/ -run 'TestRepro_\|TestBaseline_\|TestControl_' -count=2` | deterministic: the same 5 RED, everything else green both rounds |
| D | `go test ./pkg/proxy/ -count=1 -timeout 240s` (full package, WITH the repro file) | 156.590s — **only** the 5 intended RED failures |
| E | same, WITHOUT the repro file (baseline) | 151.903s — **EXIT=0, fully green** |
| F | `go vet ./pkg/proxy/` | clean |
| G | `gofmt -l` | clean (file formatted) |

Run D (first attempt, 161.768s) additionally showed `TestRealStreaming_FirstByteTiming_AllPaths`
failing with `AnthropicTranslation: upstream never recorded done (test fixture error)` — a
**load-sensitive timing flake**, reproduced neither in isolation (3/3 PASS) nor in run D's
repeat (run 2 = 156.590s, green apart from the 5 RED). The baseline run E proves the
package is green without the new file. **No regression attributable to the repro file.**

---

## 7. Notes for the fix author (not a fix — just the seams)

1. **The one-line cause** is `clientAttributableStatuses[400]` (`cred_failover_class.go:175`).
   Flipping it wholesale would break the malformed-request invariant (baseline test
   `TestBaseline_MalformedRequest400_ClientAttributable_StillFailsFast`).
2. The discriminating signal is **the upstream's message/body**, not the status. Two
   discriminators are available:
   - `*providers.ProviderError.Message` (full upstream text) — available at
     `classifyAttemptFailure` (`race_reason.go:176`) where the raw error is in scope;
   - `*providers.ProviderError.ErrorCode` — available **only** when the upstream sends a
     JSON envelope (the plain-text variant carries none).
3. A **new `reasonClass`** (e.g. `model_not_in_plan`) is the vocabulary-consistent shape:
   `race_reason.go` owns the class vocabulary, `appendReasonFields` is the sole key-order
   authority, and `memberAdvanceBlocked` is the sole consumer that must learn about it.
   Beware: `reasonClass*` values are part of the operator-facing/log/event surface.
4. The **three** advance gates must be updated together, or the fix will work on one lane
   and silently fail on the others:
   `race_coordinator.go:891` (model chain) · `handler.go:1367` (group member walk) ·
   `handler_anthropic.go:808` (Anthropic lane). Note the Anthropic lane classifies via
   `classifyAnthropicFailure` (`handler_anthropic.go:3096`), a **separate** classifier
   that also has to learn the new class — it currently only sees `arc.lastStatusCode`
   and the raw body.
5. The Anthropic lane's `arc.lastError` is the **raw upstream body** (not the
   `ProviderError`), so a message-sniffing fix needs the body there, not `err.Error()`.
6. Nothing in the tree today recognises "model not in plan" vocabulary — grep for
   `not included|isn't included|not_in_plan` in `pkg/` returns **zero** production hits.
   The closest existing precedent for body-vocabulary sniffing is
   `isAnthropicRateLimit` (`handler_anthropic.go:2860`).
7. `rotationEligible` (`cred_failover_class.go:162`) is a **separate** predicate — the
   fix does NOT need to touch it (a provider-side plan rejection is not a credential
   fault; the credential is fine, the MODEL is not in the plan).

---

## 8. Housekeeping

- **Nothing committed.** `git status --porcelain` = `?? pkg/proxy/model_not_in_plan_repro_test.go`
  only. HEAD still `9c8d2d3`. No production code touched (no edits outside the new file).
- **PACKS.md registration is PENDING** for the ship gate. The pack is inline (no script):
  `timeout 300 go test ./pkg/proxy/ -run 'TestRepro_ModelNotInPlan|TestBaseline_ModelNotInPlan|TestBaseline_MalformedRequest400|TestBaseline_NonClientAttributable|TestBaseline_ClassificationTable|TestControl_' -count=1 -timeout 240s`
  (14 tests, ~5s).
- Go toolchain: cached Go 1.26 + `GOTOOLCHAIN=local`; `GOPATH`/`GOMODCACHE`/`GOCACHE`
  pinned to the real ones (overriding HOME alone relocates the caches — PACKS.md note).
