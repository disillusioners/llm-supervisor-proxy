# RESULTS — 2026-12-17 — toolcall-buffer-integrity full house gates

**Commission:** verify-only gate for `fix/toolcall-buffer-integrity` (MiniMax 2013 class: proxy manufacturing/forwarding unpairable tool_calls). CRITICAL SUBSTRATE — verdict gates the landing.
**Worktree (W):** `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-toolcall-buffer-integrity` · branch `fix/toolcall-buffer-integrity` · tip `25e7219db7f9f0209ad9f83e3d63a4ca5c16ff93` · base `ecbe875` (origin/master v216 content) · `git diff --stat ecbe875..25e7219` = **14 files +1762/−55**, all under `pkg/`.
**Commits (7):** 1c42b25 → fb3e1b5 → faad872 → 687a59a → 4c63f3b → 233956d → 25e7219.
**Mode:** verify only. No source file modified, no commit, no push. All Go runs in byte-verified `/tmp` exports; W's tracked tree untouched (`HEAD` 25e7219… before/after; `.env` fence gitignored). Final `git -C W status --porcelain` before tester-doc writes: only `?? .agents/tester/RESULTS/2026-12-17-toolcall-buffer-integrity.md`. Tester docs written **uncommitted for the giter**: this RESULTS file, a PACKS.md gate note, a QUARANTINE.md row-11 reconfirmation, a LESSONS/ entry.

**Tester instance:** dispatch + aggregation only (no direct execution). **Workers:**

| Node | Worker | Instance | Skill |
|---|---|---|---|
| setup | tci-setup | `3cf771c6-6a0b-4370-9a08-bc5189020010` | none (infra) |
| Task 4 mock fidelity | tci-mock-fidelity | `9e312ec9-6ff5-419b-88a6-2d381e112201` | none (read-only) |
| Task 1 house gate → Task 2 -race → Task 3 mutations | tci-house-race | `bfc72bd7-abd0-4108-9263-4961de423123` | test-pack-execution |
| Task 5 edge probes | tci-edge-probes | `7b6b7388-de80-4a04-a652-c2030cace3b2` | test-pack-execution |
| Tasks 6–8 | tci-validation-wire | `bd2b73fd-5031-4da4-9625-8e873d89bf12` | test-pack-execution |

## Verdict

