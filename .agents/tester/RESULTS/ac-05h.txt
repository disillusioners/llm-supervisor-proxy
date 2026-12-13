AC-05h — int64 Σ overflow ⇒ degrade, no negative/NaN/Inf effective — Phase-3 gate leg LFLAT
Date: 2026-12-13 | worktree: llm-supervisor-proxy-wt-cred-group-weight (HEAD bf43ce8)
Verdict: PASS

COMMAND:
  export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH" GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
  timeout 120 env -u DATABASE_URL -u PORT -u APPLY_ENV_OVERRIDES -u LOG_LEVEL HOME=/tmp/lpw-p3/flat-home go test -count=1 -timeout=110s -v -run 'TestLFLAT_OverflowDegrade_NoBadEffective|TestLFLAT_Delta2_NoComputedZeroOrNonFiniteEmitted' ./pkg/models/

OBSERVED:
  fixture: group g1 members [a,b], shares {a:5000000000000000000,b:5000000000000000000}, W_ref=3
  flattened output: 2 refs = [{a,w=3,eff=0},{b,w=3,eff=0}] — whole-group legacy
  emitted negative / NaN / Inf EffectiveWeight count: 0 (asserted per ref; emitted Weight<=0 count: 0)
  degrade WARN count: exactly ONE
  exact WARN (stdlib timestamp prefix + message):
    "2026/12/13 19:51:48 [WARN] [credential-groups] credential group 'g1' (model m): internal shares invalid (a computed effective weight is <= 0 or non-finite (share sum overflow)) — degrading the whole group to the legacy ref weight\n"
  Δ2 reject contract (reachable overflow path) also checked for {MaxInt64,MaxInt64} and {MaxInt64,1}: every emitted ref is EITHER legacy-degraded (eff exactly 0, Weight=W_ref=5, one degrade WARN) OR a positive finite computed effective with Weight=W_ref — never a computed zero / negative / Inf / NaN, never a per-member fallback resurrecting a bad member at full W_ref.
  --- PASS: TestLFLAT_OverflowDegrade_NoBadEffective (0.00s)
  --- PASS: TestLFLAT_Delta2_NoComputedZeroOrNonFiniteEmitted/{int64-overflow,max-int64-pair,max-int64-plus-one} (0.00s)
