#!/usr/bin/env bash
# Phase-3 gate — ONE -race package tree at the current HEAD worktree.
# Usage: phase3-race.sh <pkg-rel>    e.g. pkg/credentiallb | pkg/store/database | pkg/modelscache
set -u
PKG="${1:?pkg required}"
NAME="race-$(echo "$PKG" | tr '/' '-')"
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
unset DATABASE_URL PORT APPLY_ENV_OVERRIDES LOG_LEVEL
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
LOG=/tmp/lpw-p3/race
mkdir -p "$LOG" "/tmp/lpw-p3/$NAME-home"
cd "$WT" || { echo "WT-MISSING"; exit 8; }
HEAD=$(git rev-parse HEAD)
T0=$(date +%s)
timeout 300 env HOME="/tmp/lpw-p3/$NAME-home" go test -race -count=1 -timeout=240s "./$PKG/..." > "$LOG/$NAME.log" 2>&1
RC=$?
T1=$(date +%s); DUR=$((T1-T0))
FAILED=$(grep -E '^--- FAIL' "$LOG/$NAME.log" | sort -u)
RACES=$(grep -c 'DATA RACE' "$LOG/$NAME.log" || true)
EV="$WT/.agents/tester/RESULTS/ac-10d-$NAME.md"
{
  echo "# AC-10d -race — $PKG"
  echo
  echo "HEAD: \`$HEAD\` · Exit: $RC · wall: ${DUR}s · DATA RACE lines: $RACES"
  echo "Command: \`timeout 300 env HOME=/tmp/lpw-p3/$NAME-home go test -race -count=1 -timeout=240s ./$PKG/...\`"
  echo
  echo '```'
  grep -E '^(--- FAIL|ok[[:space:]]|FAIL[[:space:]]|WARNING: DATA RACE)' "$LOG/$NAME.log" | head -60
  echo '```'
  echo
  echo "Raw log: \`$LOG/$NAME.log\`"
} > "$EV"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git add -f "$EV" >/dev/null 2>&1 || true
  if git diff --cached --quiet 2>/dev/null; then echo "nothing-to-commit"; break; fi
  if git commit -m "test: cred-group shares: AC-10d -race $PKG (exit $RC)" -- "$EV" >/dev/null 2>&1; then echo "committed: $NAME"; break; fi
  sleep 5
done
if [ "$RC" -eq 0 ]; then echo "RESULT: PASS ($NAME, ${DUR}s, races=$RACES)"; elif [ "$RC" -eq 124 ]; then echo "RESULT: TIMEOUT ($NAME) — split required"; else echo "RESULT: FAIL ($NAME) races=$RACES"; fi
echo "=== failed ==="; echo "$FAILED" | head -20
[ -n "$FAILED" ] && grep -A10 -E '^--- FAIL' "$LOG/$NAME.log" | head -60
exit 0
