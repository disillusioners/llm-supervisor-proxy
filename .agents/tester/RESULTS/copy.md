# copy — `pkg/store/database` — regex `TestCOPY_|TestFlattenTwinsParity|TestCredentialGroupShares_DeepCopyIsolation`

HEAD: `4609a5d85da12214f70280ceb01398acac2b1f18`
Command: `timeout 300 env HOME=/tmp/lpw-p3/leg-copy-home go test -count=1 -timeout=240s -v -run 'TestCOPY_|TestFlattenTwinsParity|TestCredentialGroupShares_DeepCopyIsolation' ./pkg/store/database/`
Exit: 0 · wall: 7s · 2026-12-13T20:22:16Z

```
=== RUN   TestCOPY_AddWritePath_CallerMapNotAliased
--- PASS: TestCOPY_AddWritePath_CallerMapNotAliased (0.59s)
=== RUN   TestCOPY_UpdateWritePath_CallerMapNotAliased
--- PASS: TestCOPY_UpdateWritePath_CallerMapNotAliased (0.59s)
=== RUN   TestCOPY_NilPreserveAndStrictGetters_Isolated
--- PASS: TestCOPY_NilPreserveAndStrictGetters_Isolated (0.60s)
=== RUN   TestCredentialGroupShares_DeepCopyIsolation
--- PASS: TestCredentialGroupShares_DeepCopyIsolation (0.60s)
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	2.408s
```

## Failure detail
```
```

Raw log: `/tmp/lpw-p3/legs/copy.log`
