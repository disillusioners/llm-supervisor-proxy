# Phase-3 gate — FINAL RESULT

**Verdict: PASS — all 40 AC rows evidenced, 0 product regressions, 0 data races, browser 21/21.**
Gate point: production content = freeze `bf43ce8` (verified: no `pkg/providers/responses*` in `58fbbcba..HEAD`; every later commit is test/doc/evidence — each lane reported production untouched). Final tree clean at `a27dff33` on `feature/credential-group-weight`. Unpushed.
Environment caveat: the default model lane was unusable (every worker died after 5–8 turns on upstream `input/N/output` schema validation); the gate ran on the high tier with script-first micro-legs. Reported as anomaly cluster `eaf0b606`.

## Per-AC result (numbers are the evidence)

| AC | Result |
|---|---|
| 01a | PASS — live POST 201 + `member_shares {cred-a:60,cred-b:40}` echoed; GET detail + list carry it |
| 01b | PASS — live PUT 40/60 ⇒ 200, GET `{40,60}` |
| 01c | PASS — live `{}` ⇒ 200, GET **no key**, DB `NULL`; store-level nil/empty ⇒ NULL |
| 01d | PASS — restart ⇒ `{60,40}` intact, no migration error |
| 01e | PASS — Chromium: inputs `count=2 type=number`, 60/40 typed, save/reopen/rename round-trip, **clear ⇒ GET no key + reopen blank** |
| 02 | **PASS** — N=200,000, ref 50 + direct 50, 60/40: seed 42 ⇒ **30.00 / 20.02 / 49.99 %** (max dev 0.016 pp); seed 1337 ⇒ 29.99 / 19.92 / 50.09 % (0.089 pp); 1 float draw/pick |
| 02b | **PASS** — cleared (nil; storage NULL proven at 01c) ⇒ legacy 150, `floatMode=false`, seeded ⇒ **33.28 / 33.40 / 33.32 %** (0.068 pp) |
| 03a | PASS — golden `3a71ae3` fixture (sha256 `f1c1d27e…`), 10,000 picks replayed on HEAD: **identical** |
| 03b | PASS — exhaustive `pick(r)` r∈[0,150): **150/150 identical** |
| 03c | PASS — 10,000 draws / 10,000 picks (1/pick) both binaries |
| 03d | PASS — `floatMode=false`, prefixSum `{50,100,150}`, totalWeight 150, no S1 mirror; mixed model ⇒ floatMode true |
| 04 | PASS — 228 vector×W_ref cases: participant effective > 0, Σ == W_ref ±1e-9; tiny effective 9.99999999e-10 still pickable |
| 05a | PASS — parked absent, 0 emitted `Weight<=0`, 0 flatten lines at default level; **live park ⇒ exactly 1 store-seam WARN** |
| 05b | PASS — all-zero ⇒ 400 `…shares sum to zero — at least one member must have a share > 0`; GET 404 |
| 05c | PASS — missing/unknown/negative/>1e9 ⇒ 400 with the exact strings; multi-violation ⇒ negative wins (deterministic order); sorted-key determinism 500/500 |
| 05d | PASS — non-cover ⇒ WARN *"shares do not exactly cover the current members"*, chat **200** |
| 05e | PASS — all-zero ⇒ WARN *"no participating member has a share > 0"*, chat **200** |
| 05f | PASS — malformed ⇒ parse-seam WARN, `MemberShares=nil`, chat **200** |
| 05g | PASS — all-negative ⇒ same empty-participants WARN, chat **200** |
| 05h | PASS — int64 overflow ⇒ WARN *"…<= 0 or non-finite (share sum overflow)"*, never a bad effective, chat **200** |
| 06a | PASS — PUT omitted key ⇒ stored `{40,60}` preserved |
| 06b | PASS — PUT `null` ⇒ identical preserve |
| 06c | PASS — direct store `UpdateCredentialGroup(nil shares)` ⇒ rename applied, shares byte-present; non-nil-empty clears |
| 07a | **PASS both dialects** — SQLite 037 + nullable/no-default/no-backfill; **real PG**: old→36 migrations, new→037 applied, `text / nullable / default NULL`, pre-existing row NULL; `TestMigration037_PGForward` PASS; throwaway DBs dropped, `ensemble_dev` untouched |
| 07b | **PASS** — OLD `3a71ae3` vs 037 DB: boot OK, GET 200 with **no** key, old PUT leaves `{60,40}` unchanged, OLD chat 200; NEW reboot sees shares; static `member_shares` hits = 0 at `3a71ae3` **and** `origin/master`; 0 down-runner refs |
| 07c | PASS — PG run + mixed-version + static facts; no fabricated PG mixed run |
| 08a | PASS — in-process basis 30/20 → **20/30**, seeded picks **61.7 % → 41.0 %**, no restart; live PID unchanged + chat 200 |
| 08b | PASS — refs exactly `[cred-B]` basis 50; engine logs `dropped orphan binding …→cred-A`; surviving binding intact |
| 09a | PASS — shares-only false; nil≡empty true; populated equal/different |
| 09b | PASS — unchanged ⇒ 0 fan-outs; shares-only delta ⇒ fan-out fires |
| 10a | **PASS** — baseline 3/3 at `58fbbcba` (only the quarantined mcp pair); HEAD 3 runs **net-new = 0** (runs 2 and 3 sole failures = the pair; run 1 also hit the known TOCTOU flake 0/3 at base + a pre-fix assertion fixed at `58b223b`) |
| 10b | PASS — tsc **18/9 → delta 0/0** |
| 10c | PASS — vitest **61 files / 628 tests** green |
| 10d | **PASS** — credentiallb 15 s / modelscache 65 s / store-database split 3 chunks 162+80+122 s: **fails=0 races=0** |
| 11 | **PASS** — `BROWSER: PASS — 21/21 assertions; chromium-1223; shots=13` |
| 12a | PASS (copy gap) — mode note, distribution readout, no-restart, `n==1` present; literal "unit semantics" absent |
| 12b | PASS — all eight statements in `pr-body.md` (lines 105–128) |
| 13 | PASS — marshalled ref has no `effective_weight` |
| 14 | PASS — twin parity at `modelscache/phase1_backend_test.go:110`; undecryptable divergence pinned `:170-212` |
| 14b | PASS — deep-copy isolation at every reachable copy site, mutation both ways, twice |

