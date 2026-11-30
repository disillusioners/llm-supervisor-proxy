# 2026-11-30 — FINAL SHIP GATE: model-not-in-plan fallback fix

**Branch**: `fix/model-not-in-plan-fallback` @ base `9c8d2d3` (origin/latest) + the UNCOMMITTED fix
**Worktree**: `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-model-not-in-plan-fallback`
**Verdict**: **PASS** — 26/26 pins green, both mutation directions fire, `make test` zero new failures.
**Tester-owned**: `pkg/proxy/model_not_in_plan_repro_test.go` + `.agents/tester/*` (5 paths, all shipping per leader decision).
**No production code touched** except the two scratch mutations below, both restored and md5-proven.

---

## 1. Verdict

| gate | result |
|---|---|
| **Full `pkg/proxy` on the FINAL tree** | ✅ `ok 159.352s` — **670 top-level PASS / 0 FAIL**, 557 subtests PASS / 0 FAIL, 9 pre-existing SKIP |
| **`make test` on the FINAL tree** | ✅ **41 pkg `ok` / 1 `FAIL` (pkg/mcp only) / 4 no-test-files** — zero new failures |
| **Mutation 1** (carve-out disabled) | ✅ **14 top-level + 3 subtests FAIL**, incl. the new passthrough pin — restore md5-verified |
| **Mutation 2a** (phrase gate dropped → any 400) | ✅ **8 top-level + 8 subtests FAIL** (all malformed-400 negative pins) — restore md5-verified |
| **Mutation 2b** (status AND-gate dropped) | ✅ **2 top-level + 6 subtests FAIL** (all six `phrase_at_*` rows incl. the three new ones) — restore md5-verified |
| **Pack, verbatim as registered** | ✅ **26 top-level PASS / 0 FAIL**, 26 subtests PASS, `ok 10.449s`, EXIT=0 |
| **Manifest** | ✅ EXACTLY **13 paths**, no `go.mod`/`go.sum`, HEAD unchanged `9c8d2d3`, nothing committed |

---

## 2. Final production state (verified, not trusted)

| file | md5 | note |
|---|---|---|
| `pkg/proxy/cred_failover_class.go` | `2d55e516248627e3fd322c529db1e2cf` | FINAL (approved `a71e0c0d…` + ONE comment sentence) |
| `pkg/proxy/race_reason.go` | `642b9ae91313db717969baa1af8d6e68` | unchanged from review |
| `pkg/proxy/handler_anthropic.go` | `3feb57c9ebea1b4bfed5b3cff257593b` | unchanged from review |

**The comment-only delta is PROVEN, not assumed.** Diffing the reviewer-approved copy
(`a71e0c0d…`, retained from the prior gate) against the FINAL file yields exactly **one hunk**:

```diff
176c176,178
< // CLIENT payload, not the member's health. (401/403 deliberately
---
> // CLIENT payload, not the member's health. (EXCEPTION: the provider-side
> // model-not-in-plan 400 is member-dependent — see isModelNotInPlanBody
> // and the memberAdvanceBlocked short-circuit.) (401/403 deliberately
```

And `git diff -- pkg/proxy/cred_failover_class.go` contains **exactly 35 non-comment `+` lines**
(verified by filtering `^\+` then dropping `^\+\+\+`, `^\+\s*//`, `^\+\s*$`) — all of them the
known fix logic (2 imports, the 3-line carve-out, the markers var, the three helpers), **no new
logic**. 40 comment-only `+` lines.

---

## 3. Full `pkg/proxy` on the FINAL tree (Task 1)

`go test ./pkg/proxy -count=1 -timeout 600s -v` → **EXIT=0**, `ok 159.352s`.

```
top-level PASS: 670     top-level FAIL: 0
subtest    PASS: 557     subtest    FAIL: 0
SKIP: 9 (pre-existing)
```

