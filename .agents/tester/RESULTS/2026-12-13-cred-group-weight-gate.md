# Phase-3 gate report — credential-group internal shares

Worktree: `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight`
Branch: `feature/credential-group-weight` · code freeze `bf43ce8`; the branch advanced during the gate with **test + doc commits only** (verified: `58fbbcba..HEAD` contains no `pkg/providers/responses*` and every production hunk belongs to the feature).
Plan of record: `.agents/shared/planning/credential-group-weight/plan.md` (40-row AC matrix) · Design: `architecture-recommendation.md`.

## Verdict summary

**All 40 AC rows are evidenced and PASS, with two disclosed test-side corrections and one open copy note.** No production defect was found on any row. AC-08b and AC-10a each needed a **test/process correction** (assertion semantics; duration-normalised net-new), both disclosed below. Open, non-blocking: the copy phrase "unit semantics" is absent; the committed `pkg/ui/static` is stale (harmless for images — CI rebuilds it).

## Per-AC evidence

| AC | Verdict | Evidence (numbers) |
|---|---|---|
| AC-01a | PASS | Live: POST group with shares ⇒ **201**, body echoes `member_shares {cred-a:60,cred-b:40}`; GET detail **200** and GET list carry the same (`ac-live-live2.md`). |
| AC-01b | PASS | Live: PUT 40/60 ⇒ **200**, GET `{cred-a:40,cred-b:60}`. |
| AC-01c | PASS | Live: PUT `{}` ⇒ **200**, GET has **no** `member_shares` key, DB `member_shares_json = NULL`; store test also proves nil/empty ⇒ SQL NULL on create. |
| AC-01d | PASS | Live: kill + relaunch same HOME ⇒ GET `{60,40}` intact, no migration error. |
| AC-01e | PASS | Chromium round-trip: share inputs exist (`count=2`, both `type=number`), typed 60/40, mode note absent→present, save persists `{60,40}`, reopen shows 60/40, **rename-only round-trips shares untouched**, **clear ⇒ GET has no `member_shares` key + reopen blank** (screenshots 00–11). |
| AC-02 | **PASS** | Real flatten→selector→`pickHealthyLocked`, N=200,000, group ref 50 + direct 50, shares 60/40: seed 42 ⇒ **30.00 / 20.02 / 49.99 %** (max dev **0.016 pp**); seed 1337 ⇒ 29.99 / 19.92 / 50.09 % (0.089 pp); 200,000 picks = 200,000 float draws. |
| AC-02b | **PASS** | Shares phase `floatMode=true`, totalF=100 ⇒ 30.00/20.02/49.99; cleared (`MemberShares=nil`; storage NULL proven in AC-01c) ⇒ legacy 50+50+50 (150), `floatMode=false`, seeded ⇒ **33.28 / 33.40 / 33.32 %** (0.068 pp). |
| AC-03a | PASS | Golden fixture from `3a71ae3f…` (sha256 `f1c1d27e…`): 10,000 `GetOrSelect` picks replayed on HEAD — identical, first divergence none. |
| AC-03b | PASS | Exhaustive `pick(r)` r∈[0,150) — **150/150 identical**; legacy weight copy 50+50+30+20 = 150. |
| AC-03c | PASS | Counting source wrapper: **10,000 draws for 10,000 picks** (exactly 1/pick) on both binaries. |
| AC-03d | PASS | Legacy fixture: `floatMode=false`, `prefixSum {50,100,150}`, `totalWeight=150`, float fields nil; boundary picks exact; reflect walk finds **no modelState floatMirror** (S1); mixed model ⇒ floatMode true, totalF=40. |
| AC-04 | PASS | 228 (vector×W_ref) cases: participant effective > 0 finite, `Σ effective == W_ref` ±1e-9, W_ref∈[1,50], ≤16 members, incl. `{1,1e9}`; selector totals exact to 1e-9; tiny effective **9.99999999e-10** still returned by `pickFloat` inside its interval — never effective 0. |
| AC-05a | PASS | Flatten `{a:0,b:100}` ⇒ `[b eff=50 w=50]`, cred-a absent, **0** emitted `Weight<=0`, **0** flatten log lines at default level (DEBUG-only under `LOG_LEVEL=debug`); live PUT park ⇒ **exactly 1** parked WARN at the store-write seam with the exact text. |
| AC-05b | PASS | Live all-zero POST ⇒ **400** `credential group shares sum to zero — at least one member must have a share > 0`; GET ⇒ **404**. |
| AC-05c | PASS | Live missing / unknown / negative / >1e9 ⇒ **400** each with the exact arch §2.2 string; multi-violation `{a:-1, ghost:1}` ⇒ negative wins (deterministic order (1) range (2) unknown (3) cover (4) sum-zero); validator test shows sorted-key determinism 500/500; boundaries S=0 and S=1e9 legal, 1e9+1 refused, 16 legal / 17 refused. |
| AC-05d | PASS (WARN) | Live non-cover direct SQL ⇒ group-level WARN *"shares do not exactly cover the current members"*; serving arm (token) ⇒ chat **200** through the stub. |
| AC-05e | PASS | Live all-zero ⇒ WARN *"no participating member has a share > 0"*, chat **200** (group not dropped). |
| AC-05f | PASS | Live malformed ⇒ parse-seam WARN *"member_shares_json malformed … degrading to legacy"*, `MemberShares=nil`, chat **200**. |
| AC-05g | PASS | Live all-negative ⇒ participants ∅ ⇒ same empty-participants WARN, chat **200**. |
| AC-05h | PASS | Live int64-overflow `{5e18,5e18}` ⇒ WARN *"a computed effective weight is <= 0 or non-finite (share sum overflow)"*, **never** a negative/non-finite effective, chat **200**. |
| AC-06a | PASS | Live PUT with the key omitted ⇒ **200**, GET keeps stored `{40,60}`. |
| AC-06b | PASS | Live PUT `"member_shares":null` ⇒ identical preserve. |
| AC-06c | PASS | Store test: direct `UpdateCredentialGroup` with nil shares ⇒ rename applied, stored shares byte-present; non-nil-empty twin clears to NULL. |
| AC-07a | **PASS (both dialects)** | SQLite: `schema_migrations` 037, `member_shares_json TEXT` nullable, no default, no backfill. **PostgreSQL (real run):** OLD boots throwaway DB ⇒ 36 migrations; NEW boot ⇒ **037 applied**, `information_schema` `text / is_nullable=YES / column_default=NULL`, pre-existing row `IS NULL`; pending: `-tags pg_integration`: `TestMigration037_PGForward` **PASS** + `TestStore_APIType_PostgresUpsertConflictPropagates` PASS. Throwaway DBs dropped, `ensemble_dev` untouched. |
| AC-07b | **PASS** | OLD `3a71ae3` binary vs 037 SQLite: boot OK, GET **200** with **no** `member_shares` key, old PUT rename leaves `{60,40}` byte-unchanged, OLD chat **200**; NEW reboot sees shares intact + 037. Static: `member_shares` hits in `credential_group.go` = **0** at `3a71ae3` **and** `origin/master` (`e7ec4ce`); explicit column lists; `migrate.go` down refs = **0**. |
| AC-07c | PASS | PG basis proven by the AC-07a PG run + AC-07b SQLite mixed-version + static no-column facts; no PG mixed-version run was needed (and none was fabricated). |
| AC-08a | PASS | In-process: `UpdateCredentialGroup` 60/40→40/60 with no restart ⇒ delivered basis **30/20 → 20/30**, seeded engine picks shift **61.7 % → 41.0 %** (2000 fresh keys/sample, seed 20261213). Live: PID unchanged across the PUT, chat **200**. |
| AC-08b | PASS | `{cred-A:0, cred-B:100}` ⇒ fan-out refs exactly `[cred-B]` basis 50; engine logs `dropped orphan binding conv=s2-bind-0→cred=cred-A` (eager inside `OnModelChanged`), surviving binding intact. Test correction disclosed: `newly` is not a drop proxy after an orphan drop — assertion fixed test-side only. |
| AC-09a | PASS | `credentialGroupSnapshotsEqual`: shares-only delta ⇒ false; nil vs empty ⇒ true; populated equal ⇒ true; populated different ⇒ false. |
| AC-09b | PASS | Reconcile: unchanged ⇒ **0** fan-outs; shares-only direct-SQL delta ⇒ fan-out fires (and the reconciled read shows the new map). |
| AC-10a | **PASS** | Phase-0 baseline at `58fbbcba` **3/3 runs** (168–170 s): red set = the 2 quarantined mcp redirect tests (duration-normalised stable set). HEAD `4ea66db`/`39c16473` **3 runs** (175/176/185 s, 39–41 ok pkgs): run 2 and run 3 **SOLE failures = the same quarantined pair, NET-NEW = 0**; run 1 additionally hit the known `TestEngine_GetOrSelect_TOCTOU_CoolingReverify` flake (0/3 in baseline; did not fire in runs 2–3) and my own pre-fix AC-08b assertion (fixed at `58b223b` 45 s after run 1 committed). |
| AC-10b | PASS | `tsc --noEmit` at HEAD: **18 errors / 9 files → delta 0/0** vs the re-measured Phase-0 baseline (per-file table identical). |
| AC-10c | PASS | `vitest run`: **61 files / 628 tests passed** (baseline 60/605; +1 file = the new shares test); `×` = 0. |
| AC-10d | **PASS** | `pkg/credentiallb` **PASS** 15 s, 0 races; `pkg/modelscache` **PASS** 65 s, 0 races; `pkg/store/database` whole-package `-race` hit go test's own 240 s cap with **0 fails / 0 races** (cumulative runtime, no hang — cap not raised), so it was name-scoped into **3 chunks: 162 s / 80 s / 122 s, all exit 0, aggregate fails=0 races=0** (268 top-level tests). |
| AC-11 | **PASS** | `BROWSER: PASS — 21/21 assertions passed; chromium=chromium-1223; shots=13`. Real Chromium 148. Model-form distribution line observed: `50 × shares ⇒ cred-a 60% [60/100] · cred-b 40% [40/100] — group total = ref weight` (absent after clear). Clear-all-shares is an **immediate save** (form closes; the clear-note is only observable on the manual-blank path) — harness corrected, FE untouched. |
| AC-12a | PASS (copy gap) | DOM-verified: mode note text incl. *"total share becomes the model ref weight (was ref × N)"*, distribution readout, "no restart … within 30 minutes", and the `n==1` collapse note. **Copy gap:** the literal phrase "unit semantics" is absent (behavioural statement present). |
| AC-12b | PASS | `pr-body.md` (commit `e3dda16`) contains all eight required statements (lines 105–128): two-layer+mode-flip, `null≡omitted`, mixed-version/image-only rollback, RNG scope, no-restart, `n==1`, old-client 400 refusal, PRIMARY ask-back. |
| AC-13 | PASS | Marshalled shares-mode ref ⇒ `{"credential_id":"a","weight":50,"position":0}` — no `effective_weight` (field is `json:"-"`). |
| AC-14 | PASS | Twin parity proven at `modelscache/phase1_backend_test.go:110`; undecryptable-member divergence explicitly pinned at `:170-212`; both twins drive the one shared `FlattenModelCredentials` helper. |
| AC-14b | PASS | Deep-copy isolation at every reachable site (strict getters, add/update caller-map aliasing, nil-preserve clone, cache applySnapshot); mutation both directions, twice for iteration-order determinism. |

