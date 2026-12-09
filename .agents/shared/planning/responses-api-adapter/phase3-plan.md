# Phase 3: Verification — Leg A (mocked) + Leg B (real dev), Reported Separately

**Commission:** wi-ac82df5d · **Worktree:** `…-wt-responses-api-adapter`
**Sources:** `research-backend-binding.md` (BB), `research-provider-reasoning.md` (PR), `research-frontend.md` (FE), `architecture-recommendation.md` (AR §7–§8), `.agents/tester/phase2-gate.sh`. AC rows referenced from `requirements.md` (sibling worker; AC matrix incl. REAL-1..REAL-7). **ADDENDUM 2 rule 7 is binding: the two legs are reported SEPARATELY and never conflated.**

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
| **Golden structure (AR §8):** 4 full-JSON byte goldens (minimal text turn; reasoning turn with effort→`reasoning`+`include` and reasoning-before-assistant; tool-loop replay with flattened tools + `function_call`/`_output`; multimodal `input_image`) + key-level matrix (`max_output_tokens` both spellings, `tool_choice` ×4, strips, no `previous_response_id`) + **loop-assert `store:false` on every fixture**; determinism: `json.Marshal` sorts map keys, no timestamps/uuids provider-side | `pkg/providers/responses_request_test.go` | SC7 |
| Request-shape strips (`n`/`logprobs`/`stream_options`/`stop`/penalties/`logit_bias`/`seed` absent; **FR-R13 resolved: strip `stream_options`, usage-always-on-`completed`**; FR-R12 named: temperature/`top_p`/`metadata` reach the body via the gated setters) | `responses_request_test.go` | SC7, FR-R12/R13 |
| Non-stream → CC JSON (provider builds `Message` itself, encrypted entry survives — S5) | `responses_nonstream_test.go` | SC3 |
| SSE golden incl. tool loop + reasoning + encrypted replay + **suppress/ignore rows + `cancelled→error` + loud mismatch guard** (B8/S6/S7/S9) | `responses_stream_test.go` | SC4 |
| D-3 done-arm chunk (nil-guard, `AddContent`, masked compare — B6/B7/B13) | `race_responses_encrypted_test.go` | SC4/AC-3b |
| Errors 400/413/429/500 + in-stream `response.failed` | `responses_error_test.go` | SC5 |
| Usage incl. the R1 breakdowns (`cached_tokens`/`reasoning_tokens` mapped-when-present, nil ⇒ byte-identical) | `responses_usage_test.go` | SC6 |

**Leg A verdict discipline (AR S13/S14):** the **`mock-realism-audit`** runs on the fixture set post-authoring, findings filed BEFORE the Leg-A pass verdict (the adapter is the client — the fixture must supply every field the parser reads; every unread field is dead surface). **Non-vacuity RED set (minimal, all must be demonstrably RED):** ① dispatch-trap trio (flip parser to `event:` names → RED); ② SC2 primary pin (read `apiType` unconditionally → RED); ③ T1.18b both arms (remove emission → RED; make unconditional → the no-details byte-identity arm RED); ④ DTO silent-drop regression **written JSON-over-HTTP so it compiles against base `298d1c7` and is RED there**; ⑤ registry test (delete 036 → RED); ⑥ **GAP-1 role-guard (remove the lane-guard from the thinking/tool arms ⇒ both role-first tests RED; the CC-lane twin stays green)**. Filename spelling FIXED (AR N12): **`config_api_type_test.go`** everywhere (phase1 T1.7 + requirements FE-4 aligned).

### A2. FE suite (from `pkg/ui/frontend`)
vitest (`ApiTypeRadioGroup`, `ModelForm.apiType`, `ModelsTab.apiType`, **`ImgGenModelForm.apiType`** — the S16 lane-scope test, added per Approver note) + `npx tsc --noEmit` exact parity (Phase 2 exit criteria). **The FE-6b manual keyboard pass (arrow-key radio navigation — B14/NFR-7) is part of the phase-2 exit evidence and is recorded in the Leg-A report.**