**My oracle — 14/14 PASS**
```
TestRepro_ModelNotInPlan400_FallbackChain_NonStream      TestControl_GroupBackupMemberIsReachable_OnAdvanceEligibleFailure
TestRepro_ModelNotInPlan400_FallbackChain_Stream         TestControl_ChainFallbackIsReachable_OnAdvanceEligibleFailure
TestRepro_ModelNotInPlan400_GroupMemberFallback          TestControl_AnthropicLaneFallbackIsReachable_OnAdvanceEligibleFailure
TestRepro_ModelNotInPlan400_AnthropicLane_FallbackChain  TestBaseline_ModelNotInPlan400_SingleCandidate_ErrorReachesCaller
TestRepro_ModelNotInPlan400_JSONEnvelopeVariant          TestBaseline_MalformedRequest400_ClientAttributable_StillFailsFast
                                                          TestBaseline_MalformedRequest400_Group_FailsFast
                                                          TestBaseline_NonClientAttributableFailures_AdvanceTheChain
                                                          TestBaseline_NonClientAttributableFailures_SingleCandidate_ReachCaller
                                                          TestBaseline_ClassificationTable_AdvanceVsTerminal
```

**Developer's pins — 12/12 top-level PASS**, including the two NEW Anthropic tests and the
`TestClassifyAttemptFailure_ModelNotInPlan400_IsItsOwnClass` pin:
```
TestMemberAdvance_ModelNotInPlan400_BothContractionsMatch
TestMemberAdvance_NotInPlanPredicate_NonMatchFamily            (11 rows, all PASS)
TestMemberAdvance_NotInPlanBytes_AdapterAgreesWithErrorAdapter
TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_Chain
TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_Stream
TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_GroupMemberWalk
TestMemberAdvance_Malformed400_StillFailsFast_Chain
TestAnthropicLane_ModelNotInPlan400_AdvancesToNextCandidate
TestAnthropicLane_Malformed400_StillFailsFast
TestAnthropicLane_ModelNotInPlan400_PassthroughRawBody_AdvancesToNextCandidate   ← NEW
TestAnthropicLane_NotInPlanBytes_RawBodyRows                                    ← NEW
TestClassifyAttemptFailure_ModelNotInPlan400_IsItsOwnClass
```
**NonMatchFamily is now 11 rows** — the three new ones all PASS:
`phrase_at_403`→auth, `phrase_at_409`→conflict, `phrase_at_503`→upstream_5xx
(alongside the existing `phrase_at_401/402/429` and the five 400 non-match rows).

---

## 4. `make test` on the FINAL tree (Task 2)

