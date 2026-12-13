# store2 — `pkg/store/database` — regex `TestSTORE2_`

HEAD: `8851bf19044e65ca5d379d77755e4b3e724d046b`
Command: `timeout 300 env HOME=/tmp/lpw-p3/leg-store2-home go test -count=1 -timeout=240s -v -run 'TestSTORE2_' ./pkg/store/database/`
Exit: 1 · wall: 6s · 2026-12-13T20:27:25Z

```
=== RUN   TestSTORE2_08a_HotReload_FanOutRebuildsSelectorInProcess
--- PASS: TestSTORE2_08a_HotReload_FanOutRebuildsSelectorInProcess (0.40s)
=== RUN   TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA
--- FAIL: TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA (0.30s)
=== RUN   TestSTORE2_MixedVersion_OldBinarySQLReplaysOn037Schema
--- PASS: TestSTORE2_MixedVersion_OldBinarySQLReplaysOn037Schema (0.31s)
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	1.039s
```

## Failure detail
```
--- FAIL: TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA (0.30s)
=== RUN   TestSTORE2_MixedVersion_OldBinarySQLReplaysOn037Schema
2026/12/13 20:27:25 [grouplb] sticky group bindings are in-memory only — a restart clears all conversation affinity; in-flight conversations re-roll to a fresh member on their next request
2026/12/13 20:27:25 [WARN] [credentiallb] ModelsManager constructed without an event bus — engine invalidation limited to direct write-path calls
    mixed_version_replay_test.go:216: MIXED-VERSION REPLAY PASS: 037 schema accepted OLD SELECT/INSERT/UPDATE (3a71ae3); shares row "{\"cred-A\":60,\"cred-B\":40}" preserved under OLD UPDATE; OLD row reads legacy
--- PASS: TestSTORE2_MixedVersion_OldBinarySQLReplaysOn037Schema (0.31s)
FAIL
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	1.039s
FAIL
```

Raw log: `/tmp/lpw-p3/legs/store2.log`
