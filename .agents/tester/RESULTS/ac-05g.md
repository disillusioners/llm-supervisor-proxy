AC-05g — all-negative covering map ⇒ same empty-participants degrade — Phase-3 gate leg LFLAT
Date: 2026-12-13 | worktree: llm-supervisor-proxy-wt-cred-group-weight (HEAD bf43ce8)
Verdict: PASS

COMMAND:
  export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH" GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
  timeout 120 env -u DATABASE_URL -u PORT -u APPLY_ENV_OVERRIDES -u LOG_LEVEL HOME=/tmp/lpw-p3/flat-home go test -count=1 -timeout=110s -v -run 'TestLFLAT_AllNegativeDegrade_EmptyParticipants' ./pkg/models/

OBSERVED:
  fixture: group g1 members [a,b], shares {a:-5,b:-9}, W_ref=7 (Σ=-14, non-zero — yet participants = ∅)
  flattened output: 2 refs, each Weight=7 / EffectiveWeight=0 — whole-group legacy; group still serves
  degrade WARN count: exactly ONE
  exact WARN (stdlib timestamp prefix + message):
    "2026/12/13 19:51:48 [WARN] [credential-groups] credential group 'g1' (model m): internal shares invalid (no participating member has a share > 0) — degrading the whole group to the legacy ref weight\n"
  reason is the empty-participants string (NOT a sum-based reason) — same degrade class as AC-05e.
  --- PASS: TestLFLAT_AllNegativeDegrade_EmptyParticipants (0.00s)