### A3. Byte-for-byte regression pin + existing parities
- **New pin:** `api_type` **absent** vs **`chat_completions`** produce **identical outbound bytes** on the primary path and on a plain chat secondary (marshaled request bodies `==`). Proves SC2.
- **Existing golden/parity pins stay green:** `real_streaming_golden_test.go`, `real_streaming_parity_test.go`, `real_streaming_firstbyte_test.go` (buffer→relay parity — the right place for SSE-shape pins, PR §10 line 219); `upstream_error_observability_test.go` P1-P5 (PR §7 line 164); `model_not_in_plan_repro_test.go` (`:51-55`, `:733-796`); `interface_test.go` CC round-trip (`:16`) + D2 pin (`:159`); quota vocabulary pin (`interface_quota_test.go`).

### A4. Full hermetic gate — `.agents/tester/phase2-gate.sh <worktree>`
Pass the **responses-api-adapter worktree** as `GATE_TREE` (default at `fe §8 line 116` points elsewhere). Hermetic preamble (FE §8 lines 118): pinned go1.26 toolchain on PATH with `GOTOOLCHAIN=local`, `GOPROXY=off`, `unset DATABASE_URL`, `unset PORT` (PORT=9797 leaks from the daemon env), quarantined `HOME` via mktemp (go test without it rewrites `~/.config/llm-supervisor-proxy/config.json` — POK).
Steps (FE §8 lines 119-127):
1. `go build -o /tmp/phase2-cmd ./cmd` (real entry — root `test_load.go` is a stub).
2. `go vet ./...`.
3. `go test -count=1 -timeout 240s ./...` (single full suite; expected-fail set = quarantined mcp pair) — **must pass with BOTH Issue-1 surface tests live: `TestAPITypeValidation_UnknownRejected` (write ⇒ 400) and `TestNormalizeAPIType_UnknownValueToChatCompletionsWithWarn` (read ⇒ chat_completions + WARN)**.
4. ★ vitest `( cd pkg/ui/frontend && timeout 300 npx vitest run )`.
5. ★ tsc `npx tsc --noEmit` EXPECT exit 2; verdict = EXACT parity with `tsc-baseline.txt` in the tested tree.
6. `make test`.
7. ★ build determinism: `git archive HEAD → /tmp` scratch, node_modules symlinked, `npm run build` twice, sha256 manifests of `pkg/ui/static` diffed; GATE_TREE `pkg/ui/static` NEVER dirtied. **Commit-before-gate (AR N12): step 7 archives `HEAD` — uncommitted FE files are INVISIBLE to the gate; commit before running it.**

**Leg A pass criteria:** steps 1-7 all pass; the new pins + existing parities green.

### A5. PG dialect smoke (R3/W9 — REQUIRED before S5; the gate alone does NOT cover PG)
- **Why:** `phase2-gate.sh:39` **unsets `DATABASE_URL` and never sets `TEST_DATABASE_URL`** — the PG-dialect tests SKIP in every gate run; the sqlite dev boot (B1) exercises only the SQLite dialect. Under daoduc's `Recreate` posture a failed PG migration = full backup-host outage, so **"PG-unverified at S5" is NOT an accepted residual risk** (leader ruling R3).
- **Recipe:** a **throwaway PostgreSQL** — a docker container, or a throwaway DB on the local dev postgres (**NEVER `ensemble_dev`, NEVER any live DB**) — then run `RunMigrations` against it: **036 up + down** (the `ADD COLUMN IF NOT EXISTS` idempotency + the down/operator-note path) + a **strict-read smoke** (insert a model row, read it through `GetModelStrict`/`GetModelByNameStrict` — the 22-scan/22-SELECT consts path).
- **Verdict:** recorded in the Leg-A report; the result feeds the **S5 pre-flight item 5** (phase4). **If no throwaway PG is reachable → HOLD S5 and escalate** — the deploy does not proceed PG-unverified.

---

## LEG B — REAL upstream dev leg (ADDENDUM 2; bounded; separate report)

