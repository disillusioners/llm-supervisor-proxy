#!/usr/bin/env bash
# Phase-3 gate — ONE full Go suite run at the current HEAD worktree, diffed against the Phase-0 stable red set.
# Usage: phase3-suite-head.sh <run-index>
set -u
RUN="${1:-1}"
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
unset DATABASE_URL PORT APPLY_ENV_OVERRIDES LOG_LEVEL
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
LOG=/tmp/lpw-p3/suite
mkdir -p "$LOG" /tmp/lpw-p3/suite-home
cd "$WT" || { echo "WT-MISSING"; exit 8; }
HEAD=$(git rev-parse HEAD)
echo "HEAD=$HEAD"
T0=$(date +%s)
timeout 300 env HOME=/tmp/lpw-p3/suite-home go test -count=1 -timeout=240s ./... > "$LOG/run-$RUN.log" 2>&1
RC=$?
T1=$(date +%s); DUR=$((T1-T0))
grep -E '^--- FAIL' "$LOG/run-$RUN.log" | sed -E 's/^--- FAIL: ([^ ]+).*/--- FAIL: \1/' | sort -u > "$LOG/run-$RUN-failed.txt"
FAILP=$(grep -E '^FAIL[[:space:]]' "$LOG/run-$RUN.log" | sort -u)
OKC=$(grep -cE '^ok[[:space:]]' "$LOG/run-$RUN.log" || true)
STABLE=/tmp/lpw-p3/base/_stable.txt
if [ -s "$STABLE" ]; then
  sed -E 's/^--- FAIL: ([^ ]+).*/--- FAIL: \1/' "$STABLE" | sort -u > "$LOG/_stable-norm.txt"
  comm -13 "$LOG/_stable-norm.txt" "$LOG/run-$RUN-failed.txt" > "$LOG/run-$RUN-netnew.txt"
  NETNEW=$(wc -l < "$LOG/run-$RUN-netnew.txt")
  SRC="baseline _stable.txt"
else
  cp "$LOG/run-$RUN-failed.txt" "$LOG/run-$RUN-netnew.txt"
  NETNEW="UNKNOWN(no baseline stable file)"
  SRC="NO-BASELINE"
fi
EV="$WT/.agents/tester/RESULTS/ac-10a-suite-run-$RUN.md"
{
  echo "# AC-10a full Go suite — HEAD run $RUN"
  echo
  echo "HEAD: \`$HEAD\` · Exit: $RC · wall: ${DUR}s · $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "Command: \`timeout 300 env HOME=/tmp/lpw-p3/suite-home go test -count=1 -timeout=240s ./...\`"
  echo "Baseline source: $SRC"
  echo
  echo "## Failed tests (this run)"
  echo '```'
  cat "$LOG/run-$RUN-failed.txt"
  echo '```'
  echo
  echo "## Package-level FAIL lines"
  echo '```'
  echo "$FAILP"
  echo '```'
  echo
  echo "## NET-NEW reds vs baseline: **$NETNEW**"
  echo '```'
  cat "$LOG/run-$RUN-netnew.txt"
  echo '```'
  echo
  echo "ok packages: $OKC · raw log: \`$LOG/run-$RUN.log\`"
} > "$EV"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git add -f "$EV" >/dev/null 2>&1 || true
  if git diff --cached --quiet 2>/dev/null; then echo "nothing-to-commit"; break; fi
  if git commit -m "test: cred-group shares: AC-10a HEAD suite run $RUN (exit $RC)" -- "$EV" >/dev/null 2>&1; then echo "committed: run $RUN"; break; fi
  sleep 5
done
echo "RUN=$RUN EXIT=$RC WALL=${DUR}s OKPKGS=$OKC NETNEW=$NETNEW"
echo "=== failed ==="; cat "$LOG/run-$RUN-failed.txt"
echo "=== net-new ==="; cat "$LOG/run-$RUN-netnew.txt"
[ "$RC" -eq 124 ] && echo "TIMEOUT — split into Pack A/B slices"
exit 0
