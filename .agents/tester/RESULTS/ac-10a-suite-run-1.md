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
