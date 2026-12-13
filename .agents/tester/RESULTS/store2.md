# store2 — `pkg/store/database` — regex `TestSTORE2_`

HEAD: `875aa941413c5e62d75446469944dfc14c8b718a`
Command: `timeout 300 env HOME=/tmp/lpw-p3/leg-store2-home go test -count=1 -timeout=240s -v -run 'TestSTORE2_' ./pkg/store/database/`
Exit: 0 · wall: 7s · 2026-12-13T20:34:32Z

```
=== RUN   TestSTORE2_08a_HotReload_FanOutRebuildsSelectorInProcess
--- PASS: TestSTORE2_08a_HotReload_FanOutRebuildsSelectorInProcess (0.48s)
=== RUN   TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA
--- PASS: TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA (0.40s)
=== RUN   TestSTORE2_MixedVersion_OldBinarySQLReplaysOn037Schema
--- PASS: TestSTORE2_MixedVersion_OldBinarySQLReplaysOn037Schema (0.40s)
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	1.302s
```

## Failure detail
```
```

Raw log: `/tmp/lpw-p3/legs/store2.log`
