# Phase 3: Verification — Leg A (mocked) + Leg B (real dev), Reported Separately

**Commission:** wi-ac82df5d · **Worktree:** `…-wt-responses-api-adapter`
**Sources:** `research-backend-binding.md` (BB), `research-provider-reasoning.md` (PR), `research-frontend.md` (FE), `.agents/tester/phase2-gate.sh`. AC rows referenced from `requirements.md` (sibling worker; AC matrix incl. REAL-1..REAL-7). **ADDENDUM 2 rule 7 is binding: the two legs are reported SEPARATELY and never conflated.**

> **Fence:** this phase runs no live-store config writes, no paid spend, no primary deploy. Leg B uses an isolated dev store and a COPY of a credential; secret values are never echoed.

---

## Objective

Prove the feature on two independent evidence legs: **Leg A** full mocked `/v1/responses` coverage + the hermetic gate; **Leg B** a bounded real-upstream dev run that establishes wire behaviour (or, if the upstream does not serve `/v1/responses`, proves the parity/baseline leg and says so plainly). Also prepare the rollback anchor.

---

## LEG A — Mocked `/v1/responses` suite + full gate

### A1. Mocked Go suite (full AC backend coverage)
Run the Phase-1 provider tests plus the gate's full suite. The mock upstream is `httptest` returning canned Responses JSON / scripted Responses SSE; assertions are on the **outbound request body** (imagegen forced-field lesson) and on translated output.

| Check | Where | AC |
|-------|-------|----|
| Request-shape goldens (`store:false`, include, tool flatten, reasoning ordering, strip `n`/`logprobs`/`stream_options`, no `previous_response_id`) | `pkg/providers/responses_request_test.go` | SC7 |
| Non-stream → CC JSON | `responses_nonstream_test.go` | SC3 |
| SSE golden incl. tool loop + reasoning + encrypted replay | `responses_stream_test.go` | SC4 |
| Errors 400/413/429/500 + in-stream `response.failed` | `responses_error_test.go` | SC5 |
| Usage incl. details-drop | `responses_usage_test.go` | SC6 |

### A2. FE suite (from `pkg/ui/frontend`)
vitest (`ApiTypeRadioGroup`, `ModelForm.apiType*`, `ModelsTab.apiType`) + `npx tsc --noEmit` exact parity (Phase 2 exit criteria).

### A3. Byte-for-byte regression pin + existing parities
- **New pin:** `api_type` **absent** vs **`chat_completions`** produce **identical outbound bytes** on the primary path and on a plain chat secondary (marshaled request bodies `==`). Proves SC2.
- **Existing golden/parity pins stay green:** `real_streaming_golden_test.go`, `real_streaming_parity_test.go`, `real_streaming_firstbyte_test.go` (buffer→relay parity — the right place for SSE-shape pins, PR §10 line 219); `upstream_error_observability_test.go` P1-P5 (PR §7 line 164); `model_not_in_plan_repro_test.go` (`:51-55`, `:733-796`); `interface_test.go` CC round-trip (`:16`) + D2 pin (`:159`); quota vocabulary pin (`interface_quota_test.go`).

### A4. Full hermetic gate — `.agents/tester/phase2-gate.sh <worktree>`
Pass the **responses-api-adapter worktree** as `GATE_TREE` (default at `fe §8 line 116` points elsewhere). Hermetic preamble (FE §8 lines 118): pinned go1.26 toolchain on PATH with `GOTOOLCHAIN=local`, `GOPROXY=off`, `unset DATABASE_URL`, `unset PORT` (PORT=9797 leaks from the daemon env), quarantined `HOME` via mktemp (go test without it rewrites `~/.config/llm-supervisor-proxy/config.json` — POK).
Steps (FE §8 lines 119-127):
1. `go build -o /tmp/phase2-cmd ./cmd` (real entry — root `test_load.go` is a stub).
2. `go vet ./...`.
3. `go test -count=1 -timeout 240s ./...` (single full suite; expected-fail set = quarantined mcp pair).
4. ★ vitest `( cd pkg/ui/frontend && timeout 300 npx vitest run )`.
5. ★ tsc `npx tsc --noEmit` EXPECT exit 2; verdict = EXACT parity with `tsc-baseline.txt` in the tested tree.
6. `make test`.
7. ★ build determinism: `git archive HEAD → /tmp` scratch, node_modules symlinked, `npm run build` twice, sha256 manifests of `pkg/ui/static` diffed; GATE_TREE `pkg/ui/static` NEVER dirtied.

**Leg A pass criteria:** steps 1-7 all pass; the new pins + existing parities green.

---

## LEG B — REAL upstream dev leg (ADDENDUM 2; bounded; separate report)

> **Owner:** devops/tester on the **EXPERT** team (llmproxy routes to agent_id=leader). **Credential hygiene hard constraints** apply to every step.

