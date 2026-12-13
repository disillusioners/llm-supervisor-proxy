# apia — `pkg/ui` — regex `TestAPIA_|TestCredentialGroupSharesAPI_`

HEAD: `e839856ff34cb92ec7f9c8120887aa616e878fc3`
Command: `timeout 300 env HOME=/tmp/lpw-p3/leg-apia-home go test -count=1 -timeout=240s -v -run 'TestAPIA_|TestCredentialGroupSharesAPI_' ./pkg/ui/`
Exit: 0 · wall: 7s · 2026-12-13T20:16:39Z

```
=== RUN   TestAPIA_PUTReplaceEchoEqualsRereadRow
--- PASS: TestAPIA_PUTReplaceEchoEqualsRereadRow (0.29s)
=== RUN   TestAPIA_PUTPreserveOmittedAndNull
=== RUN   TestAPIA_PUTPreserveOmittedAndNull/omitted
=== RUN   TestAPIA_PUTPreserveOmittedAndNull/explicit-null
--- PASS: TestAPIA_PUTPreserveOmittedAndNull (0.30s)
=== RUN   TestAPIA_PUTClearStoresNull
--- PASS: TestAPIA_PUTClearStoresNull (0.31s)
=== RUN   TestAPIA_LegacyCreateExactKeySet
--- PASS: TestAPIA_LegacyCreateExactKeySet (0.31s)
=== RUN   TestAPIA_RejectionOrderDeterministic
=== RUN   TestAPIA_RejectionOrderDeterministic/per-member-negative-first
=== RUN   TestAPIA_RejectionOrderDeterministic/per-member-ceiling-first
=== RUN   TestAPIA_RejectionOrderDeterministic/unknown-before-missing
=== RUN   TestAPIA_RejectionOrderDeterministic/missing-before-sum-zero
--- PASS: TestAPIA_RejectionOrderDeterministic (0.31s)
=== RUN   TestCredentialGroupSharesAPI_Phase1
--- PASS: TestCredentialGroupSharesAPI_Phase1 (0.32s)
=== RUN   TestCredentialGroupSharesAPI_LegacyShape
--- PASS: TestCredentialGroupSharesAPI_LegacyShape (0.31s)
=== RUN   TestCredentialGroupSharesAPI_Rejections
=== RUN   TestCredentialGroupSharesAPI_Rejections/all_zero
=== RUN   TestCredentialGroupSharesAPI_Rejections/negative
=== RUN   TestCredentialGroupSharesAPI_Rejections/ceiling
=== RUN   TestCredentialGroupSharesAPI_Rejections/missing_(exact_cover)
=== RUN   TestCredentialGroupSharesAPI_Rejections/unknown_member
--- PASS: TestCredentialGroupSharesAPI_Rejections (0.30s)
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/ui	2.488s
```

## Failure detail
```
```

Raw log: `/tmp/lpw-p3/legs/apia.log`
