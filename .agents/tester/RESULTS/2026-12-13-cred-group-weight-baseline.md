# Phase-0 baseline — credential-group internal shares

Base commit: `58fbbcba82af2f2190fae83e7fb71a398488948c` (58fbbcba, merge-base HEAD origin/latest)
Worktree: `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-base-58fbbcba`
Command per run: `timeout 300 env HOME=/tmp/lpw-p3/base-go-home go test -count=1 -timeout=240s ./...`
Toolchain: `go version go1.26.0 linux/amd64`

Runs are appended incrementally (one commit per run).

## Run 1 — exit=1, wall=170s, 2026-12-13T20:19:30Z
```
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked (0.89s)
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked (0.79s)
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/mcp	18.528s
ok  	github.com/disillusioners/llm-supervisor-proxy/cmd	0.016s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/auth	1.240s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/authz	0.306s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/bufferstore	0.068s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/config	0.797s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/credclass	0.015s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb	4.405s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/crypto	0.010s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/decision	2.059s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/events	0.030s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/grouplb	1.030s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/imggen	1.980s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/loopdetection	0.007s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/loopdetection/fingerprint	0.006s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/memlimit	0.005s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/middleware/gzipmw	2.950s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/modelcache	0.222s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/models	0.022s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/modelscache	10.404s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/oauth2	6.097s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/providers	0.298s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy	165.853s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/normalizers	0.028s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/token	0.720s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/translator	0.038s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxyheader	0.008s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/skipcache	0.050s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/stickyorder	0.047s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store	0.008s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	73.443s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/supervisor	0.311s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/toolcall	0.022s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/toolrepair	0.009s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/ui	10.311s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/usage	54.455s
ok  	github.com/disillusioners/llm-supervisor-proxy/test	30.664s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_anthropic_thinking_leak	3.498s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_fe_reasoning_observability	15.543s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_minimax_reasoning	19.797s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_reasoning_content	8.273s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/reasoning_content	0.018s
```

## Run 2 — exit=1, wall=168s, 2026-12-13T20:22:18Z
```
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked (0.83s)
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked (0.80s)
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/mcp	18.455s
ok  	github.com/disillusioners/llm-supervisor-proxy/cmd	0.014s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/auth	1.248s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/authz	0.174s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/bufferstore	0.075s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/config	0.769s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/credclass	0.013s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb	4.409s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/crypto	0.008s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/decision	1.910s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/events	0.034s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/grouplb	1.013s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/imggen	1.957s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/loopdetection	0.009s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/loopdetection/fingerprint	0.008s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/memlimit	0.007s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/middleware/gzipmw	2.876s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/modelcache	0.164s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/models	0.045s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/modelscache	10.529s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/oauth2	6.522s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/providers	0.338s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy	163.563s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/normalizers	0.015s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/token	0.749s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/translator	0.039s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxyheader	0.013s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/skipcache	0.049s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/stickyorder	0.062s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store	0.012s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	69.035s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/supervisor	0.261s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/toolcall	0.018s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/toolrepair	0.009s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/ui	10.531s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/usage	51.681s
ok  	github.com/disillusioners/llm-supervisor-proxy/test	29.971s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_anthropic_thinking_leak	3.580s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_fe_reasoning_observability	15.692s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_minimax_reasoning	19.854s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_reasoning_content	8.476s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/reasoning_content	0.018s
```

## Run 3 — exit=1, wall=169s, 2026-12-13T20:25:07Z
```
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked (0.82s)
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked (0.77s)
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/mcp	18.452s
ok  	github.com/disillusioners/llm-supervisor-proxy/cmd	0.022s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/auth	1.281s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/authz	0.241s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/bufferstore	0.063s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/config	0.816s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/credclass	0.014s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb	4.404s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/crypto	0.007s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/decision	1.926s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/events	0.035s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/grouplb	1.012s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/imggen	2.022s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/loopdetection	0.006s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/loopdetection/fingerprint	0.006s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/memlimit	0.006s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/middleware/gzipmw	2.705s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/modelcache	0.151s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/models	0.043s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/modelscache	10.600s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/oauth2	6.889s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/providers	0.340s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy	164.998s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/normalizers	0.014s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/token	0.759s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/translator	0.033s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/proxyheader	0.010s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/skipcache	0.051s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/stickyorder	0.051s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store	0.009s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	71.789s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/supervisor	0.268s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/toolcall	0.017s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/toolrepair	0.015s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/ui	10.572s
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/usage	54.034s
ok  	github.com/disillusioners/llm-supervisor-proxy/test	30.109s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_anthropic_thinking_leak	3.636s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_fe_reasoning_observability	15.686s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_minimax_reasoning	19.858s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/e2e_reasoning_content	8.494s
ok  	github.com/disillusioners/llm-supervisor-proxy/test/reasoning_content	0.021s
```

## BASELINE TO DIFF AGAINST (stable `--- FAIL` lines across 3 completed runs)
```
```

Known-quarantined families to map against QUARANTINE.md: TestEngine_GetOrSelect_TOCTOU_CoolingReverify; TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked / _RedirectToPrivateIPBlocked (handlers_api_test.go:1864/:1904); TestStoreEngine_CloseLifecycle; TestStoreEngine_PeakHourParity; TestConcurrentIncrementModelUsage_Stress / TestConcurrentDifferentBuckets_Stress.

## BASELINE TO DIFF AGAINST — CORRECTED (2026-12-13T20:35:35Z)

The first stable-set computation intersected un-normalised `--- FAIL:` lines (they carry a per-run duration), so it produced an empty set. Re-computed with the duration stripped:

```
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked
```

Known-quarantined families: TestEngine_GetOrSelect_TOCTOU_CoolingReverify; TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked / _RedirectToPrivateIPBlocked; TestStoreEngine_CloseLifecycle; TestStoreEngine_PeakHourParity; TestConcurrentIncrementModelUsage_Stress / TestConcurrentDifferentBuckets_Stress.
