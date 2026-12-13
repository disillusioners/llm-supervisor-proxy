# store1c — `pkg/store/database` — regex `TestSTORE1C_`

HEAD: `776ae100a868d620296053283d9cb3a491e9f9c0`
Command: `timeout 300 env HOME=/tmp/lpw-p3/leg-store1c-home go test -count=1 -timeout=240s -v -run 'TestSTORE1C_' ./pkg/store/database/`
Exit: 0 · wall: 6s · 2026-12-13T20:15:21Z

```
=== RUN   TestSTORE1C_01c_SharesRoundTrip
--- PASS: TestSTORE1C_01c_SharesRoundTrip (0.32s)
=== RUN   TestSTORE1C_06c_UpdateNilPreservesShares
--- PASS: TestSTORE1C_06c_UpdateNilPreservesShares (0.30s)
=== RUN   TestSTORE1C_05f_MalformedSharesWarnOnce
--- PASS: TestSTORE1C_05f_MalformedSharesWarnOnce (0.30s)
=== RUN   TestSTORE1C_09a_SnapshotsEqual_SharesTable
=== RUN   TestSTORE1C_09a_SnapshotsEqual_SharesTable/shares-only-delta
=== RUN   TestSTORE1C_09a_SnapshotsEqual_SharesTable/nil-vs-empty-are-equal
=== RUN   TestSTORE1C_09a_SnapshotsEqual_SharesTable/populated-equal
=== RUN   TestSTORE1C_09a_SnapshotsEqual_SharesTable/populated-different
--- PASS: TestSTORE1C_09a_SnapshotsEqual_SharesTable (0.00s)
=== RUN   TestSTORE1C_09b_ReconcileSharesOnlyDelta
--- PASS: TestSTORE1C_09b_ReconcileSharesOnlyDelta (0.31s)
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	1.245s
```

## Failure detail
```
```

Raw log: `/tmp/lpw-p3/legs/store1c.log`