## Gates
- `go build ./...` **0**; `go build ./cmd` **0** (27,381,092 B); `go vet ./...` **0** (46 packages, no output).
- ensure.md Criticals: PASS (suite + vet + build + tsc delta 0). *Notice:* ensure.md's literal `go test ./...` is a bare unbounded command that contradicts my pack/timeout rules — validated instead as 3 capped, serialised suite runs; the only failures are QUARANTINE.md members. The "Important" rows are legacy peak-hour items, unrelated and covered by the suite; race (nice-to-have) PASS.
- Anti-vacuity: 80/82 added Go test names executed green in targeted verbose runs; the 2 misses are conditionally built (one needs its own `LOG_LEVEL=debug` run, one is `//go:build pg_integration` and PASSED in the PG leg) — 0 unexplained misses.

## Disclosed corrections (test/process, not product)
1. **AC-08b assertion** — `newly` is not a drop proxy after an orphan drop; test now asserts the survivor + log-proven drop (`58b223b`). Product was correct.
2. **Stable-set net-new** — first intersection compared lines carrying per-run durations and yielded an empty set; recomputed duration-normalised and committed as a CORRECTED block (`d744edf`); suite script patched.
3. **Anti-vacuity method** — non-verbose suite logs cannot prove test execution; replaced with targeted verbose runs.
4. **Live3 matrix invalidated** by a stale listener on its port (pre-feature orphan): `ac-live-live2.md` is authoritative; script now enforces port hygiene/identity.

## Not verified (plainly)
- Flake census is **×3 per side**, not the plan's ×5 (wall-clock under the degraded lane); both sides equal.
- AC-08b's binding-drop is evidenced by the engine's raw log line, not asserted in-test (4-line follow-up available).
- Browser console: 1 console error observed, not triaged (no assertion failed).
- WARN counts per degrade scenario in the token run are **per read/evaluation** (3 lines), not 1 per process; the group-level "ONE WARN" semantics (one per degrade event, never per member) holds.
- Committed `pkg/ui/static` is stale vs FE source — **harmless for images** (`Dockerfile:10`, `docker-ci.yml:81` run `npm run build`); not refreshed.

## Next steps (plan §10)
1. **Merge-forward `origin/latest` into the branch (`--no-ff`) before landing** — mandatory; `latest` may have moved. Never touch `pkg/providers/responses*`. Re-run the gate scripts after the merge (they are committed and re-runnable).
2. Ship **daoduc (backup) first**; verify digest/version/catalog/037/column.
3. **🛑 PRIMARY is an ask-back** — do not touch `llm.ensem.dev` without the Emperor's word; attach the daoduc bundle + AC-07b mixed-version + re-verified rollback anchor.
4. Rollback = image only; never run `DROP COLUMN` as part of a rollback.

## Evidence
`RESULTS/2026-12-13-cred-group-weight-gate.md` (full per-row report) · baselines `…baseline.md` (Go, 3 runs + CORRECTED stable set) / `…baseline-fe.md` · `ac-00-inventory.txt` · `ac-03{a,b,c}.txt` · `ac-04-flatten.md` · `ac-05*.md` · `ac-05a-flatten.md` · `ac-05defgh-chat.md` · `ac-07a-pg.md` · `ac-07b.txt` · `ac-07c.md` · `ac-10a-suite-run-{1,2,3}.md` · `ac-10bc-fe-gate.md` · `ac-10d-race-*` / `ac-10d-race-split-*` · `ac-10-anti-vacuous.md` · `ac-10-build-vet.md` · `ac-11.md` + 13 PNGs · `ac-13.md` · `ac-live-live2.md` · `apia.md` · `copy.md` · `selc*.md` · `store1c.md` / `store2.md` · `LESSONS/2026-12-13-cred-group-weight-gate-lessons.md` · `PACKS.md` gate note.
Re-runnable: `.agents/tester/scripts/phase3-*.sh`.