> **Owner:** devops/tester on the **EXPERT** team (llmproxy routes to agent_id=leader). **Credential hygiene hard constraints** apply to every step.

### B1. Isolated dev store (NEVER the user's real DB)
- **SQLite path resolution (verified in this worktree):** `pkg/store/database/connection.go:80-99` — absent `DATABASE_URL`, `newSQLiteConnection()` resolves `os.UserConfigDir()/llm-supervisor-proxy/config.db` (`:94-98`); `DATABASE_URL=sqlite:<path>` uses an explicit path (`:75-88`). Both isolate under a temp HOME.
- **Recipe:** `HOME=$(mktemp -d)` (so `os.UserConfigDir()` → temp) **and/or** `DATABASE_URL=sqlite:$TMP/dev.db`. **NEVER** `DATABASE_URL` pointing at the live Postgres, never the real `~/.config/.../config.db`.
- **Dev proxy:** `PORT=4321` from the fenced `.env`; `APPLY_ENV_OVERRIDES` not required for the copy step. Confirm the dev store booted empty (migrations applied to a fresh DB — this also exercises migration 036 end-to-end: registry append + additive SQL on a real SQLite).

### B1.5. baseURL-reachability pre-check (AR B12 — run AFTER B2 supplies the dev model, BEFORE the B3 `/responses` probe)
- **Why:** the secondary resolution inherits the PRIMARY credential's baseURL (`race_executor.go:543`; `resolveWithCredential` `store.go:2675-2691` → `credential_resolution.go:36-39`: `model.InternalBaseURL` else `cred.BaseURL`), and 9router credentials are cluster-internal. **The B2 copy carries key material only via the no-echo hand-off — BaseURL is a separate plaintext column that does NOT travel and must be set explicitly on the dev copy.**
- **Probe:** `GET {baseURL}/models` from the dev host, **recorded**, BEFORE the `/responses` probe. A 404/405 verdict is only meaningful from a REACHED host.
- **Decision procedure (probe, not assumption — AR §9):** reached + `/responses` supported ⇒ proceed B4; reached + unsupported ⇒ parity leg; **DNS/connect failure ⇒ TRANSPORT problem** — fix transport (in-cluster throwaway pod with the dev store in its `/tmp`; or `internal_base_url` override + a publicly resolvable host) and re-probe. **NEVER classify a connect failure as parity.**

