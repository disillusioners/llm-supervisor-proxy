# Ship Gate — Dual-Wire Upstream Support

- **Date:** 2026-12-14 (13:54–14:08 UTC)
- **Worktree:** `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-dual-wire`
- **Branch / HEAD:** `feature/dual-wire-upstream` @ `ab45e31f6a229fd4fb7713c8c86ce40b9f12349d` (base `83cfc22` = origin/latest)
- **Commission:** independent verification (ship gate) of the 5 "WHAT MUST BE TRUE" items + gate blocks A–F
- **VERDICT: PASS** — no ship blocker. All five ACs VERIFIED; gate acceptable-red only; zero net-new reds; zero tsc delta; bundle rebuilt byte-identical; browser leg PASS.
- **Tester stance:** every claim below is from the tester's own workers' runs, not developer reports. Read-only on the worktree except one scratch-copy mutant under `/tmp` (reverted by construction — WT never edited).

## Scope decision

Full gate warranted (cross-module: `pkg/proxy`, `pkg/providers`, `pkg/ui`, FE + embedded bundle; 39 files, +6633/−243). Nothing reduced.

## Worker map (9 parallel, one unit each)

| Node | Worker | Skill | Result |
|---|---|---|---|
| A gate block | `ca24f13b…` dw-gate | test-pack-execution | PASS (acceptable-red only) |
| B proxy matrix | `7fa5b729…` dw-matrix-proxy | test-pack-execution | PASS 20 tests / 45 subtests + 14 pins |
| B ui matrix | `c97c1d76…` dw-matrix-ui | test-pack-execution | PASS 6 tests / 34 subtests + 17 pins |
| C red mutant | `b7d91089…` dw-mutant | test-pack-execution | PASS (GREEN→RED→REVERT→GREEN) |
| D browser | `2a0efd96…` dw-browser | e2e-test | PASS `BROWSER: PASS` RC=0 |
| E FE gates | `e1522aa7…` dw-fe | test-pack-execution | PASS 669/669, tsc 18/9 exact |
| AC5 bundle | `913f7b1f…` dw-bundle | — | PASS sha256-identical |
| AC1/AC2/AC4 trace | `b3ff3efa…` dw-ac-trace | — | VERIFIED (all paths) |
| F hermeticity | `046be15f…` dw-hermeticity | — | PASS (no findings) |

## Per-AC results

### AC1 — every attempt uses the wire of the ROW it attempts; empty api_type stays on chat
**VERIFIED.** Executed matrix: `T4a`–`T4g` (chat→chat; chat→fallback→responses with a string tool output; responses→fallback→chat; responses+secondary main leg `/v1/responses`; secondary leg `/v1/responses`; chat+secondary never flips; cred-failover on a responses row) + `T5` hermetic coding-free2 repro + `T11` D8 characterisation (12-cell wire matrix, group-member rule, legacy rows). All PASS.
Code trace (actual line numbers at HEAD): `race_executor.go:715` guard is `mc != nil && mc.APIType != ""` — the old `SecondaryUpstreamModel == ""` clause survives only in the explanatory comment at `:690`; secondary swap `:613` (row HAS a secondary — different precondition) hoists the ROW flag `:621`; one seam at `:782` (`newProviderClientWithAPIType`), which for non-responses api_type returns the pre-existing `providers.NewProvider` (byte-identical chat lane, `:64-68`); fallback/cred-failover/group-member all resolve the attempted member row (`race_coordinator.go:444/:459/:479-481/:506-508`, `handler_groups.go:818-826` `directGetModel`→`GetModelNative`, group rewrite substitutes member IDs); `/v1/messages` uses `internal_handler.go:424 NewProviderWithAPIType(..., NormalizeAPIType(h.config.APIType))` with `h.config` = the per-hop row (`handler_anthropic.go:988→:1351→:424`). Zero `providers.NewProvider(` left on the request path (`grep` = zero hits); the only plain call is the admin TestModel probe (`pkg/ui/server.go:2738`, declared scope-out). Client model creates only `models[0]` (`handler_functions.go:197-205`).
**Documented nuance (designed, not a defect):** the D5 normalisation is *provider-keyed*, so a row with `api_type=""` served by **opencode-go** (the sole `ChatToResponsesConverter`) and carrying non-string tool content now sends a **string** where base sent the raw array. Wire is unchanged (chat); this body-level delta is exactly AC2's fix (the array was the upstream 400 trigger). For every non-converter provider — or already-string content — the path is byte-identical to base. *Recommend one release-note line.*

