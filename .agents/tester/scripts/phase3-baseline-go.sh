#!/usr/bin/env bash
# Phase-3 gate — Phase-0 Go baseline at base 58fbbcba.
# Runs are SEQUENTIAL and each is individually capped at 300s (dual-layer inside go test).
# Incremental: appends each run to the baseline .md and commits it, so a crash cannot lose the census.
# Usage: bash phase3-baseline-go.sh [runs=3]
set -u
RUNS="${1:-3}"
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
unset DATABASE_URL PORT APPLY_ENV_OVERRIDES LOG_LEVEL
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
BASE=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-base-58fbbcba
MAIN=/home/nea/Code/opensource-projects/llm-supervisor-proxy
MD="$WT/.agents/tester/RESULTS/2026-12-13-cred-group-weight-baseline.md"
LOG=/tmp/lpw-p3/base
mkdir -p "$LOG" /tmp/lpw-p3/base-go-home

commit_md() {
  local msg="$1" k
  for k in 1 2 3 4 5 6 7 8 9 10; do
    git -C "$WT" add -f "$MD" >/dev/null 2>&1 || true
    if git -C "$WT" diff --cached --quiet 2>/dev/null; then
      echo "nothing-to-commit: $msg"; return 0
    fi
    if git -C "$WT" commit -m "$msg" >/dev/null 2>&1; then
      echo "committed: $msg"; return 0
    fi
    sleep 5
  done
  echo "COMMIT-FAILED: $msg"; return 1
}

# ---- base worktree (a FE-baseline peer may be creating it concurrently) ----
if [ ! -e "$BASE/.git" ]; then
  for k in 1 2 3 4 5 6; do
    git -C "$MAIN" worktree add --detach "$BASE" 58fbbcba >/dev/null 2>&1 && break
    [ -d "$BASE/.git" ] && break
    sleep 10
  done
fi
BSHA=$(git -C "$BASE" rev-parse HEAD 2>/dev/null) || { echo "BASE-UNREADABLE"; exit 8; }
echo "base HEAD=$BSHA"
if [ "$BSHA" != "58fbbcba82af2f2190fae83e7fb71a398488948c" ]; then echo "BASE-SHA-MISMATCH"; exit 9; fi

if [ ! -f "$MD" ]; then
  {
    echo "# Phase-0 baseline — credential-group internal shares"
    echo
    echo "Base commit: \`$BSHA\` (58fbbcba, merge-base HEAD origin/latest)"
    echo "Worktree: \`$BASE\`"
    echo "Command per run: \`timeout 300 env HOME=/tmp/lpw-p3/base-go-home go test -count=1 -timeout=240s ./...\`"
    echo "Toolchain: \`$(go version 2>/dev/null)\`"
    echo
    echo "Runs are appended incrementally (one commit per run)."
    echo
  } > "$MD"
  commit_md "test: cred-group shares: Phase-0 Go baseline (init)"
fi

# ---- runs ----
for i in $(seq 1 "$RUNS"); do
  if [ -s "$LOG/run-$i.log" ]; then echo "run $i already present ($(wc -l < "$LOG/run-$i.log") lines) — skip"; continue; fi
  T0=$(date +%s)
  ( cd "$BASE" && timeout 300 env HOME=/tmp/lpw-p3/base-go-home go test -count=1 -timeout=240s ./... > "$LOG/run-$i.log" 2>&1 )
  RC=$?
  T1=$(date +%s); DUR=$((T1-T0))
  {
    echo "## Run $i — exit=$RC, wall=${DUR}s, $(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo '```'
    grep -E '^(--- FAIL|FAIL[[:space:]]|ok[[:space:]])' "$LOG/run-$i.log" | sort -u | head -120
    echo '```'
    echo
  } >> "$MD"
  commit_md "test: cred-group shares: Phase-0 Go baseline run $i (exit $RC)"
  echo "RUN $i exit=$RC wall=${DUR}s"
  [ "$RC" -eq 124 ] && echo "RUN $i TIMEOUT — split required"
done

# ---- stable red set across completed runs ----
echo "=== per-run FAIL lines ==="
for f in "$LOG"/run-*.log; do
  [ -s "$f" ] || continue
  echo "-- $f"
  grep -E '^--- FAIL' "$f" | sort -u
done
NFILES=$(ls "$LOG"/run-*.log 2>/dev/null | wc -l)
echo "completed_run_logs=$NFILES"
if [ "$NFILES" -ge 2 ]; then
  first=$(ls "$LOG"/run-*.log | head -1)
  sed -E 's/^--- FAIL: ([^ ]+).*/--- FAIL: \1/' "$first" | grep -E '^--- FAIL' | sort -u > /tmp/lpw-p3/base/_stable.txt
  for f in "$LOG"/run-*.log; do
    sed -E 's/^--- FAIL: ([^ ]+).*/--- FAIL: \1/' "$f" | grep -E '^--- FAIL' | sort -u > /tmp/lpw-p3/base/_cur.txt
    comm -12 /tmp/lpw-p3/base/_stable.txt /tmp/lpw-p3/base/_cur.txt > /tmp/lpw-p3/base/_tmp.txt
    mv /tmp/lpw-p3/base/_tmp.txt /tmp/lpw-p3/base/_stable.txt
  done
  echo "=== STABLE RED SET ($NFILES runs) ==="
  cat /tmp/lpw-p3/base/_stable.txt
  {
    echo "## BASELINE TO DIFF AGAINST (stable \`--- FAIL\` lines across $NFILES completed runs)"
    echo '```'
    cat /tmp/lpw-p3/base/_stable.txt
    echo '```'
    echo
    echo "Known-quarantined families to map against QUARANTINE.md: TestEngine_GetOrSelect_TOCTOU_CoolingReverify; TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked / _RedirectToPrivateIPBlocked (handlers_api_test.go:1864/:1904); TestStoreEngine_CloseLifecycle; TestStoreEngine_PeakHourParity; TestConcurrentIncrementModelUsage_Stress / TestConcurrentDifferentBuckets_Stress."
  } >> "$MD"
  commit_md "test: cred-group shares: Phase-0 baseline stable red set ($NFILES runs)"
fi
exit 0
