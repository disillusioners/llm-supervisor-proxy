AC-05a — flatten arm (parked member) — Phase-3 gate leg LFLAT
Date: 2026-12-13 | worktree: llm-supervisor-proxy-wt-cred-group-weight (feature/credential-group-weight, HEAD bf43ce8)
Verdict: PASS

COMMANDS (dual-layer timeout; HOME quarantine; env -u LOG_LEVEL for the default run):
  export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH" GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
  timeout 120 env -u DATABASE_URL -u PORT -u APPLY_ENV_OVERRIDES -u LOG_LEVEL HOME=/tmp/lpw-p3/flat-home go test -count=1 -timeout=110s -v -run 'TestLFLAT' ./pkg/models/
  timeout 120 env -u DATABASE_URL -u PORT -u APPLY_ENV_OVERRIDES HOME=/tmp/lpw-p3/flat-home LOG_LEVEL=debug go test -count=1 -timeout=110s -v -run 'TestLFLAT_Parked' ./pkg/models/

OBSERVED — default LOG_LEVEL (TestLFLAT_Parked_Absent_NoLogAtDefaultLevel PASS):
  fixture: group g1 members [a,b], shares {a:0,b:100}, W_ref=50
  flattened output: exactly 1 ref = [b effective=50 Weight=50]; cred-a ABSENT
  emitted Weight<=0 count: 0; emitted computed <=0 / NaN / Inf count: 0
  flatten log lines at default level: 0 (zero [WARN], zero [DEBUG], buffer length 0)
  test log: "observed: flat=[b eff=50 w=50]; log lines at default level: 0"
  --- PASS: TestLFLAT_Parked_Absent_NoLogAtDefaultLevel (0.00s)
  --- SKIP: TestLFLAT_Parked_DebugLineUnderLogLevelDebug (0.00s)  [level-gated; separate invocation]

OBSERVED — LOG_LEVEL=debug second run (TestLFLAT_Parked_DebugLineUnderLogLevelDebug PASS):
  exact DEBUG line (stdlib log prefix + message):
    "2026/12/13 19:51:59 [DEBUG] [credential-groups] member 'a' of credential group 'g1' has share 0 — parked (receives no traffic)\n"
  [WARN] count from the flatten path: 0
  --- PASS: TestLFLAT_Parked_DebugLineUnderLogLevelDebug (0.00s)
  --- SKIP: TestLFLAT_Parked_Absent_NoLogAtDefaultLevel (0.00s)  [zero-log assertion is default-level only]

EVIDENCE SHIFT CONFIRMED: parked skip logs at DEBUG only from flatten (gated logger, once per process); the operator-facing WARN lives once at the STORE WRITE seam (not exercised in this leg). The three DEGRADE WARNs remain at default level (see ac-05e/g/h).
NOTE: pkg/logger caches its level via sync.Once — the two assertions require separate test-binary invocations, hence two commands above.