### AC2 — no non-string tool output reaches a chat→Responses converter on ANY path
**VERIFIED.** Sites enumerated and each shown to stringify: (1) ResponsesProvider wrap → `responses.go:314 responsesMapToolOutput`; (2) the single chat-wire D5 loop `race_executor.go:911-917` (`if !useResponses && chatWireConverter { Role=="tool" → NormalizeChatToolOutput }`), immediately after `convertToProviderRequest` (`:890`), no tool messages injected afterwards; (3) `/v1/messages` `convertRequest` (`:1254`, content switch `:1274-1294`, `default:` → `""`, `norm=chat_stringify`); (4) secondary + fallback hops share the single `executeInternalRequest` production call site (`:199`) → same D5 sequence; (5) opencode-go direct AND group-member: `req.modelID` is the member/own row id into the same resolution (`:615/:658`) and the flag comes from construction; (6) the translator package is client→chat / reasoning translation only — no chat→Responses upstream converter.
Executed: `T6` tool-output table 5 content shapes × 3 columns (18/18 subtests), `T6b` `/v1/messages` string tool output (array-with-non-text-block + object), `W2` group-path converter flag from the resolved member — all PASS.

### AC3 — `/v1/messages` honours api_type, both translator modes (SHIP GATE)
**VERIFIED.** `T7_AnthropicRoute_ResponsesRow_ResponsesWire` carries **both** `buffered` and `live-translator` subtests — both PASS; chat-row control PASS; `F3` minimax+responses construction refusal PASS. Per-hop construction proven by trace (AC1f).

### AC4 — admin switch: HOT, visible per leg, validated
**VERIFIED.** `T8` marker fields per leg (9 subtests incl. main/secondary/fallback/cred-failover), zero marker on construction failure, and `T8_HotFlip_NextRequestChangesWire` PASS. `T9` save-gate: minimax-family × `responses` ⇒ 400 at all four sites (POST/PUT/COPY/validate) incl. `minimax`/`MiniMax`/`MINIMAX`; nil/unresolvable credential ⇒ skip (no 400, no panic); `minimax`+`chat_completions` ⇒ accepted, no WARN; `9router|anthropic|gemini|typesafe`+unknown ⇒ WARN only; 15-type provider sweep with anti-shrink `wantCoverage=15`; COPY matrix (minimax source ⇒ 400; opencode-go source ⇒ 201 + APIType carried; chat source ⇒ unchanged). Single helper `gateAPITypeResponsesWire` (`server.go:2508-2527`) wired at `:1341/:1935/:2359/:2612`; refusal wording is the factory's own. Hot switch by code: PUT `:2152-2157` → `modelscache/models.go:1095` in-place swap → shared `ConfigSnapshot.ModelsConfig` (`handler.go:154/:177`) — no restart. Browser confirms end-to-end (T10-5, T10-6).

### AC5 — embedded bundle matches FE source at HEAD
**VERIFIED.** Scratch copy of HEAD (no WT writes, `node_modules` symlinked, offline `vite build`) produced all 4 files with **identical sha256** to the committed `pkg/ui/static` (`SettingsPage-CDBCzFpu.js`, `index-B_ZacRls.css`, `index-DyPRikQN.js`, `index.html`); no extra/missing file; `git status -- pkg/ui/static` empty. Markers present: `effective wire` ×1 and `model-row-wire-badge` ×1 in `assets/SettingsPage-CDBCzFpu.js`.

## Gate block A (Go)

| Item | Result |
|---|---|
| `timeout 300 make test` (run 1) | EXIT=2 — **sole** failures = the 2 quarantined pkg/mcp httpbin-403 tests (`handlers_api_test.go:1864/:1904`) |
| `GOFLAGS=-count=1 timeout 300 make test` (run 2, mandatory — run 1 cached `cmd`, `pkg/providers`, `pkg/proxy/*` subpkgs) | EXIT=2 — **zero `(cached)` lines**, same sole failures |
| `go build -o /tmp/dw-gate/dw-tester-bin ./cmd` (separate, unconditional) | EXIT=0, 27,410,211 B |
| `go vet ./...` | EXIT=0, empty output |
| `gofmt -l` over the 21-file changed Go set | **∅** (repo-wide 36 pre-existing, zero overlap) |
| Boundary fence `k8s/ .github/ pkg/store/database/migrations/ pkg/store/database/migrate.go pkg/config/` | **EMPTY** |
| Census gate | `registered=44 census-paths=45 — OK` (45th allow-listed; Makefile unchanged) |
| Flake suspects | not fired — `credentiallb ok`, `usage ok 53.248s`, `store/database ok 79.365s` (CloseLifecycle/PeakHourParity PASSED) |

Package detail: 31 `ok`, 6 no-test, 1 FAIL (pkg/mcp only). `pkg/proxy` 166.456 s (run 1) / 169.104 s (run 2), inside the 300 s cap.

## Net-new reds