### B2. Copy `coding-free2` + its credential from PRIMARY into DEV (R4 — in-pod decryption; the MASTER KEY NEVER LEAVES ANY POD; admin-GET→POST NOT viable)
- **READ THE LIVE ROW FIRST (Reviewer — the brief's fields may not match reality):** do NOT hardcode the model fields. Read the live `coding-free2` row (actual provider / internal_model / credential / enabled) — the 2026-12-02 record shows `coding-free2` **DISABLED on primary** with `internal_model = hy4-flash-free`, while ADDENDUM 2 names `subq-savant-1.4-free`. Reconcile: the DEV copy carries the LIVE provider/model/credential values, `enabled=true` **on the DEV copy only**, free tier confirmed, and **any discrepancy with ADDENDUM 2 is stated plainly in the B7 report**.
- **Why not admin-GET→POST (verified):** `maskAPIKey` (`pkg/ui/server.go:2943`) masks the key in every credential GET (`:2960`, `:3027`, `:3061`, `:3130`), and credentials are encrypted at rest (`crypto.Decrypt` at `store.go:2299`). A masked/encrypted value cannot be POSTed onward as plaintext. So the admin GET→POST path is ruled out.
- **PRIMARY path (R4) — in-pod decryption on the BACKUP (daoduc) pod:** daoduc mirrors primary's data and is not serving the live ensemble lane. **The VEHICLE (named per Approver): a devops-owned, secret-free throwaway helper** (a small Go program using `pkg/store/database`, built OUTSIDE the repo and mounted/copied into the pod's tmp dir) **executed via `kubectl exec -c <container>` inside the daoduc pod** — it uses the store package **inside the pod** (the key is already in that process) to decrypt in-process and writes the **plaintext to stdout**, piped **directly into the dev-store credential write** — never a file, never a log, never a transcript. **The helper is STRICTLY READ-ONLY on the daoduc DB: no `InitializeAll`, no `RunMigrations` — booting the store's migration runner would run 036 against the LIVE daoduc DB before the S5a anchor; the helper performs read-only store access/queries only** (Approver iteration 002). **R4 HARD RULE: `INTERNAL_ENCRYPTION_KEY` is NEVER extracted from any pod, NEVER written to any file, NEVER echoed anywhere** — the round-2 "fetch the at-rest ciphertext / start dev with the same key" recipe is **SUPERSEDED** (it would have moved the master key).
- **Pipe discipline (unchanged):** pin **`-c CONTAINER`** on `kubectl exec` (suppresses the "Defaulted container…" advisory that can corrupt the stream); the receiving launcher **validates stdin** (non-empty, charset/length, no `"Error from server"` prefix) and **FAILS CLOSED**; run from a **script file** with `set +x` + history off; the plaintext transits the pipe once and is never observed.
- **Fallback:** if the credential row is missing/differs on backup and PRIMARY is the only source — read-only in-pod decryption on the **PRIMARY pod ONLY if it does not violate the "do not touch the primary" fence**; otherwise **HOLD Leg B and escalate to the Emperor for explicit go**.
- **Plaintext-at-rest case** (`encryption.go:49-50`, no key configured): copy the value the same no-echo in-pod way.
- Dev credential: the copied credential id is **REMAPPED** in the dev model's `credentials[]`; the dev model gets a fresh id `coding-free2-responses-test`.
- Dev model fields: `api_type="responses"`; `secondary_upstream_model` / `internal_model` = the **LIVE row's** internal_model (reconciled against ADDENDUM 2's `subq-savant-1.4-free`; discrepancies reported); BaseURL set explicitly on the dev copy (B1.5).
- **Report ONLY:** id/marker references (dev credential id, dev model id); `sha256(api_key)[:12]` + length **only if observation is unavoidable**. No plaintext, ever. The master key is NEVER in the report at all.
- **Hygiene:** credentials and key material never in repo/worktree files, committed config, fixtures, logs, transcripts; scrub any temporary artifacts (tmp outside the worktree, delete after).

### B3. WIRE-SHAPE VERIFICATION FIRST (gate for the whole leg — THREE arms per AR B12)
- **Arm 1 — transport:** did the dev host REACH the upstream at all? (B1.5 pre-check recorded). **DNS/connect failure = TRANSPORT problem — fix transport (in-cluster throwaway pod, or `internal_base_url` override + public host) and re-probe. NEVER classify as parity.**
- **Arm 2 — protocol:** does opencode serve `POST /v1/responses` for the **LIVE row's internal_model** (B2 read it — do not assume ADDENDUM 2's `subq-savant-1.4-free`)? Observe the **upstream status** of the responses attempt (request log / attempt log). **If `404`/`405` (or otherwise unsupported) FROM A REACHED HOST:** the real leg becomes the **PARITY/BASELINE** leg — prove `api_type=chat_completions` is **byte-unchanged** against a REAL upstream and **STATE THAT PLAINLY**. **Never** report a responses-path pass the upstream did not accept.
- **Arm 3 — parameter acceptance (S2):** is `include:["reasoning.encrypted_content"]` + `store:false` accepted (200) or 400'd on a NON-reasoning model? Record the outcome — it adjudicates the unconditional-`include` rule (AR §11).
- If arms 1-3 pass: proceed to B4.

