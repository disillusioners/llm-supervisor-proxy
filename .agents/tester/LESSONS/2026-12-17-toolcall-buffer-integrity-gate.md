# Lessons — toolcall-buffer-integrity full house gate (2026-12-17, `fix/toolcall-buffer-integrity` @ 25e7219)

## 1. HOME quarantine hides Go's caches — pin GOMODCACHE/GOCACHE
**Symptom:** the first `make test` under `HOME=/tmp/<quarantine>` failed before running any test.
**Cause:** `GOMODCACHE` and `GOCACHE` default to `$HOME/go/pkg/mod` and `$HOME/.cache/go-build`; with HOME quarantined they point at an empty dir and, with `GOPROXY=off`, module resolution fails.
**Fix (environment only):** export `GOMODCACHE=<real home>/go/pkg/mod` and `GOCACHE=<real home>/.cache/go-build` alongside the quarantined HOME. The quarantine still absorbs the `~/.config/llm-supervisor-proxy/config.json` write the tests perform (a default config appeared under `/tmp/tci-home-e2e/.config/llm-supervisor-proxy/`, the real file's sha256 never moved).
**Cost:** one aborted run (~2 min). Recorded as POK `go-toolchain-02-home-quarantine-cache-pins`.

## 2. A cached house gate is not a house gate
`make test` run-1 carried 27 `(cached)` package result lines (shared GOCACHE from prior gates). Run-2 with `GOFLAGS+=-count=1` re-executed everything (427 s) and produced the same reds. **Rule for release gates here: always add `-count=1` (prior gates did the same on 2026-11-16) — check `grep -c '(cached)'` on the log before trusting it.**

## 3. Mutation red-set counts are claims — paste them, don't trust them
- M-1, M-2, M-4 each red exactly ONE named test (clause-scoped edits).
- M-3r (Guard 2 removed) reds **4 top-level tests** (`BufferOverflow`, `MiniMax2013Replay`, `NeverEmitsEmptyID{flush_path,overflow_path}`, `ScalarArgsFragmentIsNotComplete`) — the commission said 5. Counting subtests gives 6 FAIL lines; no counting yields 5 at tip. The guard is robustly covered either way; the discrepancy is reported at the top, not "fixed".
- The developer's note that a naive whole-predicate revert also reds `MiniMaxStreaming` + `EmitWhenComplete` was **refuted** twice (whole predicate → `return true`; exact base `isCompleteLocked` spliced): Guard 2 at emit time keeps those green. Clause-scoped mutation proofs are the right unit; "naive" reverts prove less than claimed.

## 4. Mock validator: positive-control the rule you rely on
`miniMaxValidateToolCallConversation` has a positive control for the duplicate-id 2013 (asserts the verbatim 400 text) but **none for the pairing 2013** — the tip only asserts the pass case (`status == 200`). Mutating the mock's pairing branch would stay green. The production guard is still mutation-proved (M-3r drives the replay red through the status check), so this is a test-quality advisory: each mock rule needs a test that fails when THAT rule alone is removed (same lesson as `llmproxy-review-lesson-toolcall-buffer-gate-review-2026-12-1`).

## 5. Flush force-emits incomplete slots that carry an id (pre-existing seam — report only)
Scalar/invalid args WITH an id never complete during streaming (Guard 1) but are force-emitted at Flush/overflow with the raw args string (`"arguments":"null"`, `{"a":{`). Base emitted them even earlier (mid-stream). Not worsened, outside the fix's scope (unpairable = empty id), and adjacent to the frozen follow-ups (#1 byte-level pin, #6 in-band error). Worth a mainline decision: should Flush drop non-object roots the way it drops empty ids?

## 6. In-band streaming 400 is typed `server_error` (frozen #6)
For `stream:true` the handler has already written SSE headers when `validateToolCallIDs` fails, so the client gets `200 text/event-stream` + `data: {"error":{"type":"server_error",…}}` (`handler.go:1610` hardcodes the type on the headersSent path), no `[DONE]`. Pre-existing; the commission's "200 + SSE in-band" statement holds, the type does not say `invalid_request_error`. Known follow-up #6.

## 7. Responses wire collapses absent → `"call_id":""` (frozen #8 adjacent)
`pkg/providers/responses.go` `call_id` is a plain `string` without omitempty, so the new `*string` nil-vs-`&""` distinction exists only on the chat wire; an ABSENT tool_call_id reaches the Responses upstream as `"call_id":""` exactly as at base. Not worsened; the shipped goldens only cover a present id.

## Worked
- Serialized Go chain on a RAM-saturated host (one Go run at a time, `-p=1 GOMAXPROCS=2`, sleep+retry on `budget-reservation-saturated`): zero refusals during the Go runs.
- Byte-verified `/tmp` exports (`git archive | tar -x`, `diff -rq` pristine↔working) let mutations and probes run without ever touching the worktree; restore proof after every mutation.
- Probes that PRINT (t.Logf raw chunks, status, headers, upstream-hit counters) turned "the test passes" into quotable evidence for 6a/6b/6e/7/8.
