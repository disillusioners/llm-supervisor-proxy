#!/usr/bin/env bash
# =============================================================================
# phase2-gate.sh — PRE-STAGED gate suite for the DESCOPED export commit.
# STAGED ONLY — DO NOT RUN AS PART OF THE HARNESS TASK. Phase 2 executes it
# against the descope commit's tree (feature/fe-request-export @ 1ab2e02+).
#
# Usage:
#   bash /tmp/fe-export-harness/phase2-gate.sh [GATE_TREE]
#   GATE_TREE defaults to the feature worktree; pass a scratch path instead if
#   the worktree must stay pristine.
#
# Recipes are lifted verbatim from the validated base-gate run
# (shared-meta base.buildvet/base.gotest/base.fe @ 6486dfe5) + POK:
#   * real entry is `go build ./cmd` — root test_load.go is a ~3.7MB stub.
#   * single full-suite `go test` runs SEQUENCED BEFORE `make test` — two
#     concurrent full suites blow pkg/proxy's 240s internal cap.
#   * vitest MUST run from pkg/ui/frontend — from repo root the config +
#     happy-dom are skipped and produce false failures.
#   * standalone tsc EXPECTS exit 2 (pre-existing baseline); authority is the
#     tsc-baseline.txt FILE IN THE TESTED TREE (POK: read it from $TREE at the
#     tip — stale copies elsewhere lie; 2026-12-01 truth was 18 errors/9 files).
#   * `make test` exits 2 on recipe failure (not 1/124).
#   * go test w/o HOME isolation rewrites ~/.config/llm-supervisor-proxy/
#     config.json (PORT=9797 leak) — HOME is quarantined below.
#   * step 7 (build determinism) runs in a SCRATCH COPY (git archive HEAD →
#     /tmp + symlinked node_modules) so GATE_TREE's pkg/ui/static is NEVER
#     dirtied by a rebuild.
# =============================================================================
set -u

# ---- hermeticity (pinned toolchain; system go 1.22 fails offline) ----------
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local
export GOMODCACHE=/home/nea/go/pkg/mod
export GOCACHE=/home/nea/.cache/go-build
export GOPATH=/home/nea/go
export GOPROXY=off
export GOSUMDB=off
unset DATABASE_URL
unset PORT            # PORT=9797 leaks from the daemon env — never let it through
export HOME="$(mktemp -d /tmp/fe-export-harness/home-gate-XXXXXX)"  # quarantine: config rewrites land here

GATE_TREE="${1:-/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-fe-request-export}"
LOG_DIR=/tmp/fe-export-harness/phase2-gate-results
mkdir -p "$LOG_DIR"
NODE_MODULES_SRC="${NODE_MODULES_SRC:-$(cd "$(dirname "$0")/../.." && pwd)/pkg/ui/frontend/node_modules}"

echo "==================================================================="
echo " PHASE-2 GATE — tree: $GATE_TREE"
echo " HEAD: $(git -C "$GATE_TREE" rev-parse HEAD)"
echo " HOME(quarantined): $HOME"
echo " toolchain: $(go version)"
echo "==================================================================="

declare -a STEP_RC=()
record() { STEP_RC+=("$1|$2"); }

cd "$GATE_TREE" || { echo "FATAL: cannot cd $GATE_TREE"; exit 9; }

# ---- STEP 1 ---------------------------------------------------------------
echo ""; echo "=== STEP 1/7: go build -o /tmp/phase2-cmd ./cmd  (real entry; -o MANDATORY, never bare 'go build ./cmd') ==="
timeout 300 go build -o /tmp/phase2-cmd ./cmd
RC=$?; record "1 go-build-real-entry" "$RC"
echo "step1 exit=$RC (expect 0)"

# ---- STEP 2 ---------------------------------------------------------------
echo ""; echo "=== STEP 2/7: go vet ./... ==="
timeout 300 go vet ./... 2>&1 | tee "$LOG_DIR/02-vet.txt"
RC=${PIPESTATUS[0]}; record "2 go-vet" "$RC"
echo "step2 exit=$RC (expect 0; output should be empty)"

# ---- STEP 3 ---------------------------------------------------------------
echo ""; echo "=== STEP 3/7: go test -count=1 -timeout 240s ./...  (SINGLE full suite, SEQUENCED BEFORE make test — never concurrent) ==="
timeout 300 go test -count=1 -timeout 240s ./... 2>&1 | tee "$LOG_DIR/03-go-test.txt"
RC=${PIPESTATUS[0]}; record "3 go-test-full-suite" "$RC"
grep -E '^(--- FAIL|FAIL:)' "$LOG_DIR/03-go-test.txt" | sort -u > "$LOG_DIR/03-failed-set.txt" || true
# Known pre-existing quarantined pair (base.gotest @6486dfe5, byte-identical across 2 runs):
cat > "$LOG_DIR/03-expected-fail-set.txt" <<'EOF'
--- FAIL: TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked
--- FAIL: TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked
FAIL: github.com/disillusioners/llm-supervisor-proxy/pkg/mcp
EOF
echo "step3 exit=$RC; failed set:"
cat "$LOG_DIR/03-failed-set.txt"
if diff -u "$LOG_DIR/03-expected-fail-set.txt" "$LOG_DIR/03-failed-set.txt" >/dev/null 2>&1; then
  echo "step3 VERDICT: PASS (only the pre-existing quarantined mcp pair — known flake-free baseline)"