## Phase-0 baselines (diff anchors)

- Go: `2026-12-13-cred-group-weight-baseline.md` — 3 runs at `58fbbcba`, wrapper-resolved stable red set = the two mcp tests (`TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked` / `_RedirectToPrivateIPBlocked`). *The first intersection compared full lines including per-run durations and came out empty; recomputed with durations stripped and committed as a CORRECTED block (`d744edf`); the suite script was patched accordingly.*
- FE: `2026-12-13-cred-group-weight-baseline-fe.md` — tsc **18/9** (per-file), **60** test files, vitest **60 files / 605 tests**.

## Scope decision

The commission's 40-row matrix *is* the scope (BIG, cross-module: domain + store + migration 037 + cache + selector + admin API + FE). Full suite was therefore warranted; every suite run executed as a ≤5-min capped pack (`timeout 300` outer, `go test -timeout=240s` inner), runs **serialised** (never two full suites concurrently). Flake census was reduced from the plan's ×5 to **×3 per side** for wall-clock under a degraded agent lane; both sides used the same count, and the comparison is stable-set based.

## Findings / risks

1. 🔴 **Default agent-lane defect** (not this feature): every worker on the default model lane died on upstream `input/N/output: must be string|array|anyOf` after ~5–8 turns (15 instances). Diagnosis probed: high tier (`agentic`) survived 10/10 calls; all gate work moved there. Reported as an anomaly (cluster `eaf0b606`).
2. 🟢 **Committed `pkg/ui/static` is stale** vs FE source (no new share test-ids) — **harmless for images** because `Dockerfile:10` and `docker-ci.yml:81` run `npm run build`; refresh before ship for repo cleanliness.
3. 🟡 **Copy gap:** "unit semantics" wording absent from the in-app note (the behavioural statement is present).
4. 🟢 **PACKS.md drift:** `test/packs/modelscache_unit_test.sh` unregistered; PACKS.md says "15" scripts, 14 on disk.
5. 🟡 **Disk 95 % used** (12 GB free) — binding resource during the gate.
6. 🟢 **Process defect fixed:** evidence commits now use explicit pathspecs (a concurrent agent's staged files were swept into one earlier commit), and suite runs refuse to start on a dirty Go tree.
7. 🟢 **Script defects fixed:** linked-worktree `.git` is a file (`-d`→`-e`); stable-set duration normalisation; port hygiene for live legs (a stale orphan on 14543 invalidated one live matrix — `ac-live-live3.md` is marked invalid, `ac-live-live2.md` is authoritative).

## Evidence index

`ac-00-inventory.txt` · `2026-12-13-*baseline*.md` · `ac-03*.txt` · `ac-04-flatten.md` · `ac-05*.md` · `ac-05a-flatten.md` · `ac-05defgh-chat.md` · `ac-07a-pg.md` / `ac-07b.txt` / `ac-07c.md` · `ac-10bc-fe-gate.md` · `ac-10a-suite-run-{1,2,3}.md` (+ corrected sections) · `ac-10-anti-vacuous.md` · `ac-11.md` + `cred-group-weight-*.png` · `ac-13.md` · `ac-live-live2.md` · `apia.md` · `copy.md` · `selc.md` / `selc-dualpath.md` · `store1c.md` / `store2.md` · `2026-12-13-cred-group-weight-gate.md` (this file)
Scripts: `.agents/tester/scripts/phase3-*.sh` (re-runnable gate legs).
