# selc — `pkg/credentiallb` — regex `TestTwoLayerDistribution|TestModeFlipReversal|TestSEL3_|TestFractionalSafety`

HEAD: `3445e87257d2370aadaae5073aa3b1d19f78568a`
Command: `timeout 300 env HOME=/tmp/lpw-p3/leg-selc-home go test -count=1 -timeout=240s -v -run 'TestTwoLayerDistribution|TestModeFlipReversal|TestSEL3_|TestFractionalSafety' ./pkg/credentiallb/`
Exit: 0 · wall: 2s · 2026-12-13T20:17:22Z

```
=== RUN   TestTwoLayerDistribution
--- PASS: TestTwoLayerDistribution (0.05s)
=== RUN   TestModeFlipReversal
--- PASS: TestModeFlipReversal (0.05s)
=== RUN   TestSEL3_CooldownWalkRenormalise
--- PASS: TestSEL3_CooldownWalkRenormalise (0.08s)
=== RUN   TestFractionalSafetyTotals
--- PASS: TestFractionalSafetyTotals (0.00s)
=== RUN   TestFractionalSafetyTinyNeverZero
--- PASS: TestFractionalSafetyTinyNeverZero (0.00s)
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb	0.185s
```

## Failure detail
```
```

Raw log: `/tmp/lpw-p3/legs/selc.log`