### B1. Isolated dev store (NEVER the user's real DB)
- **SQLite path resolution (verified in this worktree):** `pkg/store/database/connection.go:80-99` — absent `DATABASE_URL`, `newSQLiteConnection()` resolves `os.UserConfigDir()/llm-supervisor-proxy/config.db` (`:94-98`); `DATABASE_URL=sqlite:<path>` uses an explicit path (`:75-88`). Both isolate under a temp HOME.
- **Recipe:** `HOME=$(mktemp -d)` (so `os.UserConfigDir()` → temp) **and/or** `DATABASE_URL=sqlite:$TMP/dev.db`. **NEVER** `DATABASE_URL` pointing at the live Postgres, never the real `~/.config/.../config.db`.
- **Dev proxy:** `PORT=4321` from the fenced `.env`; `APPLY_ENV_OVERRIDES` not required for the copy step. Confirm the dev store booted empty (migrations applied to a fresh DB — this also exercises migration 036 end-to-end: registry append + additive SQL on a real SQLite).

### B2. Copy `coding-free2` + its credential from PRIMARY into DEV (D-11 mechanism A — at-rest ciphertext via the store pkg; admin-GET→POST is NOT viable)
- **Why not admin-GET→POST (verified):** `maskAPIKey` (`pkg/ui/server.go:2943`) masks the key in every credential GET (`:2960`, `:3027`, `:3061`, `:3130`), and credentials are encrypted at rest (`crypto.Decrypt` at `store.go:2299`). A masked/encrypted value cannot be POSTed onward as plaintext. So the admin GET→POST path is ruled out.
- **PRIMARY path — D-11 mechanism A (fetch at-rest ciphertext READ-ONLY, no echo):** read the at-rest value from the PRIMARY store through the proxy's own store package — either a **throwaway Go program OUTSIDE the repo** using `pkg/store/database`, or an **in-pod `kubectl exec`** using the proxy's tooling. Pipe the ciphertext **without echo** into the dev model POST. **Fallback:** a read-only `psql SELECT` piped without echo.
- **Dev proxy must decrypt with the SAME key:** start the dev proxy with the same **`INTERNAL_ENCRYPTION_KEY`** (env var name verified: `pkg/crypto/encryption.go:17`; env checked first, key-file fallback `.encryption_key` at `:19`). Hand the key off **no-echo**: `kubectl exec … -- printenv INTERNAL_ENCRYPTION_KEY | <dev launcher reading stdin>`; `set +x`; history off; **never** in a shell variable with tracing on; **never printed**. The key is a **MASTER secret** with identical hygiene (never observed; `sha256` prefix + length only if observation is unavoidable).
- **If the primary runs without any key** (plaintext at rest, `encryption.go:49-50`): copy the at-rest value the **same no-echo way**.
- **Mechanism B (plaintext POST) is the explicitly-DISCOURAGED fallback** — only if A cannot read the store, and still under full hygiene.
- Dev credential: the copied credential id is **REMAPPED** in the dev model's `credentials[]`; the dev model gets a fresh id `coding-free2-responses-test`.
- Dev model fields: `api_type="responses"`, `secondary_upstream_model="subq-savant-1.4-free"`, `internal_model="subq-savant-1.4-free"`.
- **Report ONLY:** `sha256(api_key)[:12]` + key length + provider + base_url + dev credential id. No plaintext, ever. (Same report-only discipline for the master key: nothing observed unless unavoidable.)
- **Hygiene:** credentials (and the master key) never in repo/worktree files, committed config, fixtures, logs, transcripts. Scrub any temporary files holding them (tmp path outside the worktree, delete after).

### B3. WIRE-SHAPE VERIFICATION FIRST (gate for the whole leg)
- **Does opencode serve `POST /v1/responses` for `subq-savant-1.4-free`?** Observe the **upstream status** of the responses attempt (request log / attempt log).
- **If `404`/`405` (or otherwise unsupported):** the real leg becomes the **PARITY/BASELINE** leg — prove `api_type=chat_completions` is **byte-unchanged** against a REAL upstream and **STATE THAT PLAINLY**. **Never** report a responses-path pass the upstream did not accept.
- If supported: proceed to B4.