### B4. Routing through the responses path (D-4) — mechanism (i) PRIMARY, (ii) optional/confirmatory
Cite the routing: `race_coordinator.go:445-459` (`modelTypeSecond`→`c.models[0]`), `:514-517` (`SetUseSecondaryUpstream(true)`), idle-hedge spawn (`:935` gate → `:942` idle elapsed → `:950` `IsIdle` → `:971` spawn `modelTypeSecond`); `race_executor.go:536-563` (secondary branch), `:606-617` (construction).
- **(i) PRIMARY proof — direct secondary-branch execution (env-gated Go integration test):** executes the **SECONDARY branch directly** (`SetUseSecondaryUpstream(true)`) with the real Responses provider against the real upstream; reads model + credential from the **isolated dev store** (secret never leaves the process). **This is the primary real-leg proof** because a fast real upstream can answer before even a 1s hedge fires, so a hedge-based run may never exercise the responses path.
- **(ii) OPTIONAL / confirmatory — dev-instance end-to-end hedge:** lower the idle-hedge knob so `modelTypeSecond` fires, send a real `/v1/chat/completions` request, and confirm via attempt logs/events (`race_secondary_model_used` `race_executor.go:549-561` + the `/responses` attempt status) that the responses leg ran and was accepted. Knob anchors (verified): `IdleTimeout` field `config.go:69`, `RaceParallelOnIdle` field `:81`, min 1s `:360`, env `IDLE_TIMEOUT` `:617-619`, env `RACE_PARALLEL_ON_IDLE` `:645-646`. **Cost/risk:** the hedge issues two concurrent calls per request on a free tier (429 risk) — **bound to ONE request**; skip entirely if (i) already proved the path.

### B5. Bounded (**harmonized per AR S15: ≤4–6 calls total, ONE per-call timeout — this is the number REAL-7 cites**)
Few calls (**≤4–6 total** — supersedes the D-11 "≤3-4" / REAL-7 "≤6" discrepancy with ONE number); short `max_output_tokens`; **one per-call timeout** (hard); **no 429 retry-storm**; report observed flakiness rate.

### B6. Coverage minimum
- (a) **non-stream completion**;
- (b) **streaming to `data: [DONE]`** (client CC SSE termini);
- (c) **one tool-call round-trip** IF the model supports function calling — if not, **state it** and rely on Leg A for backend AC #2 (tool-call translation).

### B7. Separate real-leg report
- Wire path exercised (secondary hedge vs direct branch); provider/model **as read from the LIVE row** (B2) with any ADDENDUM-2 discrepancy stated; **what the real run proved that mocks could not**; observed flakiness; **wire-shape outcome** (responses accepted OR parity-baseline); **role-first shapes covered per the REAL-3 extension (GAP-1)**.

---

## Rollback-anchor preparation

- **Record the current live image + digest** for daoduc (backup) and note the primary's current image for reference (primary is not touched).
- **Store 035→036 additive ⇒ image-only rollback:** a pre-036 image boots against a schema_migrations holding 036 completely unaware — **rollback safety comes from the explicit OLD COLUMN LISTS** (`RunMigrations` never rejects an unknown applied version, `migrate.go:112-119`/`:203-224`; old SELECTs omit the column, old INSERTs hit `DEFAULT ''`, old UPDATEs omit `api_type` from SET ⇒ preserved). The `coalesce` wrappers are house style, NOT the safety mechanism — corrected per AR §6/NICE. No reverse-migration-first step is required (contrast the pre-034 rule, which does not apply here — 036 is purely additive `TEXT NOT NULL DEFAULT ''`). One trap: a hand-run `.down` WITHOUT deleting the `schema_migrations` row leaves row-says-applied/column-missing → every read fails — hence the S10 operator note in the down files.
- Confirm the anchor **before** any deploy in Phase 4.

---

## AC execution checklist (points at `requirements.md`)

