# AC-10a full Go suite — HEAD run 1

HEAD: `f8394d0024836fae8488bac64d04d26792aa790d` · Exit: 1 · wall: 185s · 2026-12-13T20:33:47Z
Command: `timeout 300 env HOME=/tmp/lpw-p3/suite-home go test -count=1 -timeout=240s ./...`
Baseline source: NO-BASELINE

## Failed tests (this run)
```
--- FAIL: TestEngine_GetOrSelect_TOCTOU_CoolingReverify
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked
--- FAIL: TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA
```

## Package-level FAIL lines
```
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb	5.719s
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/mcp	18.555s
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	87.468s
```

## NET-NEW reds vs baseline: **UNKNOWN(no baseline stable file)**
```
--- FAIL: TestEngine_GetOrSelect_TOCTOU_CoolingReverify
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked
--- FAIL: TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA
```

ok packages: 39 · raw log: `/tmp/lpw-p3/suite/run-1.log`

## CORRECTED NET-NEW - duration-normalised baseline (2026-12-13T20:35:36Z)

The Phase-0 stable red set was recomputed with per-run durations stripped (the first computation intersected raw `--- FAIL:` lines and came out empty, hence `NETNEW=UNKNOWN` above). Source: `/tmp/lpw-p3/base/_stable.txt` = intersection of the 3 Phase-0 runs (2 entries).

### Corrected stable red set (2)
```
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked
```

### Raw `comm -13` (failed minus stable): 2
```
--- FAIL: TestEngine_GetOrSelect_TOCTOU_CoolingReverify
--- FAIL: TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA
```

### Adjudicated net-new: 2 (known-quarantined mcp redirect pair excluded from the raw set if present)
```
--- FAIL: TestEngine_GetOrSelect_TOCTOU_CoolingReverify
--- FAIL: TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA
```

### Run-1 provenance caveat
HEAD at run start: `f8394d0`. During the run window (20:30:42Z-20:33:47Z) HEAD advanced to `aca0747` (LBROWSER leg; Go files touched: 0) and the working tree gained uncommitted modifications: `.agents/tester/browser/phase3-browser.mjs`, `pkg/store/database/credential_group_hot_reload_shares_test.go` (last mtime 2026-12-13T20:32:03Z -> INSIDE the run window - compile-time content of that test file is NOT provably HEAD; re-run when the tree is quiescent).
