# Gate lessons — credential-group internal shares (Phase 3)

Date: 2026-12-13 · Worktree `feature/credential-group-weight` · Tester (test leader + scripted micro-legs)
Result: all 40 AC rows evidenced PASS; 0 net-new reds; 0 data races; browser 21/21.

## Environment / lane

1. **The default model lane was unusable for this gate.** ~15 worker instances died on upstream `Validation failed: input/N/output: must be string|array|anyOf` after 5–8 turns (including one-call script runners), while the high-tier lane (`model_tier=high`, model `agentic`) completed a 10/10-call probe and every subsequent leg. Reviving a dead instance re-fails identically (the poisoned history replays); spawn fresh on the high tier instead.
2. **Script-first micro-legs are the robust pattern on a flaky lane.** Pre-author the whole leg as a bash script in `.agents/tester/scripts/`, let a worker make 1–2 calls (`bash script` → tail), and make the script **commit incrementally**. A dead worker then costs one call, not a conversation. Long multi-step authoring legs still worked on the high tier with a ≤8-call budget.

## Git / evidence hygiene

3. **Always commit with an explicit pathspec** (`git commit -m … -- <path>`). A plain `git commit` commits the whole index — a concurrent agent's staged files were swept into an evidence commit (and an `--amend` later folded foreign files into another). Never amend on a shared branch.
4. **Linked worktree `.git` is a FILE, not a directory** — `[ -d "$WT/.git" ]` mis-detects an existing worktree and makes `git worktree add` retry/fail. Use `[ -e … ]`.
5. `.gitignore` drops `*.txt`; plan-literal evidence names (`ac-03a.txt`, `ac-07b.txt`) must be staged with `git add -f` (or a `.md` twin committed normally).
6. **Full-suite logs are non-verbose** (`go test ./...`) — they contain no `--- PASS: <name>` lines. Anti-vacuity must be proven by **targeted verbose runs** of the added names per package, or by running the suite with `-v` (huge logs). Grepping non-verbose logs gives a uniform false 0.

## Measurement traps

7. **A stable red set must be duration-normalised.** `--- FAIL: TestX (0.89s)` lines differ per run; intersecting full lines yields an empty set. Strip the trailing duration (`sed -E 's/^--- FAIL: ([^ ]+).*/--- FAIL: \1/'`) on both sides before `comm -12/13`, and label the net-new computation with its method.
8. **A whole-package `-race` run can exceed the 240 s cap with zero failures and zero races** (cumulative runtime, not a hang). Do not raise the cap: split the package into name-scoped chunks via `go test -list '^Test'` + `split` + `-run '^(a|b|…)$'`. For `pkg/store/database` (268 tests) three chunks ran 162/80/122 s, all green.
9. **`GetOrSelect`'s `newly` flag is not a "binding was dropped" proxy** — after an orphan-binding drop the first select can return `newly=false`. Assert the selected survivor id, and read the engine's `dropped orphan binding conv=…→cred=…` log line for the drop itself.

## Live legs

10. **Port hygiene is mandatory and must include identity**: before boot, kill any listener on your port whose cmdline is our binary/stub; after boot, verify the served instance is the one you built. A stale pre-feature orphan on the port silently served a whole matrix and produced a plausible-but-wrong result (`ac-live-live3.md` invalidated).
11. **`/v1` requires a Bearer token even on a hermetic local instance** (the client lane has its own auth). Mint one with `POST /fe/api/tokens` `{"name":"x"}` — the response carries the plaintext `token` — otherwise every model-resolution arm returns 401 and the "group still serves" assertion is unverified.
12. **The FE "Clear all shares" control is an immediate save** (`onSave({member_shares:{}})` + form closes). The `credential-group-shares-clear-note` is only observable on the manual-blank-then-save path. Harness expectation, not a defect.
13. **CI rebuilds the FE**: `Dockerfile:10` and `docker-ci.yml:81` run `npm run build`, so a stale committed `pkg/ui/static` is harmless for images (refresh on ship for repo cleanliness).
