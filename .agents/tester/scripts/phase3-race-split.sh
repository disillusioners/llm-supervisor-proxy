#!/usr/bin/env bash
# Phase-3 gate — AC-10d -race for ONE package SPLIT into N scoped chunks (each under the 240s go-test cap).
# Use when a whole-package -race run exceeds the cap with no hang and no failures.
# Usage: phase3-race-split.sh <pkg-rel> [parts=3]
set -u
PKG="${1:?pkg required}"; PARTS="${2:-3}"
NAME="race-split-$(echo "$PKG" | tr '/' '-')"
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
unset DATABASE_URL PORT APPLY_ENV_OVERRIDES LOG_LEVEL
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
LOG=/tmp/lpw-p3/race
mkdir -p "$LOG" "/tmp/lpw-p3/$NAME-home"
cd "$WT" || { echo WT-MISSING; exit 8; }
HEAD=$(git rev-parse HEAD); echo "HEAD=$HEAD pkg=$PKG parts=$PARTS"

timeout 180 go test -list '^Test' "./$PKG/" > "$LOG/$NAME-list.txt" 2>&1 || true
grep -E '^Test[A-Za-z0-9_]+$' "$LOG/$NAME-list.txt" | sort -u > "$LOG/$NAME-names.txt"
TOTAL=$(wc -l < "$LOG/$NAME-names.txt")
echo "total_top_level_tests=$TOTAL"
[ "$TOTAL" -eq 0 ] && { echo "NO-TESTS"; tail -5 "$LOG/$NAME-list.txt"; exit 0; }
PER=$(( (TOTAL + PARTS - 1) / PARTS ))
rm -f "$LOG/$NAME-chunk-"*
split -l "$PER" "$LOG/$NAME-names.txt" "$LOG/$NAME-chunk-"
IDX=0; TOTF=0; TOTR=0
: > "$LOG/$NAME-summary.txt"
for f in "$LOG/$NAME-chunk-"*; do
  IDX=$((IDX+1))
  N=$(wc -l < "$f"); [ "$N" -eq 0 ] && continue
  RX=$(paste -sd'|' "$f")
  T0=$(date +%s)
  timeout 300 env HOME="/tmp/lpw-p3/$NAME-home" go test -race -count=1 -timeout=240s -run "^(${RX})$" "./$PKG/" > "$LOG/$NAME-$IDX.log" 2>&1
  RC=$?
  T1=$(date +%s)
  C=$(grep -c '^--- FAIL' "$LOG/$NAME-$IDX.log" || true)
  R=$(grep -c 'DATA RACE' "$LOG/$NAME-$IDX.log" || true)
  TOTF=$((TOTF+C)); TOTR=$((TOTR+R))
  LINE="chunk=$IDX tests=$N exit=$RC wall=$((T1-T0))s fails=$C races=$R"
  echo "$LINE" | tee -a "$LOG/$NAME-summary.txt"
  [ "$RC" -eq 124 ] && echo "chunk=$IDX TIMEOUT — split further" | tee -a "$LOG/$NAME-summary.txt"
done
{
  echo "# AC-10d -race (split) — $PKG"
  echo
  echo "HEAD: \`$HEAD\` · parts=$PARTS · total top-level tests=$TOTAL · **fails=$TOTF races=$TOTR**"
  echo
  echo "Method: whole-package \`-race\` exceeded the 240s inner cap with no failure/hang (cumulative runtime), so the package was split into $PARTS name-scoped chunks, each run with \`-race -timeout=240s\` inside \`timeout 300\`."
  echo
  echo '```'
  cat "$LOG/$NAME-summary.txt"
  echo '```'
  echo
  echo "Raw logs: \`$LOG/$NAME-*.log\`"
} > "$WT/.agents/tester/RESULTS/ac-10d-$NAME.md"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git add -f "$WT/.agents/tester/RESULTS/ac-10d-$NAME.md" >/dev/null 2>&1 || true
  if git diff --cached --quiet 2>/dev/null; then echo nothing-to-commit; break; fi
  if git commit -m "test: cred-group shares: AC-10d -race $PKG split ($PARTS chunks)" -- "$WT/.agents/tester/RESULTS/ac-10d-$NAME.md" >/dev/null 2>&1; then echo "committed: $NAME"; break; fi
  sleep 5
done
echo "AGGREGATE fails=$TOTF races=$TOTR"
grep -E '^--- FAIL' "$LOG/$NAME-"*.log 2>/dev/null | sort -u | head -20
exit 0
