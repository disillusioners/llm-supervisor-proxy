# Lessons — Dual-Wire Ship Gate (2026-12-14)

Context: 9-worker parallel ship gate on `feature/dual-wire-upstream` @ `ab45e31` (base `83cfc22`). Verdict PASS. Full report: `RESULTS/2026-12-14-dual-wire-upstream-ship-gate.md`.

## What worked (reuse these)

1. **Scratch-copy mutant under `/tmp`, never a guarded edit in the shared worktree.** Other workers were running `make test`/`go test` in WT concurrently; a brief edit there would have corrupted their runs. `git archive HEAD | tar -x -C /tmp/dw-mutant/src` gives an exact tree with no git metadata touch, and the WT-clean proof is trivially true. Mutating the callee (`NormalizeChatToolOutput` → `return content`) instead of deleting the call site is behaviourally equivalent for the gated path and still flips exactly the intended column RED.
2. **Tree-identity as the net-new-red shortcut.** `git rev-parse <base>:<pkgdir>` vs `git rev-parse <head>:<pkgdir>` — a bit-identical package tree makes a failure pre-existing *by construction*, no base scratch run needed. Used for the pkg/mcp httpbin pair (`c345f0f6…` both sides). Only run the base when the tree differs.
3. **Cached-changed-package check on `make test`.** Run 1 reported `cmd`, `pkg/providers`, `pkg/proxy/{normalizers,token,translator}` as `(cached)` even though they were in the changed set → mandatory run 2 with `GOFLAGS=-count=1` (no cap hit; zero cached lines). Always grep `(cached)` against the changed-dir set.
4. **Bundle verification by rebuild-and-hash.** `git archive` + **symlinked** `node_modules` (never copy/install) + offline `vite build` → per-file sha256 vs the committed bundle. All 4 identical; markers found with recursive grep (the `static/*` glob only reaches the `assets/` directory entry, not its children).
5. **Browser harness contract**: self-builds from `git archive HEAD`, ports 14561/14562, 8088 in its own `FORBIDDEN_PORTS`, dead stub upstream on 14562. `BROWSER: PASS` RC=0, zero orphan PIDs. Read the header before running — it documents `--chromium` and the port flags.

## Environment traps

6. **Fleet RAM ceiling ~6 GB.** A 9-worker wave with 5 Go-build/test workers saturated the reservation: 3 workers had pre-start `budget-reservation-saturated` refusals and 2 cgroup OOM kills (582 MiB / 279 MiB ceilings) mid-command. Everything retried cleanly, but the wave should cap at **~5–6 concurrent** build/test workers; read-only greps are cheap and can stay parallel.
7. **The worker bash shell is `/bin/sh` (dash): `${PIPESTATUS[0]}` is empty.** Capture exit codes as `cmd > log 2>&1; ec=$?` (or wrap in `bash -c`), otherwise a failing pack can report RC="" and look ambiguous.
8. Empirical line numbers drift from plan estimates (e.g. D4 `:378`→`:424`, convertRequest `~1144`→`:1254`, PUT `~2137`→`:2152`). Cite actuals from the trace, and treat plan line numbers as hints only.

## Product nuance worth remembering

9. **D5 normalisation is provider-keyed, not api_type-keyed.** A row with `api_type=""` served by opencode-go (the only `ChatToResponsesConverter`) and carrying non-string tool content now sends a string where base sent the array. Wire unchanged (chat); this is AC2's intended fix, but it means "empty api_type stays byte-identical" is true at the *wire* level (and byte-level for every non-converter provider), not for opencode-go tool bodies. Carry it in release notes so nobody re-litigates it as a regression.
10. `make test` has no `-timeout` flag on its `go test ./...` line (Go default 10 m); the 300 s command-level wrapper is the binding cap. `pkg/proxy` took 166–169 s — fine, but close enough that any growth should trigger a pack split.
