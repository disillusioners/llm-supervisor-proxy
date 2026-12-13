# AC-10a full Go suite — HEAD run 2

HEAD: `4ea66db28272024b96727e65fbc2ee81c7d0e946` · Exit: 1 · wall: 175s · 2026-12-13T20:40:52Z
Command: `timeout 300 env HOME=/tmp/lpw-p3/suite-home go test -count=1 -timeout=240s ./...`
Baseline source: baseline _stable.txt

## Failed tests (this run)
```
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked
```

## Package-level FAIL lines
```
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/mcp	18.791s
```

## NET-NEW reds vs baseline: **0**
```
```

ok packages: 41 · raw log: `/tmp/lpw-p3/suite/run-2.log`