**PASS — GO for landing (verify-only gate; no source changed, nothing committed or pushed).**
- House gate `make test` **×2** (cached run + `-count=1` uncached run): EXIT=2 both, **sole reds = the 2 quarantined pkg/mcp httpbin tests** (base-identical on pristine ecbe875, proxy-env-independent); 6/6 import guards, census-gate OK; 41 packages ok.
- `-race` **PASS**: `pkg/toolcall` + `pkg/providers` (246 P / 0 F / 0 DATA RACE) and `pkg/proxy` tool-id/sticky/buffer subset (40 P / 0 F / 0 DATA RACE).
- `go vet ./...` EXIT=0 · `go build ./...` EXIT=0 · gofmt zero-new-drift (0 flags tip and base on the 14 changed files).
- Mutations: M-1, M-2, M-4 **exact** red sets; M-3r **robust** (4 top-level reds, not the claimed 5 — §Disagreements #1). Every restore proved clean.
- Edge probes: all fix invariants hold; index-mapping, same-index collision (#9) and whitespace-id acceptance **not worsened** vs base.
- Mock fidelity: **faithful on the three #150 load-bearing facts** (phantom shape, same assistant message, 2 calls / 1 result → pairing 2013 at base); leniencies documented (§Task 4).
- Validation path: 400 `invalid_request_error` with `messages[i]`+role+field pinned, 0 upstream hits, fail-fast on a 2-model chain (`PROVIDER_CALLS=0`), meter excluded for the local 400 / metered for a real upstream 400, sticky winner kept / invalidated correctly.
- Wire identity: chat wire clean (absent → no key; pins + Responses two-turn goldens PASS); happy path streaming + non-streaming tool calls intact (`{"city":"Paris"}`, `json.Valid`).

**No critical finding. No ship blocker.** Carried as known/advisory: stream:true in-band error typed `server_error` (frozen #6, pre-existing); Responses wire serializes an ABSENT id as `"call_id":""` (frozen #8 adjacent, pre-existing, not worsened); mock pairing-rule lacks a positive control (test-quality advisory); Flush force-emits incomplete slots that carry an id (pre-existing seam, report-only).

## Disagreements with the commission's stated claims (read first)

1. **M-3r red set is 4 top-level tests, not 5.** Observed (sorted): `TestToolCallBuffer_BufferOverflow`, `TestToolCallBuffer_MiniMax2013Replay`, `TestToolCallBuffer_NeverEmitsEmptyID` (subtests `flush_path` + `overflow_path` FAIL; `streaming_path` PASS because the id-wait still holds), `TestToolCallBuffer_ScalarArgsFragmentIsNotComplete`. 6 `--- FAIL` lines counting subtests. Guard 2 is robustly mutation-covered either way; the "5" is not reproducible at tip. The 1 SKIP in `pkg/toolcall` is `TestToolCallBuffer_MiniMaxFromLogFile` (skips on a missing log file) — unrelated to the empty-id paths; whether the developer's count included it is unproven.
2. **The developer's M-1 "naive whole-predicate revert also reds MiniMaxStreaming + EmitWhenComplete" claim is REFUTED** under both naive definitions: (a) whole predicate → `return true` reds exactly `[ArgsBeforeID_NotLost, ScalarFragmentWithID_NeverMarkedEmitted]`; (b) splicing BASE's exact `isCompleteLocked` reds the same two. `TestToolCallBuffer_MiniMaxStreaming` and `TestToolCallBuffer_EmitWhenComplete` stay green because Guard 2 (emit-time drop) still catches the empty-id slot. Not a defect — a claim mismatch.
3. **`make test` = 6 grep import guards + `census-gate` + `go test ./...`** (commission said "3 grep import guards"). Census-gate: `registered=44 census-paths=45 — OK`.
4. **Test name:** the M-4 survivor is `TestStickyInvalidation_RealUpstreamFailure_StillInvalidates` (no `LocalToolCallID400_` prefix).
5. **pkg/mcp 403 is httpbin.org server-side policy, not an egress proxy.** All proxy env vars are UNSET in this shell; `env -u` changes nothing; `curl https://httpbin.org/redirect-to?url=http://127.0.0.1:1/x` → `403 text/plain; charset=utf-8` body `Forbidden redirect target: redirect target is an internal address` while `/status/200` → 200. **A fully green `go test ./...` is NOT achievable in this environment regardless of proxy env.** The pair is QUARANTINE row 11 (deterministic, base-identical).

## Task 9 — Frontend (statement)

Backend-only change: **0 of the 14 changed files are under `pkg/ui/frontend/`**, 0 under `test/` (pack scripts). `make test` carries no FE gate (POK maketest-01; Makefile:51–85 = import guards + census-gate + `go test ./...`). Per blast radius, no FE gate (vitest/tsc/vite) was run — nothing FE could have moved. No web automation needed.

## Environment (binding, as applied)

- Go 1.26 cached toolchain: `PATH=$HOME/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH`, `GOTOOLCHAIN=local`, `GOPROXY=off`, `GOFLAGS='-mod=readonly -p=1'`, `GOMAXPROCS=2`. `go version` → `go1.26.0 linux/amd64`.
- **HOME quarantine** on every go run (`HOME=/tmp/tci-home-{house,race,mut,edge,e2e}`). Consequence found in Task 1: quarantine relocates Go's default caches → **`GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build` must be pinned explicitly** (first `make test` attempt failed on this; environment correction only). Real `~/.config/llm-supervisor-proxy/config.json` sha256 `90bf2b01cbed60c4aaab6c0f47ddaa0a6fc26a1ebe0c440f56948e13bfc30bdb` **identical before/after every task**.
- Scratch exports (byte-verified): `P=/tmp/tci-pristine-25e7219`, `S=/tmp/tci-25e7219` (`diff -rq P S` empty at setup and after every task), `B=/tmp/tci-ecbe875` (1321 files, unchanged).
- Fleet RAM guard saturated: `budget-reservation-saturated` refusals ×6 during setup (fleet_remaining −726 MB … +258 MB), all recovered by sleep+retry (120 s); **zero refusals during the Go runs**. Strictly one Go test at a time (serialized chain). Shell is dash (no `PIPESTATUS`/`${!VAR}` → `bash -c`).

## Task 1 — HOUSE GATE `make test` @ 25e7219 — **PASS**

```
cd W && HOME=/tmp/tci-home-house GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build \
  GOFLAGS='-mod=readonly -p=1' GOMAXPROCS=2 timeout 1800 make test > /tmp/tci-house-make-test-1.log 2>&1
→ EXIT=2 · wall 6m14s (03:14:44Z→03:20:58Z)
```
- Import guards **6/6 PASS**; census-gate `registered=44 census-paths=45 — OK`.
- Packages: **ok=41 · FAIL=1 (`pkg/mcp`) · no-test-files=4** (root, `pkg/identity`, `pkg/logger`, `scripts`). `pkg/proxy ok 166.358s`; `pkg/mcp FAIL 18.617s`.
- Sole reds (QUARANTINE row 11):
```
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked (0.83s)
    handlers_api_test.go:1864: Error should mention redirect rejection, got: Unexpected response: status=403, content-type=text/plain; charset=utf-8
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked (0.76s)
    handlers_api_test.go:1904: Error should mention redirect rejection, got: Unexpected status: 403
```
- Timeout note: command-level `timeout 1800` (documented override of the 5-min pack cap — the gate's meaning is the single full `go test ./...` backing ensure.md Critical; project fallback would be the Pack A/B release slices).

**(a) Pre-existing proof** — same command on pristine base and tip:
```
cd /tmp/tci-ecbe875 && HOME=… timeout 600 go test ./pkg/mcp/ -run 'TestHandleTestMCPServerDirect' -count=1 -v   → EXIT=1 · 32s
cd /tmp/tci-25e7219 && HOME=… timeout 600 go test ./pkg/mcp/ -run 'TestHandleTestMCPServerDirect' -count=1 -v   → EXIT=1 · 28s
```
Signature **SAME** on base and tip: `handlers_api_test.go:1864/:1904`, identical assertion text, identical `403 text/plain; charset=utf-8`.

**(b) Egress-proxy neutralisation:**
```
cd /tmp/tci-25e7219 && env -u HTTP_PROXY -u HTTPS_PROXY -u http_proxy -u https_proxy -u ALL_PROXY -u all_proxy \
  HOME=… timeout 600 go test ./pkg/mcp/ -run 'TestHandleTestMCPServerDirect' -count=1 -v   → EXIT=1 · 17s · same two, same signature
curl -sS -o /dev/null -w 'status=%{http_code} ctype=%{content_type}\n' 'https://httpbin.org/redirect-to?url=http://127.0.0.1:1/x'   → status=403 ctype=text/plain; charset=utf-8
curl -sS 'https://httpbin.org/redirect-to?url=http://127.0.0.1:1/x' | head -c 300   → Forbidden redirect target: redirect target is an internal address
curl -sS -o /dev/null -w 'status=%{http_code}\n' https://httpbin.org/status/200   → status=200
```
**Verdict (b):** still red without proxy env; the 403 is httpbin's server-side policy. Fully green `go test ./...` is **not achievable** in this environment under any proxy env; the second full run was therefore not performed. The house gate's meaning here = "everything green except the two quarantined third-party tests" — the project's established acceptable-red.

**Uncached re-run** (run 1 carried 27 `(cached)` package lines → `-count=1`):
```
cd W && HOME=/tmp/tci-home-e2e GOFLAGS='-mod=readonly -p=1 -count=1' GOMAXPROCS=2 GOMODCACHE=… GOCACHE=… timeout 1800 make test > /tmp/tci-house-make-test-2-uncached.log 2>&1
→ EXIT=2 · 427 s · ok=41 · no-test-files=4 · FAIL=1 (pkg/mcp 18.143s) · pkg/proxy ok 158.259s
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked (0.90s)
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked (0.81s)
```
Same two tests, same `:1864/:1904` signature. **gofmt**: `gofmt -l` on the 14 changed files → 0 flags at tip, 0 at base (NEW drift = none).

## Task 2 — `-race` (first ever on this branch) — **PASS**

```
go test ./pkg/proxy/ -list 'ToolCallID|ValidateToolCall|LocalValidation|Sticky|ToolCallBuffer'   → 40 names (incl. TestStickyInvalidation_LocalToolCallID400_KeepsWinner, TestStickyInvalidation_RealUpstreamFailure_StillInvalidates)
R1: cd S && HOME=/tmp/tci-home-race timeout 900 go test -race ./pkg/toolcall/ ./pkg/providers/ -count=1 -timeout=600s -v   → EXIT=0 · 2m01s
    ok …/pkg/toolcall 1.189s · ok …/pkg/providers 2.025s · PASS=246 FAIL=0 SKIP=1 · 0 `WARNING: DATA RACE`
R2: cd S && HOME=/tmp/tci-home-race timeout 900 go test -race ./pkg/proxy/ -run 'ToolCallID|ValidateToolCall|LocalValidation|Sticky|ToolCallBuffer' -count=1 -timeout=600s -v   → EXIT=0 · 3m21s
    ok …/pkg/proxy 68.677s · PASS=40 FAIL=0 SKIP=0 · 0 `WARNING: DATA RACE`
```
Anti-vacuity: 40 listed = 40 executed (no gaps). `diff -rq P S` empty before/after. pkg/credentiallb TOCTOU flake not in scope, not chased.

## Task 3 — Mutation proofs (scratch S, restored from P each time) — **PASS** (one count discrepancy, §Disagreements #1/#2)

Baselines (unmutated): `go test ./pkg/toolcall/ -count=1 -v` → ok 0.032s, 33 PASS / 0 FAIL / 1 SKIP; `go test ./pkg/proxy/ -run 'TestStickyInvalidation' -count=1 -v` → ok 0.221s, 2 PASS.

| Mutation | Edit (file:line) | vet | Result | EXACT top-level red set | Restore |
|---|---|---|---|---|---|
| **M-1** root-type switch only → `return true` (id-wait intact) | `pkg/toolcall/buffer.go:293-300` | 0 | FAIL 0.031s (32P/1F) | `[TestToolCallBuffer_ScalarFragmentWithID_NeverMarkedEmitted]` ✅ exact | `diff -q` + `diff -rq` clean |
| M-1-naive (optional) whole predicate → `return true` | `buffer.go:285-300` | 0 | FAIL (31P/2F) | `[TestToolCallBuffer_ArgsBeforeID_NotLost, TestToolCallBuffer_ScalarFragmentWithID_NeverMarkedEmitted]` — MiniMaxStreaming/EmitWhenComplete **NOT** red | clean |
| **M-2** id-wait removed (`if builder.ID == "" { return false }`) | `buffer.go:285-287` | 0 | FAIL 0.041s (32P/1F) | `[TestToolCallBuffer_ArgsBeforeID_NotLost]` ✅ exact | clean |
| **M-3r** Guard 2 removed (empty-id drop in `emitToolCall`) | `buffer.go:320-323` | 0 | FAIL 0.035s (29P/4F) | `[TestToolCallBuffer_BufferOverflow, TestToolCallBuffer_MiniMax2013Replay, TestToolCallBuffer_NeverEmitsEmptyID{flush_path,overflow_path}, TestToolCallBuffer_ScalarArgsFragmentIsNotComplete]` — **4 top-level, not 5** | clean |
| **M-4** sticky skip removed (`&& !isLocalValidationFailure(req.GetError())` deleted) | `pkg/proxy/race_coordinator.go:1353` | 0 | FAIL 0.217s (1P/1F) | `[TestStickyInvalidation_LocalToolCallID400_KeepsWinner]` ✅ · `…RealUpstreamFailure_StillInvalidates` PASS ✅ | clean |

M-1-base (Task 5 worker, spliced base's `isCompleteLocked`): red = `[TestToolCallBuffer_ScalarFragmentWithID_NeverMarkedEmitted, TestToolCallBuffer_ArgsBeforeID_NotLost]` → refutes the naive-revert note (see §Disagreements #2). Final `diff -rq P S` → empty after all mutations.

## Task 4 — Mock fidelity (`miniMaxValidateToolCallConversation`, `pkg/toolcall/buffer_integrity_test.go:207`) — **FAITHFUL on the #150 load-bearing facts; lenient in 3 documented ways (advisory 🟢)**

- **(a) Adjacency — NOT enforced for non-tool messages.** FIFO `pending` walk (`:229-261`) with no `default:`; a `user`/`system` message between the assistant `tool_calls` and the `tool` result is ACCEPTED although the doc (`:194-197`) says "immediately follow". An intervening *assistant* turn (even with no tool_calls) → 400 (`:233-235`).
- **(b) One result per id — enforced.** Missing at end-of-conversation (`:265-267`) or at the next assistant turn (`:233-235`) → 400; duplicate (FIFO head mismatch `:256-258`) → 400.
- **(c) IDs.** Empty → 400 but with the *duplicate-id* text (`:239`); absent/null decodes to `""` → rejected (stricter than the proxy's own absent-id rule `tool_call_id_validation.go:104-107` — frozen follow-up #8); `function.name` never checked (the phantom's 2nd tell passes).
- **(d) Error body.** `400 {"error":{"message":"tool call result does not follow tool call (2013)"}}` / `…duplicate tool_call id: <id> (2013)` — message texts match the incident strings verbatim (`:39`, `:44`); envelope `type`/`code` invented (no captured MiniMax chat-400 body exists in-repo — unverifiable).
- **(e) Verdict:** TOO LENIENT in the respects above; also stricter than documented on FIFO result order and conversation-global id uniqueness. The mock validates a test-built client map (`mock.post` `:176-189`), never the proxy's forwarded bytes; the proxy-lane upstream mock (`tool_call_id_validation_test.go:47-56`) always 200s.
- **(f) #150 replica — faithful in the three load-bearing respects:** phantom `{id:"", name:"", arguments:"475075"}` (slot 0, no id/name) in the SAME assistant message as a real call (`simulateClientTurn` `:132`), 2 declared / 1 paired (falsy-id blind spot `:134-137`) → pairing 2013 at base; tip asserts `assertNoEmptyID` (`:539`) + mock 200 (`:545-547`). Reconstruction from prose (capture never on disk; `475075` appears nowhere else in the repo); real call invented (`call_x`/`finalize_house_gate`); `index` unmodelled; upstream side is a 3-message conversation.
- **(g) Positive control:** duplicate-id rule HAS one (`:557-582`, asserts verbatim 400 text). Pairing rule has NO positive control at the tip (only the pass case asserted) — mutating the mock's pairing branch would stay green. Advisory: the production guard is still mutation-proved (M-3r).

## Task 5 — Edge cases (throwaway probes `TestProbe_*` in S, tip vs base) — **PASS**

Shipped-coverage (E = edge case): E1 scalar fragments PARTIAL (`ScalarArgsFragmentIsNotComplete:293`, `ScalarFragmentWithID_NeverMarkedEmitted:359` — only the `475075` scalar) · E1b object-prefix NOT COVERED · E2 index variants NOT COVERED (only `IndexBoundsValidation` neg/>99) · E3 same-index collision NOT COVERED · E4 whitespace id NOT COVERED · E5 args-before-id PARTIAL (`ArgsBeforeID_NotLost:413`) · E6 never-id'd Flush/overflow PARTIAL (`NeverEmitsEmptyID:451`; drop log + 2nd-Flush latch not asserted) · E7 multi-call PARTIAL (`MultipleToolCalls`, `MiniMaxInterleavedArguments`; no `json.Valid`/string-args assertion) · E8 stream:true/false = code citation · E9 PARTIAL. Baseline SKIP: `TestToolCallBuffer_MiniMaxFromLogFile` (missing log file).

Probe run (tip): `go test ./pkg/toolcall/ -run 'TestProbe_' -count=1 -v` → **all PASS**, `ok … 0.023s`. Key observations (verbatim from `t.Logf`):

| Case | Tip | Base | Not worsened? |
|---|---|---|---|
| E1 `null`/`""`/`"x"`/`true`/`0`/`1e5` (id-first, single fragment) | streaming **0 emitted**; **Flush force-emits 1** with args = the scalar verbatim (e.g. `{"Index":0,"ID":"call_e1","Name":"f","Arguments":"null"}`) | 1 emitted mid-stream | intended (Guard 1) |
| E1b `{"a":`+`{`+`}` → `{"a":{}` ; lone `{"a":` | 0 streaming; Flush emits `{"a":{}` / `{"a":` verbatim | identical | ✅ pre-existing (REPORT ONLY) |
| E2 index absent / `null` / `"abc"` | slot 0, 1 emitted intact | identical | ✅ slot-0 mapping pre-existing |
| E3 same-index collision (call_A then call_B on index 0) | id overwritten → `call_B`, args `{{`, 1 at Flush | identical | ✅ KNOWN #9 |
| E4 whitespace id `"   "` | emitted with id `"   "` | identical | ✅ pre-existing acceptance |
| E5a args `{"a` → `":1` → id `call_z` → `}` | exactly 1 emitted `{ID:call_z Name:bind Arguments:{"a":1}}` | — | ✅ O-1 |
| E5b complete `{}` no id → Flush | 0 emitted + `[WARN] [TOOL-BUFFER] dropping tool_call[0]: empty id (unpairable call) model=minimax-m2 request=probe-e5b` | — | ✅ |
| E5c id arrives AFTER Flush | **LOST** (slot latched `hasEmitted`) → 0 | — | report-only (latch by design) |
| E6 never-id'd at Flush / overflow (maxSize 15) | 0 emitted; drop log captured on both paths; **second Flush 0 (latched)**; Flush remainder 0 | — | ✅ |
| E7 interleaved 0a/1a/0b | 2 emitted (`call_2` `[]` then `call_1` `{"x":1}`), args are strings, `json.Valid`=true | — | ✅ |
| E9 phantom (idx 0, args-only) + real (idx 1) | exactly 1 emitted (real, intact); phantom dropped with log; Flush 0 | — | ✅ drop does not poison the stream |

E8: buffer instantiated only on streaming paths — `pkg/proxy/race_executor.go:1309` and `pkg/proxy/internal_handler.go:658` (after `Content-Type: text/event-stream`); stream:false never enters it.

**REPORT-ONLY adjacent hazard (not in the fix's scope, not worsened):** an incomplete slot that HAS an id (scalar or invalid args) survives to Flush and is force-emitted with the raw args string — at base the same slot was emitted even earlier (mid-stream). The Flush/overflow seam is the deliberately-untouched post-emission truncation seam.

Restore: `diff -rq P S` empty; B still 1321 files; probes deleted; post-restore `go test ./pkg/toolcall/` → ok 0.032s.

## Task 6 — Validation path end-to-end — **PASS** (one known finding: in-band error type, frozen #6)

R6 `cd S && go test ./pkg/proxy/ -run 'ToolCallID|ValidateToolCall|LocalValidation|Sticky|ToolCallMetering|Metering' -count=1 -v -timeout=240s` → **EXIT=0**, `ok … pkg/proxy 32.881s`. All matched PASS incl. `TestStickyInvalidation_*` (2), `TestLocalValidationFailure_IsNotMeteredAsUpstreamError`, `TestMeterAttemptError_LocalValidationDiscriminator`, `TestValidateToolCallIDs[_MessageWording]`, `TestConvertToProviderRequest_*`, `TestRaceCoordinator_{Unpairable,NonString}ToolCallID_Returns400`.

- **6a stream:false 400 shape** (probe `TestProbe_400Body` via `HandleChatCompletions`; the shipped test prints only the message, `tool_call_id_validation_test.go:395`):
```
STATUS=400  CONTENT-TYPE="application/json"  UPSTREAM_HITS=0
{"error":{"type":"invalid_request_error","message":"failed to convert request: invalid tool_call id: messages[2]: role='tool' message has an EMPTY tool_call_id — a tool result must carry the id of the tool call it answers"}}
```
Status ✅ · type `invalid_request_error` ✅ · message pins `messages[2]` + `role='tool'` + field ✅.
- **6b stream:true, same bad request** (probe `TestProbe_StreamTrueInBand`; no stream case is shipped — `grep -n stream` shows only `"stream":false` at `:368/:421`):
```
STATUS=200  CONTENT-TYPE="text/event-stream"  UPSTREAM_HITS=0
BODY=": connected\n\ndata: {\"error\":{\"type\":\"server_error\",\"message\":\"failed to convert request: invalid tool_call id: messages[2]: role='tool' message has an EMPTY tool_call_id — …\"}}\n\n"
IS_SSE=true  ENDS_WITH_DONE=false
```
"200 + SSE headers, in-band" **CONFIRMED**; the in-band `type` is **`server_error`**, not `invalid_request_error` (`handler.go:1610` hardcodes `models.ErrorTypeServerError` on the headersSent path); no `data: [DONE]`. **Known follow-up #6 (in-band error) — not introduced by this branch, report-only.**
- **6c Meter exclusion** (`tool_call_id_metering_test.go`): local 400 → `pending != 0 → Fatal` (`:83`), `Flush → 0 keys` (`:86`), `SELECT COUNT(*) … n != 0 → Fatal` (`:93`), `hits != 0 → Fatal` (`:78`) — `--- PASS: TestLocalValidationFailure_IsNotMeteredAsUpstreamError`. Real same-status upstream error → `pending != 1 → Fatal` (`:146`), log `[ERROR-METER] upstream error model=m-tc status=400 fingerprint=c014db08… count=1 sample="real upstream 400"` — `--- PASS: TestMeterAttemptError_LocalValidationDiscriminator`.
- **6d Sticky**: `TestStickyInvalidation_LocalToolCallID400_KeepsWinner` — `:67 sticky.Get → glm-agentic`, `[STICKY] success recorded … model=glm-agentic`, no `invalidated` line — PASS. `TestStickyInvalidation_RealUpstreamFailure_StillInvalidates` — `:93 sticky.Get → absent`, `[STICKY] invalidated … reason=attempt_failure` — PASS.
- **6e Chain fail-fast**: shipped `hits == 0` (`tool_call_id_validation_test.go:396-398`, `:458-460`; metering `:78`) + log `advance ended — no untried target or client-attributable failure; chain end, terminal`. Probe `TestProbe_FailFast_SecondMemberNeverStarted` (2-model chain, counting scripted provider): `PROVIDER_CALLS=0` (local 400 never starts m2), `FINAL_STATUS=400 TYPE="invalid_request_error"`; control well-formed body on the same chain → `PROVIDER_CALLS=1`.

## Task 7 — Wire identity — **PASS** on the chat wire; Responses wire collapses absent → `"call_id":""` (pre-existing, frozen #8 adjacent)

- R7a `go test ./pkg/providers/ -run 'ToolCallID|Responses' -count=1 -v` → **EXIT=0**, all PASS incl. `TestChatMessage_ToolCallIDWireShape`, `TestChatMessage_ToolCallIDAbsentIsByteIdentical`, `TestToolCallIDValue`, `TestResponsesRequest_Golden_ToolLoopReplay`, `TestResponsesRequest_KeyMatrix`, all `TestResponsesNonStream_*`.
- R7b `go test ./pkg/proxy/ -run 'ResponsesLane_.*TwoTurnToolLoop|Pin|WireIdentity' -count=1 -v` → **EXIT=0**: `TestResponsesLane_Stream_TwoTurnToolLoop` PASS, `TestResponsesLane_NonStream_TwoTurnToolLoop` PASS, `TestStickyOrder_Invalidate_NonWinnerFailureKeepsPin`, `TestAnthropicLiveStream_PingOnlyDoesNotCommit`, `TestAnthropicEventIsPing` PASS.
- Pin assertions: `interface_tool_call_id_test.go:30-32, :47-57` — absent → no key, `&""` → key with `""`, `&"id"` → key with id (unmarshal-level, so `null` cannot pass); `:67-74` `strings.Contains(raw, "tool_call_id")` must be false for a message with no id. Responses golden (`responses_request_test.go:150-159`) compares the whole outbound body carrying `"call_id":"call_1"` on `function_call` + `function_call_output`. Shapes pinned: absent / present non-empty / present empty (chat wire); `null` only implicitly.
- Forwarded-body probe (`TestProbe_ForwardedAbsentID`, production path `captureResponsesRequest`):
```
CHAT_WIRE_ABSENT={"role":"tool","content":"ok"}                      ← no tool_call_id key ✅
CHAT_WIRE_EXPLICIT_EMPTY={"role":"tool","content":"ok","tool_call_id":""}
RESPONSES_FORWARDED_ABSENT={"model":"gpt-test","input":[…,{"type":"function_call_output","call_id":"","output":"ok"}],…}
RESPONSES_FORWARDED_EXPLICIT_EMPTY=… same "call_id":""
```
No `"tool_call_id":null` anywhere. **Finding (🟠 advisory, pre-existing):** on the Responses wire `call_id` is a plain `string` without omitempty (`responses.go:200-213, :308-314`), so an ABSENT id serializes as `"call_id":""` — the new `*string` nil-vs-`&""` distinction exists only on the chat wire. Base (`ToolCallID string`) produced the same `""`, so **not worsened**; belongs to frozen follow-up #8 (absent-id asymmetry). The shipped goldens do not cover the Responses-wire absent case.

## Task 8 — Happy-path regression through the proxy — **PASS**

- `go test ./pkg/proxy/ -run 'ToolCallBuffer' -count=1 -v` → EXIT=0 but `no tests to run` (those tests live in `pkg/toolcall`). Closed in the follow-up: `go test ./pkg/toolcall/ -run 'ToolCallBuffer' -count=1 -v` → **33 PASS / 0 FAIL** (`ok … 0.031s`); proxy-side `go test ./pkg/proxy/ -run 'TestBufferMaxToolCallLimits' -count=1 -v` → **PASS**.
- Probe `TestProbe_HappyPathStreaming` (`HandleChatCompletions` + loopback httptest upstream; id-first `call_h1`/`get_weather`, args fragments `{"city":` + `"Paris"}`, finish + `[DONE]`): exactly **1** tool_call reaches the client — raw chunk verbatim:
`{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{\"city\":\"Paris\"}","name":"get_weather"},"id":"call_h1","index":0,"type":"function"}]},"index":0}],"created":1797480161,"id":"chatcmpl-…","model":"test-upstream-model","object":"chat.completion.chunk"}` — `ASSEMBLED_ARGUMENTS="{\"city\":\"Paris\"}"` == `{"city":"Paris"}`, `json.Valid` true, chunk valid JSON.
- Probe `TestProbe_HappyPathNonStreaming`: client sees `id="call_n1" name="get_weather" arguments="{\"city\":\"Paris\"}"` — byte-identical to the upstream argument string, valid JSON.
- Probes deleted; `diff -rq P S` empty; config sha unchanged (`/tmp/tci-home-e2e/.config/llm-supervisor-proxy/config.json` = the 1736-byte default the tests created under the QUARANTINED HOME — real config untouched). One probe-only expectation correction (pass the handler directly instead of a separate httptest server); no production edits.

## ensure.md status (`.agents/tester/rules/ensure.md`, read-only)

| Requirement | Tier | Status | Evidence |
|---|---|---|---|
| All Go unit tests pass (`go test ./...`) | Critical | **PASS-with-quarantine** | Task 1: 41 ok / 1 FAIL = the 2 quarantined httpbin tests (base-identical, third-party, QUARANTINE row 11) / 4 no-test-files. House-gate override: `timeout 1800` (full-suite semantics). |
| `go vet ./...` passes | Critical | **PASS** | `cd S && go vet ./...` → EXIT=0, 24 s, empty output. |
| Full project builds | Critical | **PASS** | `cd S && go build ./...` → EXIT=0, 6 s, empty output. |
| gofmt zero-new-drift (project convention) | convention | **PASS** | 14 changed files: 0 flags at tip, 0 at base. |
| `tsc --noEmit` zero NEW errors vs baseline | Critical | **N/A (not moved)** | 0 FE files in the diff; baseline file untouched; `make test` has no FE gate. |
| No race conditions detected (nice-to-have) | Nice-to-have | **PASS (scoped)** | Task 2: `-race` clean on all touched packages + the proxy tool-id/sticky/buffer subset. |
| Peak-hour items (Important) | Important | N/A | unrelated to this change set (blast radius). |

## Known follow-ups (leader-ruled, frozen — reported as KNOWN, not failures)

#1 byte-level pin · #2 race_reason label · #3 index renumbering · #4 /v1/messages validator · #6 in-band error · #7 stored-phantom replay · #8 absent-id asymmetry (touched by Task 4c: mock treats absent as empty; proxy leaves absent alone) · #9 same-index latch (confirmed not worsened, E3) · #10 hoist validation · #11 request id in drop log (note: the drop log at tip DOES carry `model=` + `request=` — `dropping tool_call[%d]: empty id (unpairable call) model=… request=…`; the follow-up's remaining scope is for the leader to confirm).

## Scope decision

Full house gate run — **warranted**: critical substrate (every ensemble LLM turn), release gate, leader required "full house gates". No reduction. ensure.md's literal `go test ./...` was executed as commissioned (single house-gate run under `timeout 1800`, HOME-quarantined, `-p=1 GOMAXPROCS=2`) rather than as the Pack A/B release slices — both forms are the same test set; the single run is what the commission named.

## Environment incidents

- 6 × `budget-reservation-saturated` refusals during setup (fleet_remaining −726,864,692 … +258,539,519), recovered by sleep 60–120 s + retry; none during Go runs.
- First `make test` attempt failed: HOME quarantine hid Go's module/build caches → fixed by pinning `GOMODCACHE`/`GOCACHE` (environment only).
- First archive attempt refused by the git guard (`git_path_unexpanded`, `$W` unexpanded) → literal paths.
- dash shell: `${PIPESTATUS[0]}`/`${!VAR}` unusable → `bash -c` / no pipes for exit codes.