Execute every Leg-A row (mocked) and every **REAL-1..REAL-7** row from `requirements.md`; tick each with the evidence leg that covered it. Explicitly mark any REAL row degraded to parity by B3 and why. **REAL-3 extended (GAP-1):** the real streaming coverage now includes the **role-first shapes** — a reasoning-first and a tool-first responses stream must reach the client with the leading `delta.role:"assistant"` (the T1.18c lane-guard); fold the real arm of AC-SSE-2 into REAL-3's evidence.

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
| P3-R8 | Dev-store decryption posture wrong (plaintext written under a key the dev proxy cannot read; or plaintext-at-rest mismatch) ⇒ upstream calls fail auth | High | **The dev proxy needs NO source key (RF-1): the piped plaintext is written through the dev-store surface, which encrypts with the dev instance's own key (or plaintext-at-rest on the scratch DB); the master key never leaves any pod**; **verify decryption in-process via a Test Connection on the dev instance BEFORE any real call** |
| P3-R9 | DNS/connect failure misread as "upstream lacks `/responses`" ⇒ false parity downgrade (evidence-validity blocker, AR B12) | High | **B1.5 reachability pre-check + B3 three-arm verdict**: transport failure ⇒ fix transport and re-probe, never parity |
| P3-R10 | Uncommitted files invisible to the gate (step 7 archives HEAD) ⇒ false-green gate | Medium | **Commit-before-gate** (AR N12) |
| P3-R11 | Fixture set under-specified (missing fields the parser reads) ⇒ Leg-A verdict invalid | Medium | **`mock-realism-audit` on the fixture set BEFORE the Leg-A verdict** (S14); non-vacuity RED set (5 items) |
| P3-R12 | Live row differs from ADDENDUM 2 (`coding-free2` disabled on primary, `internal_model = hy4-flash-free` vs the brief's `subq-savant-1.4-free`) ⇒ wrong model/credential tested | Medium | **B2 reads the LIVE row first** (provider/model/credential/enabled); `enabled=true` on the DEV copy only; free tier confirmed; discrepancies stated in the B7 report |

---

## Exit Criteria

- **Leg A:** `phase2-gate.sh <worktree>` green (steps 1-7; **committed tree** — commit-before-gate); new pins + existing parities green; **non-vacuity RED set demonstrated (incl. the GAP-1 role-guard RED)**; `mock-realism-audit` filed; **PG dialect smoke GREEN (A5, R3)**; FE suite green; tsc exact parity.
- **Leg B:** **B2 read the LIVE row first** (provider/model/credential/enabled reconciled; `enabled=true` on the dev copy only; free tier confirmed); **B1.5 reachability recorded; B3 three-arm verdict** (transport / protocol / parameter acceptance); if supported, B4/B6 evidence captured and retrieval proven via `race_secondary_model_used` + attempt status; if unsupported FROM A REACHED HOST, parity/baseline proven against a real upstream and stated plainly. **Reported separately from Leg A.** Bounding harmonized (≤4–6 calls, one per-call timeout). **R4: the master key never left any pod (named vehicle: the devops-owned secret-free throwaway helper via `kubectl exec -c`).**
- Rollback anchor recorded (with the corrected rollback-safety rationale).
- AC checklist complete against `requirements.md` (Leg-A rows + REAL-1..7 incl. the three-arm REAL-1 and the REAL-3 role-first extension).
- **FE-6b manual keyboard pass (arrow-key radio navigation — B14/NFR-7) recorded in the Leg-A report.**

**Named verification items — unverified externals carried INTO the leg (Approver note; each is a verification item, not an assumed fact):**
1. **PG fast-default on PG≥11** — assumed catalog-only `DEFAULT ''`; verified by the AC-SCH-3 PG smoke (A5) recording the column default behaviour on the actual throwaway PG version.
2. **Real upstream `*_tokens_details` population** — whether `subq-savant-1.4-free`/opencode actually populates `input_tokens_details.cached_tokens` / `output_tokens_details.reasoning_tokens` on the responses wire; observed in B4/B6 evidence (T1.14a/T1.14b goldens use the synthetic shapes until then).
3. **Exact Responses in-stream error shape** — the precise `response.failed`/`response.error` payload field names (`response.error.{code,message}` vs alternatives) observed from the real upstream in B3/B4; the D5 decoder asserts the observed shape.

---

## Rollback

See "Rollback-anchor preparation". Runtime rollback = clear/omit `api_type` (→ chat) or revert image; schema 036 additive ⇒ image-only rollback; Go fields untouched on down.
