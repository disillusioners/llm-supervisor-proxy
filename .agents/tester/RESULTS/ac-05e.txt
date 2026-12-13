AC-05e — all-zero covering map ⇒ empty-participants degrade — Phase-3 gate leg LFLAT
Date: 2026-12-13 | worktree: llm-supervisor-proxy-wt-cred-group-weight (HEAD bf43ce8)
Verdict: PASS

COMMAND:
  export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH" GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
  timeout 120 env -u DATABASE_URL -u PORT -u APPLY_ENV_OVERRIDES -u LOG_LEVEL HOME=/tmp/lpw-p3/flat-home go test -count=1 -timeout=110s -v -run 'TestLFLAT_AllZeroDegrade_EmptyParticipants' ./pkg/models/

OBSERVED:
  fixture: group g1 members [a,b], shares {a:0,b:0}, W_ref=7 (direct-SQL hole — the API 400s this at write time)
  flattened output: 2 refs = [{a,w=7,eff=0},{b,w=7,eff=0}] — whole-group legacy; the group STILL YIELDS REFS (no nil-selector black hole)
  degrade WARN count ("degrading the whole group"): exactly ONE
  exact WARN (stdlib timestamp prefix + message):
    "2026/12/13 19:51:48 [WARN] [credential-groups] credential group 'g1' (model m): internal shares invalid (no participating member has a share > 0) — degrading the whole group to the legacy ref weight\n"
  trigger is the EMPTY PARTICIPANT SET, not a sum — confirmed by the all-negative case in ac-05g.txt.
  --- PASS: TestLFLAT_AllZeroDegrade_EmptyParticipants (0.00s)
