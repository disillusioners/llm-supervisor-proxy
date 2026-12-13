AC-05c — shares validator: five exact strings + deterministic order — Phase-3 gate leg LFLAT
Date: 2026-12-13 | worktree: llm-supervisor-proxy-wt-cred-group-weight (HEAD bf43ce8)
Verdict: PASS

COMMAND:
  export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH" GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
  timeout 120 env -u DATABASE_URL -u PORT -u APPLY_ENV_OVERRIDES -u LOG_LEVEL HOME=/tmp/lpw-p3/flat-home go test -count=1 -timeout=110s -v -run 'TestLFLAT_Validator' ./pkg/models/

OBSERVED — five exact strings (each errors.Is(err, ErrCredentialGroupSharesInvalid) == true):
  negative:   "credential group share for member \"a\" must be >= 0, got -1: credential group shares invalid"
  ceiling:    "credential group share for member \"a\" must be <= 1000000000, got 1000000001: credential group shares invalid"
  unknown:    "credential group shares reference unknown member \"ghost\": credential group shares invalid"
  missing:    "credential group member \"b\" is missing a share (shares must cover exactly the current members): credential group shares invalid"
  sum-zero:   "credential group shares sum to zero — at least one member must have a share > 0: credential group shares invalid"
  nil MemberShares ⇒ nil error; non-nil empty map ⇒ nil error (both PASS).

OBSERVED — deterministic order (first rule of (1) range/ceiling, (2) unknown, (3) cover, (4) sum-zero):
  {a:-1, ghost:1}             → "credential group share for member \"a\" must be >= 0, got -1: credential group shares invalid"       (1 beats 2)
  {a:1000000001, ghost:1}     → "credential group share for member \"a\" must be <= 1000000000, got 1000000001: credential group shares invalid" (1 beats 2)
  {ghost:1, a:60}, b missing  → "credential group shares reference unknown member \"ghost\": credential group shares invalid"          (2 beats 3)
  {b:0}, a missing            → "credential group member \"a\" is missing a share (shares must cover exactly the current members): credential group shares invalid" (3 beats 4)
  {a:0,b:0}                   → "credential group shares sum to zero — at least one member must have a share > 0: credential group shares invalid" (4 last)
  sorted-key determinism: 500/500 iterations of {a:60,b:40,zz:1,aa:2} named the lexicographically-first unknown key "aa".
  boundaries: S=0 legal; S=1e9 legal; S=1e9+1 refused with the exact ceiling string; 16 members legal (Σ=16e9); 17 members refused by the EXISTING ValidateCredentialGroup cap with "credential group members exceed max of 16" (the shares validator is a sibling and has no member cap).
  --- PASS: TestLFLAT_Validator_FiveExactStrings_WrapSentinel / _DeterministicOrder / _UnknownMember_SortedKeyDeterminism / _Boundaries / _NilAndEmptyPass
