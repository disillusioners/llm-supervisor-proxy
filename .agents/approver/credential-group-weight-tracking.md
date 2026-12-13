# Approval Tracking — credential-group-weight

Plan: `.agents/shared/planning/credential-group-weight/plan.md` (401L) + `architecture-recommendation.md` (373L)
Worktree: /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight (feature/credential-group-weight, HEAD 214fe7a, base 58fbbcba)
Mode: Plan Approval (`plan-approval`), section-parallel 2 workers

## Iteration 001 — 2026-12-13
Workers:
- approve-worker-core `5d47900d-924f-4836-b3d0-deebbda7c08e` — backend core/persistence/flatten/selector/migration/safety → verdict **REJECTED**, 1 blocking.
- approve-worker-api-fe `27c53b58-eecf-41b8-b975-8c7e5a7254a0` — API/FE/docs/§9 matrix/ship gate/coverage → verdict **APPROVED**, 0 blocking, notes N1–N5.

Aggregation: **APPROVED**. The single blocking finding was DOWNGRADED to a Note (judgment band: downgrade permitted with stated reason).

Downgrade reason (verified against the corpus by the approver):
Worker A's blocking claim is that precondition (i) "shares non-nil AND participants ∅ (equivalently Σ == 0)" fails to degrade an all-negative covering map (e.g. `{"a":-5,"b":-9}` → participants ∅ but map-sum = -14), leaving zero refs → ErrNoCredentials/502 on a single-group model.
The plan defines Σ explicitly over participants: Phase 1 item 3 (:169) "participants/Σ are evaluated over CONFIGURED members with `S_i > 0`"; §2 decision 3 (:47) "Σ over participants == 0, i.e. participants ∅"; arch §2.2 (:105) "normalise by Σ over participants". Under that definition an all-negative map yields participants ∅ ⇒ Σ (empty sum) = 0 ⇒ (i) fires ⇒ whole-group legacy + WARN. The blocking scenario requires an implementer to compute Σ as the full map sum in violation of the plan's own definition. No functional defect in the plan as written.
Residual (kept as Notes): the "(equivalently Σ == 0)" shorthand is repeated at §6 (:126), item 3 (:169) and AC-05e expected column — strike it to remove the misreading surface; and add two direct-SQL AC rows (all-negative; multi-oversized int64 e.g. 5e18+5e18 → Σ overflow) asserting the group still serves 200.

Notes carried to verdict:
1. (iii) "practically unreachable after (i)/(ii)" is a wrong rationale: reachable via direct-SQL oversized int shares (Σ overflow → negative effective). The contract (whole-group degrade on any computed ≤0/non-finite, arch Δ2 :80) is stated and must be implemented as written — do not let the label invite omission.
2. C-7 evaluates participants/Σ over CONFIGURED members pre-skip/pre-dedup, while the RULING defines P as members surviving flatten with S_i>0 → a shares group with an undecryptable/mismatched/deduped member silently under-delivers its ref weight (60/40 with B skipped → 37.5/62.5 vs direct 50). Disclosed, does not drop the group; requires architect/Emperor sign-off + mirror in the operator note.
3. N1 no `-race` pass in the gate; add `go test -race ./pkg/credentiallb/... ./pkg/store/database/... ./pkg/modelscache/...`.
4. N2 no deterministic deep-copy AC for the shares map (shallow copy = flaky prod, not test failure).
5. N3 repair path for out-of-band-corrupted shares unnamed: "if shares were edited out-of-band and the group refuses edits, clear shares with `{}` first."
6. N4 AC-12b "all six statements" vs eight checklist bullets.
7. N5 O2/C-7 skipped/deduped member ⇒ aggregate below W_ref: add one sentence to the operator note.
8. Anchors stale at read time (header HEAD d85b283 vs 214fe7a) — covered by the in-flight hygiene edits; not a correctness cite.
9. Ship gate: code-only ship; any share-setting on live groups is a live-store CONFIG mutation → inside never-auto-ask-back; PRIMARY remains an explicit ask-back. Correct.
10. `n==1` bypass makes shares a no-op at <2 resolved credentials — documented; residual.
11. PG mixed-version proof conditional on TEST_DATABASE_URL (AC-07c) — the three-part fallback evidence must be recorded as artifacts at ship time.

## Final
Iteration 001: APPROVED (0 blocking after downgrade).
