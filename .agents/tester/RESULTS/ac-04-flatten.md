AC-04 — fractional-safety arithmetic arm (flatten) — Phase-3 gate leg LFLAT
Date: 2026-12-13 | worktree: llm-supervisor-proxy-wt-cred-group-weight (HEAD bf43ce8)
Verdict: PASS

COMMAND:
  export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH" GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
  timeout 120 env -u DATABASE_URL -u PORT -u APPLY_ENV_OVERRIDES -u LOG_LEVEL HOME=/tmp/lpw-p3/flat-home go test -count=1 -timeout=110s -v -run 'TestLFLAT_AC04_FractionalSafetyProperty' ./pkg/models/

OBSERVED:
  228 deterministic (share-vector × W_ref) cases: 16 vectors (1..16 members; incl. {1,1e9} extreme ratio, {1,1,1}, 16×1e9, 16 powers of two, 16 primes) × W_ref ∈ {1,2,3,5,7,13,29,50} = 128, plus a FULL W_ref sweep [1,50] for {60,40} and {1,1e9} = 100.
  every participant emitted: EffectiveWeight > 0 and finite; Weight == W_ref on every ref; per-member effective matches W_ref×S_i/Σ within 1e-9 relative; Σ effective == W_ref within 1e-9 for all 228 cases.
  observed log: "228 deterministic (vector × W_ref) cases, all participants > 0, Σ effective == W_ref ±1e-9"
  --- PASS: TestLFLAT_AC04_FractionalSafetyProperty (0.01s) — all 228 subtests PASS

WRITTEN PROOF (§6, reproduced in the test comment): participants have integer S_i ≥ 1; Σ ≤ 16×1e9 = 1.6e10 (MaxCredentialGroupMembers=16); minimum ratio 1/1.6e10 = 6.25e-11; minimum effective ≥ 6.25e-11, ~200 orders above float64's smallest subnormal (~4.94e-324). Exact zero requires S_i/Σ×W_ref < 4.94e-324, impossible for W_ref ≥ 1, S_i ≥ 1. Float64 relative error ≤ 2^-53 ≈ 1.1e-16 — far below any acceptance band. The float path never converts to int, so truncation cannot occur. A member reaches effective 0 only by S_i = 0 (operator park). ∎
