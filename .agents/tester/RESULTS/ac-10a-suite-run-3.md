# AC-10a full Go suite — HEAD run 3

HEAD: `39c16473490bebd6bd804e2a36067251a4e46618` · Exit: 1 · wall: 176s · 2026-12-13T20:45:22Z
Command: `timeout 300 env HOME=/tmp/lpw-p3/suite-home go test -count=1 -timeout=240s ./...`
Baseline source: baseline _stable.txt

## Failed tests (this run)
```
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked
```

## Package-level FAIL lines
```
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/mcp	18.979s
```

## NET-NEW reds vs baseline: **0**
```
```

ok packages: 41 · raw log: `/tmp/lpw-p3/suite/run-3.log`