**None.** Method: every failure at HEAD named (package, test, file:line); `pkg/mcp` tree hash is **bit-identical** base↔HEAD (`c345f0f64ebbb040ea69a285cb799425a2d25a61` both sides) ⇒ pre-existing by construction; no differing-tree package failed, so no base scratch run was owed. Third-party httpbin.org behaviour (server-side 403 before the proxy's classifier) matches QUARANTINE.md row 11 exactly.

## tsc delta

**None.** `npx tsc --noEmit` = **18 errors / 9 files**, per-file exactly: ModelsTab 6, SettingsPage 5, helpers 1, UsageChart 1, ModelUsageChart 1, MCPServersTab 1, ModelForm 1, CredentialsTab 1, EventLog 1. `tsc-baseline.txt` is **byte-unchanged vs base 83cfc22** (both 18/9) ⇒ zero new locations, none disappeared. (`fe_typecheck` expectation met exactly; the plan's claim that the branch edits `tsc-baseline.txt` did not materialise — it did not need to.)

## RED mutant proof (executed)

Scratch copy of HEAD (`git archive`), `NormalizeChatToolOutput` body replaced by `_ = converter; return content` (exact diff in worker report), `go vet ./pkg/providers` clean.
- GREEN-0: 18/18 subtests PASS.
- **RED:** `TestDualWire_T6_RedMutant_ConverterWireToolOutputIsStringified` FAIL + the converter-on column of `T6_ToolOutputTable` FAIL (text-parts, image-parts, object, null). **Stayed GREEN:** the chat-path guard `T6_RedMutant_ContextIsTheChatPath`, all 5 chat-pass-through cells, all 5 responses-wire cells. Exact intended attribution.
- Revert byte-identical → GREEN-1 PASS. WT untouched (status + diff + config hash `90bf2b01…` unchanged).

## Browser leg (D)

```
BROWSER: PASS
RC=0
```
(two runs, byte-identical assertions). `T10-1` seed → `T10-2` create via real UI (`readout="effective wire: main=responses · secondary=n/a"`, POST 201) → `T10-3` reload persistence → `T10-4` advisory WARN non-blocking → `T10-5` minimax+responses PUT 400 visible in UI + row unchanged → `T10-6` HOT flip **both directions** on the same server, no restart → `T10-7` chain badge `[responses]` → `T10-8` request-path `[API-TYPE] wire=responses` then `wire=chat_completions`. Ports 14561/14562 (>10000; 8088 in the harness's own forbidden list); dead local stub upstream only; zero orphan ports/PIDs; scratch wiped.

## FE gates (E)

`npm test` (offline, node_modules untouched): **63/63 files, 669/669 tests, 0 `×`**; `tsc-baseline.test.ts` 5/5 (parses `TOTAL_ERRORS=18` / `TOTAL_FILES=9` from the baseline file and asserts per-file exactness). New/changed feature files: `ModelForm.apiType.test.tsx` 22, `ModelsTab.apiType.test.tsx` 9, `FallbackChainEditor.wireBadge.test.tsx` 6 (NEW), `apiType.test.ts` 18 (NEW), `ApiTypeRadioGroup.test.tsx` 9.
*Commission-count discrepancy (non-blocking):* "ModelForm 1 / ModelsTab 6" does not match the landed files — no plain `ModelForm.test.tsx`/`ModelsTab.test.tsx` exist; the 1-test file is `ImgGenModelForm.apiType.test.tsx`.

## Hermeticity (F)

No fetched external hosts (only `example.invalid` fixture strings + loopback/httptest), no live store or real config path (tests quarantine `HOME`/`XDG_CONFIG_HOME` via `t.TempDir()`), **zero** `time.Sleep` in Go tests, fixed ports 14561/14562 (>10000, 8088 forbidden), no `.only`/stray prints/`debugger`, 8 dummy `"test-key"` fixtures (no real secrets), tree clean outside `.agents/`. Sole comment-residue hit (`dualwire_d8_characterisation_test.go:23`) is the intentional documented pre-change guard snippet used as the D8 baseline.

## Could not verify / stated gaps

1. `T7` buffered vs live-translator **internal equivalence** not audited beyond the tests' own assertions.
2. The responses wire on the **idle-hedge secondary spawn site** (upstream stall > idle_timeout) is not exercised by these tests — unchanged by this feature, but unproven here.
3. Unknown-provider-type × **dry-run validate** has no named test (shared-helper implication only; the four advisory identities are asserted on validate).
4. Case variants at the HTTP four-site level use lowercase `minimax` only (gate-level variants proven).
5. Browser harness retains no per-leg `server.log` lines on PASS — marker evidence is harness-summarised.
6. `-race` not run (not in the commission's scope).
7. AC1h nuance above: opencode-go + `api_type=""` + non-string tool content is stringified by design (provider-keyed D5).

## Ship blockers

**None.** Recommended release-note lines: (i) opencode-go chat-wire tool outputs are now always strings (fixes the upstream 400); (ii) minimax × `responses` now fails on every leg (previously only the secondary leg failed at construction).

## Infrastructure notes (not product findings)

- The 9-worker wave saturated the fleet RAM reservation (~5.8/6.0 GB). Three workers saw pre-start `budget-reservation-saturated` refusals and one saw cgroup OOM kills at 582 MiB / 279 MiB; **all retried cleanly**, nothing corrupted, no verdict affected. Anomalies filed by the workers (`bd662829`, `eac53281`, `1d0eee16`, + one minor). Future waves of Go-build workers should cap at ~5–6 concurrent.
- The worker bash shell is `/bin/sh` (dash): `${PIPESTATUS[0]}` is empty — exit codes must be captured as `cmd > log 2>&1; ec=$?`.