### B4. Routing through the responses path (D-4) — mechanism (i) PRIMARY, (ii) optional/confirmatory
Cite the routing: `race_coordinator.go:445-459` (`modelTypeSecond`→`c.models[0]`), `:514-517` (`SetUseSecondaryUpstream(true)`), idle-hedge spawn (`:935` gate → `:942` idle elapsed → `:950` `IsIdle` → `:971` spawn `modelTypeSecond`); `race_executor.go:536-563` (secondary branch), `:606-617` (construction).
- **(i) PRIMARY proof — direct secondary-branch execution (env-gated Go integration test):** executes the **SECONDARY branch directly** (`SetUseSecondaryUpstream(true)`) with the real Responses provider against the real upstream; reads model + credential from the **isolated dev store** (secret never leaves the process). **This is the primary real-leg proof** because a fast real upstream can answer before even a 1s hedge fires, so a hedge-based run may never exercise the responses path.
- **(ii) OPTIONAL / confirmatory — dev-instance end-to-end hedge:** lower the idle-hedge knob so `modelTypeSecond` fires, send a real `/v1/chat/completions` request, and confirm via attempt logs/events (`race_secondary_model_used` `race_executor.go:549-561` + the `/responses` attempt status) that the responses leg ran and was accepted. Knob anchors (verified): `IdleTimeout` field `config.go:69`, `RaceParallelOnIdle` field `:81`, min 1s `:360`, env `IDLE_TIMEOUT` `:617-619`, env `RACE_PARALLEL_ON_IDLE` `:645-646`. **Cost/risk:** the hedge issues two concurrent calls per request on a free tier (429 risk) — **bound to ONE request**; skip entirely if (i) already proved the path.

### B5. Bounded
Few calls; short `max_output_tokens`; hard timeout; **no 429 retry-storm**; report observed flakiness rate.

### B6. Coverage minimum
- (a) **non-stream completion**;
- (b) **streaming to `data: [DONE]`** (client CC SSE termini);
- (c) **one tool-call round-trip** IF the model supports function calling — if not, **state it** and rely on Leg A for backend AC #2 (tool-call translation).

### B7. Separate real-leg report
- Wire path exercised (secondary hedge vs direct branch); provider/model; **what the real run proved that mocks could not**; observed flakiness; **wire-shape outcome** (responses accepted OR parity-baseline).

---

## Rollback-anchor preparation

- **Record the current live image + digest** for daoduc (backup) and note the primary's current image for reference (primary is not touched).
- **Store 035→036 additive ⇒ image-only rollback:** a pre-036 image ignores the extra column; every read is `coalesce`-protected (`querybuilder.go`, BB §2 line 71). No reverse-migration-first step is required (contrast the pre-034 rule, which does not apply here — 036 is purely additive `TEXT NOT NULL DEFAULT ''`).
- Confirm the anchor **before** any deploy in Phase 4.

---

## AC execution checklist (points at `requirements.md`)

Execute every Leg-A row (mocked) and every **REAL-1..REAL-7** row from `requirements.md`; tick each with the evidence leg that covered it. Explicitly mark any REAL row degraded to parity by B3 and why.

---

## Risks (phase-scoped)

| # | Risk | Impact | Mitigation |
|---|------|--------|------------|
| P3-R1 | Real leg hits the live DB by mistake | Critical | B1 isolated `HOME`/`DATABASE_URL=sqlite:<tmp>`; verify path before boot |
| P3-R2 | Credential leaked into files/logs/transcripts | Critical | B2 hygiene; report only hash[:12]+len; tmp outside worktree; delete after |
| P3-R3 | Upstream lacks `/v1/responses` → false "pass" | High | B3 gate FIRST; degrade to parity and state plainly |
| P3-R4 | 429 retry-storm during real leg | High | B5 bounded; no retry loop; hard timeout |
| P3-R5 | Flaky real upstream mistaken for a defect | Medium | B5 record flakiness rate; separate report |
| P3-R6 | Gate run from wrong dir → false vitest failures | Medium | Run vitest only from `pkg/ui/frontend`; GATE_TREE = worktree |
| P3-R7 | Gate dirties `pkg/ui/static` | Medium | Double-build determinism uses a scratch archive; never touches GATE_TREE static |
| P3-R8 | Wrong key / env name ⇒ dev proxy cannot decrypt the copied credential (all upstream calls fail auth) | High | Start dev with the same `INTERNAL_ENCRYPTION_KEY` (`pkg/crypto/encryption.go:17`); **verify decryption in-process via a Test Connection on the dev instance BEFORE any real call** |

---

## Exit Criteria

- **Leg A:** `phase2-gate.sh <worktree>` green (steps 1-7); new pins + existing parities green; FE suite green; tsc exact parity.
- **Leg B:** wire-shape outcome recorded; if supported, B4/B6 evidence captured and retrieval proven via `race_secondary_model_used` + attempt status; if unsupported, parity/baseline proven against a real upstream and stated plainly. **Reported separately from Leg A.**
- Rollback anchor recorded.
- AC checklist complete against `requirements.md` (Leg-A rows + REAL-1..7).

---

## Rollback

See "Rollback-anchor preparation". Runtime rollback = clear/omit `api_type` (→ chat) or revert image; schema 036 additive ⇒ image-only rollback; Go fields untouched on down.