`timeout 1500 make test` → **EXIT=2** (make's recipe-failure code).

```
41 × ok    1 × FAIL (pkg/mcp only)    4 × [no test files]
pkg/proxy ok 163.013s
```

**The only 2 failing tests** — the pre-existing QUARANTINE row-11 pair, exact signature:
```
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked (1.98s)
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked (0.75s)
    handlers_api_test.go:1864: Error should mention redirect rejection, got: Unexpected response: status=403, content-type=text/plain; charset=utf-8
    handlers_api_test.go:1904: Error should mention redirect rejection, got: Unexpected status: 403
```
Branch-orthogonal: ZERO `pkg/mcp` files in this commission's diff.

**All import guards + the census gate PASSED** (the recipe reached `go test ./...`):
```
>> import guard: pkg/imggen must not import pkg/proxy (Amendment 9)
>> import guard: pkg/decision must not import pkg/proxy (Decision Models commission / §3.5)
>> import guard: pkg/decision must not import pkg/imggen (…transitive-closure improvement…)
>> import guard: pkg/oauth2 must not import pkg/proxy / pkg/ui / pkg/store (internal-oauth2)
>> import guard: pkg/ui must not import pkg/oauth2 (internal-oauth2 seam B1)
>> import guard: pkg/identity must not import ANY repo package (internal-oauth2 leaf, plan §5.8)
>> census anti-drift gate: registered mux patterns vs pkg/oauth2/middleware_test.go (BLK-4)
>> census gate: registered=44 census-paths=45 — OK
```
**ZERO NEW FAILURES.**

---

## 5. Mutation proof 1 — carve-out DISABLED (Task 3)

Scratch edit in `memberAdvanceBlocked`: commented out the 3-line
`if fr.Class == reasonClassModelNotInPlan { return false }` block → the class falls through to
`clientAttributableStatuses[400] = true` (the pre-fix behaviour).

| md5 | value |
|---|---|
| before | `2d55e516248627e3fd322c529db1e2cf` |
| mutated | `8ca783c2e366666e83acbd5803c525fa` |
| **after restore** | **`2d55e516248627e3fd322c529db1e2cf`** — `cmp` **byte-identical** to the pre-mutation copy |

**Failing — 14 top-level + 3 subtests (EXIT=1):**
```
--- FAIL: TestRepro_ModelNotInPlan400_FallbackChain_NonStream (0.45s)
--- FAIL: TestRepro_ModelNotInPlan400_FallbackChain_Stream (0.41s)
--- FAIL: TestRepro_ModelNotInPlan400_GroupMemberFallback (0.41s)
--- FAIL: TestRepro_ModelNotInPlan400_AnthropicLane_FallbackChain (0.30s)
--- FAIL: TestRepro_ModelNotInPlan400_JSONEnvelopeVariant (0.40s)
--- FAIL: TestBaseline_ClassificationTable_AdvanceVsTerminal (0.00s)
    --- FAIL: TestBaseline_ClassificationTable_AdvanceVsTerminal/model_not_in_plan_400 (0.00s)
--- FAIL: TestMemberAdvance_ModelNotInPlan400_BothContractionsMatch (0.00s)
    --- FAIL: …/isn't_included_in, …/is_not_included_in
--- FAIL: TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_Chain (0.42s)
--- FAIL: TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_Stream (0.39s)
--- FAIL: TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_GroupMemberWalk (0.40s)
--- FAIL: TestAnthropicLane_ModelNotInPlan400_AdvancesToNextCandidate (0.29s)
--- FAIL: TestAnthropicLane_ModelNotInPlan400_PassthroughRawBody_AdvancesToNextCandidate (0.29s)   ← the NEW pin
--- FAIL: TestAnthropicLane_NotInPlanBytes_RawBodyRows (0.00s)                                     ← the NEW pin
--- FAIL: TestClassifyAttemptFailure_ModelNotInPlan400_IsItsOwnClass (0.00s)
```
**The carve-out line is LOAD-BEARING for every positive pin, including both new ones.**
(12 top-level stayed green — the 3 `TestControl_*` 503-shaped guards and the predicate-only pins,
which correctly do not depend on the advance decision.)

---

## 6. Mutation proof 2 — the predicate's TWO gates, proven separately (Task 4)

`isModelNotInPlanBody` is an AND of two gates — `status == 400` AND `phrase present`. Each gate
needs its own mutation, and the two runs below cover **both** conjuncts. (A single "any 400"
mutation cannot reach the three new `phrase_at_*` rows — they are non-400 by construction.)

### 6a. Phrase gate DROPPED → any 400 matches

| md5 | value |
|---|---|
| before | `2d55e516248627e3fd322c529db1e2cf` |
| mutated | `0c9252c6b213ca0ebd061575f6f63eee` |
| **after restore** | **`2d55e516248627e3fd322c529db1e2cf`** — `cmp` **byte-identical** |

**Failing — 8 top-level + 8 subtests (EXIT=1):**
```
--- FAIL: TestBaseline_MalformedRequest400_ClientAttributable_StillFailsFast (0.55s)
--- FAIL: TestBaseline_MalformedRequest400_Group_FailsFast (0.52s)
--- FAIL: TestBaseline_ClassificationTable_AdvanceVsTerminal (0.00s)
    --- FAIL: TestBaseline_ClassificationTable_AdvanceVsTerminal/malformed_request_400 (0.00s)
--- FAIL: TestMemberAdvance_NotInPlanPredicate_NonMatchFamily (0.00s)
    --- FAIL: …/malformed_400, …/stub_exhaust_400, …/plan_unavailable_400,
    --- FAIL: …/missing_parameter_400, …/empty_400
--- FAIL: TestMemberAdvance_Malformed400_StillFailsFast_Chain (0.49s)
--- FAIL: TestAnthropicLane_Malformed400_StillFailsFast (0.30s)
--- FAIL: TestMemberAdvance_ModelNotInPlan400_BothContractionsMatch (0.00s)
    --- FAIL: …/isn't_included_in, …/is_not_included_in   (asserts empty-400 must NOT match)
--- FAIL: TestClassifyAttemptFailure_ModelNotInPlan400_IsItsOwnClass (0.00s)
```
⇒ **the malformed-request 400 (the 2026-11-23 glm-5.3 shape) is still a hard boundary; the
carve-out is not a 400 amnesty.**

### 6b. Status AND-gate DROPPED → the phrase matches at ANY status

| md5 | value |
|---|---|
| before | `2d55e516248627e3fd322c529db1e2cf` |
| mutated | `7b1ba5ee4362cae95935ab68df1f4819` |
| **after restore** | **`2d55e516248627e3fd322c529db1e2cf`** — `cmp` **byte-identical** |

**Failing — 2 top-level + 6 subtests (EXIT=1):**
```
--- FAIL: TestMemberAdvance_NotInPlanPredicate_NonMatchFamily (0.00s)
    --- FAIL: …/phrase_at_401 (0.00s)
    --- FAIL: …/phrase_at_402 (0.00s)
    --- FAIL: …/phrase_at_429 (0.00s)
    --- FAIL: …/phrase_at_403 (0.00s)   ← NEW row
    --- FAIL: …/phrase_at_409 (0.00s)   ← NEW row
    --- FAIL: …/phrase_at_503 (0.00s)   ← NEW row
--- FAIL: TestAnthropicLane_NotInPlanBytes_RawBodyRows (0.00s)   (its non-400 rows)
```
⇒ **the status AND-gate is load-bearing: the same phrase at 401/402/403/409/429/503 keeps its own
class. All three new rows are sensitive, not vacuous.**

*Note: the first attempt at 6b dropped the only `net/http` reference and failed to compile
(`"net/http" imported and not used`); re-done with `_ = http.StatusBadRequest` / `_ = status`
placeholders so the mutation isolates exactly the status gate.*

---

## 7. Pack registration — extended to cover EVERY pin (Task 6)

`.agents/tester/PACKS.md`, row **`model_not_in_plan_fallback_repro`** (Unit Test Packs). The regex
was extended from my 3 prefixes to all 6, so the registered pack now covers the developer's pins too:

```
timeout 300 go test ./pkg/proxy \
  -run '^(TestRepro_ModelNotInPlan400_|TestControl_|TestBaseline_|TestMemberAdvance_|TestAnthropicLane_|TestClassifyAttemptFailure_ModelNotInPlan400)' \
  -v -count=1 -timeout 240s
```

**Prefix uniqueness re-confirmed** (each prefix → its owning file(s), all within the 5 fix files):

| prefix | file(s) |
|---|---|
| `TestRepro_ModelNotInPlan400_` | `model_not_in_plan_repro_test.go` |
| `TestControl_` | `model_not_in_plan_repro_test.go` |
| `TestBaseline_` | `model_not_in_plan_repro_test.go` |
| `TestMemberAdvance_` | `cred_failover_layered_test.go`, `group_fallback_part2_test.go` |
| `TestAnthropicLane_` | `handler_anthropic_part2_test.go` |
| `TestClassifyAttemptFailure_ModelNotInPlan400` | `race_reason_test.go` |

**Run VERBATIM as registered → EXIT=0, `ok 10.449s`, 26 top-level PASS / 0 FAIL, 26 subtests PASS / 0 FAIL.**
(26 = my 14 + the developer's 12.)

---

## 8. Manifest + hash pins (Task 5)

`git status --porcelain` — **EXACTLY 13 paths**, `go.mod`/`go.sum` clean, HEAD `9c8d2d3`, nothing committed:

```
 M .agents/tester/PACKS.md                                       tester
 M .agents/tester/QUARANTINE.md                                  tester
 M pkg/proxy/cred_failover_class.go                              dev — production
 M pkg/proxy/cred_failover_layered_test.go                       dev — pin
 M pkg/proxy/group_fallback_part2_test.go                        dev — pin
 M pkg/proxy/handler_anthropic.go                                dev — production
 M pkg/proxy/handler_anthropic_part2_test.go                     dev — pin
 M pkg/proxy/race_reason.go                                      dev — production
 M pkg/proxy/race_reason_test.go                                 dev — pin
?? .agents/tester/LESSONS/2026-11-30-status-map-as-classifier.md           tester
?? .agents/tester/RESULTS/2026-11-30-model-not-in-plan-fallback-repro.md   tester (pre-fix evidence — SHIPPING per leader)
?? .agents/tester/RESULTS/2026-11-30-model-not-in-plan-fallback-shipgate.md tester (this file)
?? pkg/proxy/model_not_in_plan_repro_test.go                               tester (the oracle)
```
7 dev-modified (3 production + 4 pins) + 5 tester `.agents/tester/` paths + 1 tester test file = **13**.
Zero other production files. Zero `go.mod`/`go.sum`.

**Hash pins (the reviewed-state pin for the ship record):**

| what | value |
|---|---|
| tracked diff — `git diff -- pkg/proxy \| sha256sum` | `d3bb50cd5c0f37391846710a752412121865054d9581c03c5ca4d99f1fcd4d29` |
| untracked oracle — `sha256sum pkg/proxy/model_not_in_plan_repro_test.go` | `8d4640d60ab6d82051085349c82c9a7eb86ebb2cdba8b1140477a12f044cac28` |

---

## 9. Environment: disk pre-flight + HOME quarantine (mandatory recipe)

**Recipe used for EVERY run** (no `-mod=mod`, `GOFLAGS` unset):
```
REAL_HOME=/home/nea; export HOME=$(mktemp -d)
export PATH="$REAL_HOME/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOPATH=$REAL_HOME/go GOMODCACHE=$REAL_HOME/go/pkg/mod GOCACHE=$REAL_HOME/.cache/go-build
export GOPROXY=off GOTOOLCHAIN=local; unset GOFLAGS
```

**Disk pre-flight (the 21G incident):**

| | free | use |
|---|---|---|
| **before** | **828M** | 100% |
| **after** removing 54 stale quarantine-home dirs | **18G** | 93% |

Cleanup was **scoped**, not a blind sweep: only `/tmp/tmp.*` dirs matching the quarantine-home
signature (a `go/` or `.config/` subdir), age ≥ 10 min, and **not referenced by any process's
`HOME` or `cwd`** (verified by scanning `/proc/*/environ` + `/proc/*/cwd` — 0 hits). The **202
other** `/tmp/tmp.*` dirs (other agents' arbitrary scratch — repo checkouts, `.out` files) were
**NOT touched**. Module-cache files are mode 0444, so a `chmod -R u+w` pass preceded the `rm`.
**0 residual errors, 0 quarantine homes remaining.**

**HOME quarantine proven**: the operator's real `~/.config/llm-supervisor-proxy/config.json` md5
was `5234b6264278a9cd91a37a8c7afbdd81` **before and after** every final run (full package, both
mutations, the pack, and `make test`).

---

## 10. Production defects spotted (report only — nothing fixed)

**None blocking.** Unchanged from the prior gate, restated for the record:

1. **The plain-text body variant carries no upstream `code`**, so the discriminator is purely the
   message substring. If OpenCode Go rewords the rejection, the carve-out silently stops matching
   and the original defect returns. `notInPlanMarkers` is a package-level var — **not
   operator-tunable**. Post-ship hardening candidates: a live-phrasing canary, or a config-owned
   marker list.
2. **`isModelNotInPlanBytes` copies the body via `string([]byte)`** per classification call — not
   hot (once per failed attempt); noted for completeness only.
3. **`pkg/decision` / `pkg/imggen` mirror lanes DEFERRED** per the leader ruling — a
   model-not-in-plan 400 there would still fail fast. Correctly out of scope; recorded so it is
   not mistaken for an oversight.
4. **New, minor:** the Anthropic-lane classifier (`classifyAnthropicFailure`) and the OpenAI-lane
   classifier (`classifyAttemptFailure`) are two independent implementations of the same
   status→class table, and both had to learn the new class separately. They are now pinned by
   `TestAnthropicLane_NotInPlanBytes_RawBodyRows` + the 11-row NonMatchFamily table, so drift is
   caught — but a future status→class change must still be made in **both** places.

---

## 11. Sign-off

**VERDICT: PASS.** The fix is behaviourally correct on all four fallback mechanisms, the
must-not-swallow neighbours are provably unchanged (row-by-row matrix diff in
`RESULTS/2026-11-30-model-not-in-plan-fallback-repro.md` §4 vs this file §3–6), both mutation
directions fire on the FINAL tree, and the full `make test` gate shows zero new failures.

**Nothing committed — the giter commits.** HEAD `9c8d2d3`.