else
  echo "step3 VERDICT: REVIEW — failed set differs from the quarantined pair baseline (diff above outputs)"
  diff -u "$LOG_DIR/03-expected-fail-set.txt" "$LOG_DIR/03-failed-set.txt" | head -40
fi

# ---- STEP 4 ---------------------------------------------------------------
echo ""; echo "=== STEP 4/7: vitest run  (MUST run from pkg/ui/frontend) ==="
( cd pkg/ui/frontend && timeout 300 npx vitest run ) 2>&1 | tee "$LOG_DIR/04-vitest.txt"
RC=${PIPESTATUS[0]}; record "4 vitest" "$RC"
echo "step4 exit=$RC (expect 0)"

# ---- STEP 5 ---------------------------------------------------------------
echo ""; echo "=== STEP 5/7: standalone tsc --noEmit  (EXPECT exit 2 — pre-existing baseline; judge by parity with the tree's tsc-baseline.txt) ==="
( cd pkg/ui/frontend && timeout 240 npx tsc --noEmit ) 2>&1 | tee "$LOG_DIR/05-tsc.txt"
RC=${PIPESTATUS[0]}; record "5 tsc-standalone" "$RC"
echo "step5 exit=$RC (expect 2); errors: $(grep -c 'error TS' "$LOG_DIR/05-tsc.txt") across $(grep 'error TS' "$LOG_DIR/05-tsc.txt" | cut -d'(' -f1 | sort -u | wc -l) files"
if [ -f pkg/ui/frontend/tsc-baseline.txt ]; then
  grep 'error TS' "$LOG_DIR/05-tsc.txt" | sed 's/^[[:space:]]*//' | sort > "$LOG_DIR/05-tsc-sorted.txt"
  grep 'error TS' pkg/ui/frontend/tsc-baseline.txt | sed 's/^[[:space:]]*//' | sort > "$LOG_DIR/05-baseline-sorted.txt"
  if diff -u "$LOG_DIR/05-baseline-sorted.txt" "$LOG_DIR/05-tsc-sorted.txt" > "$LOG_DIR/05-parity.diff"; then
    echo "step5 VERDICT: PASS (error-set EXACT parity with tsc-baseline.txt in the tested tree)"
  else
    echo "step5 VERDICT: REVIEW — error set drifted from the tree's own baseline ($LOG_DIR/05-parity.diff)"
  fi
else
  echo "step5 VERDICT: REVIEW — no tsc-baseline.txt in tested tree"
fi

# ---- STEP 6 ---------------------------------------------------------------
echo ""; echo "=== STEP 6/7: make test  (NOTE: exits 2 on recipe failure, not 1/124; runs AFTER step 3's full suite) ==="
GOFLAGS=-count=1 timeout 300 make test 2>&1 | tee "$LOG_DIR/06-make-test.txt"
RC=${PIPESTATUS[0]}; record "6 make-test" "$RC"
echo "step6 exit=$RC (expected family: 2 with only the quarantined mcp pair — see step 3 verdict; 0 also acceptable)"

# ---- STEP 7 (SCRATCH COPY — never rebuild inside GATE_TREE) ---------------
echo ""; echo "=== STEP 7/7: build determinism — npm run build TWICE in a SCRATCH COPY (git archive HEAD -> /tmp; GATE_TREE's pkg/ui/static untouched) ==="
SCRATCH=/tmp/fe-export-harness/phase2-determinism-scratch
rm -rf "$SCRATCH"; mkdir -p "$SCRATCH"
git -C "$GATE_TREE" archive HEAD | tar -x -C "$SCRATCH"
ln -s "$NODE_MODULES_SRC" "$SCRATCH/pkg/ui/frontend/node_modules"
manifest() { ( cd "$1" && find pkg/ui/static -type f -print0 | sort -z | xargs -0 sha256sum ); }
( cd "$SCRATCH/pkg/ui/frontend" && timeout 300 npm run build ) 2>&1 | tee "$LOG_DIR/07-build-1.txt"
RC1=$?
manifest "$SCRATCH" > "$LOG_DIR/07-static-manifest-1.txt"
( cd "$SCRATCH/pkg/ui/frontend" && timeout 300 npm run build ) 2>&1 | tee "$LOG_DIR/07-build-2.txt"
RC2=$?
manifest "$SCRATCH" > "$LOG_DIR/07-static-manifest-2.txt"
RC=$([ "$RC1" -eq 0 ] && [ "$RC2" -eq 0 ] && echo 0 || echo 1); record "7 build-determinism" "$RC"
if diff -u "$LOG_DIR/07-static-manifest-1.txt" "$LOG_DIR/07-static-manifest-2.txt" > "$LOG_DIR/07-determinism.diff"; then
  echo "step7 VERDICT: PASS (rebuild BYTE-IDENTICAL: $(wc -l < "$LOG_DIR/07-static-manifest-1.txt") static entries, $(grep -c . "$LOG_DIR/07-static-manifest-1.txt") manifest lines)"
else
  echo "step7 VERDICT: FAIL — rebuild manifest differs: $LOG_DIR/07-determinism.diff"
fi
rm -rf "$SCRATCH"   # scratch copy disposable; GATE_TREE never touched by step 7

# ---- SUMMARY ---------------------------------------------------------------
echo ""; echo "==================================================================="
echo " PHASE-2 GATE SUMMARY (per-step raw exit codes; verdict rules in echo lines above)"
for row in "${STEP_RC[@]}"; do echo "  ${row%%|*} -> exit ${row##*|}"; done
echo " logs: $LOG_DIR/"
echo " Quarantined HOME (delete anytime): $HOME"
echo "==================================================================="
