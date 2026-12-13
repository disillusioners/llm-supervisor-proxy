#!/usr/bin/env bash
# Phase-3 gate — run ONE targeted Go test leg in a package, gofmt the package's test files,
# write a compact evidence .md, and commit it plus the given paths.
# Usage: phase3-run-go-tests.sh <pkgdir-rel> <run-regex> <leg-name> <commit-msg> [path-to-commit ...]
set -u
PKG="$1"; RX="$2"; NAME="$3"; MSG="$4"; shift 4
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
unset DATABASE_URL PORT APPLY_ENV_OVERRIDES LOG_LEVEL
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
LOG=/tmp/lpw-p3/legs
mkdir -p "$LOG" "/tmp/lpw-p3/leg-$NAME-home"
cd "$WT" || { echo "WT-MISSING"; exit 8; }
echo "HEAD=$(git rev-parse HEAD)"
# gofmt ONLY the files this leg owns (never the whole package: it would rewrite peer/pre-existing files)
for p in "$@"; do case "$p" in *.go) gofmt -w "$p" >/dev/null 2>&1 || true;; esac; done
T0=$(date +%s)
timeout 300 env HOME="/tmp/lpw-p3/leg-$NAME-home" go test -count=1 -timeout=240s -v -run "$RX" "./$PKG/" > "$LOG/$NAME.log" 2>&1
RC=$?
T1=$(date +%s)
EV="$WT/.agents/tester/RESULTS/$NAME.md"
{
  echo "# $NAME — \`$PKG\` — regex \`$RX\`"
  echo
  echo "HEAD: \`$(git rev-parse HEAD)\`"
  echo "Command: \`timeout 300 env HOME=/tmp/lpw-p3/leg-$NAME-home go test -count=1 -timeout=240s -v -run '$RX' ./$PKG/\`"
  echo "Exit: $RC · wall: $((T1-T0))s · $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo
  echo '```'
  grep -E '^(=== RUN|--- PASS|--- FAIL|--- SKIP|ok[[:space:]]|FAIL[[:space:]])' "$LOG/$NAME.log" | head -250
  echo '```'
  echo
  echo "## Failure detail"
  echo '```'
  grep -A8 -E '^--- FAIL' "$LOG/$NAME.log" | head -160
  echo '```'
  echo
  echo "Raw log: \`$LOG/$NAME.log\`"
} > "$EV"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git add -f "$EV" >/dev/null 2>&1 || true
  for p in "$@"; do git add -f "$p" >/dev/null 2>&1 || true; done
  if git diff --cached --quiet 2>/dev/null; then echo "nothing-to-commit"; break; fi
  if git commit -m "$MSG" -- "$EV" >/dev/null 2>&1; then echo "committed: $MSG"; git rev-parse --short HEAD; break; fi
  sleep 5
done
if [ "$RC" -eq 0 ]; then echo "RESULT: PASS"; elif [ "$RC" -eq 124 ]; then echo "RESULT: TIMEOUT"; else echo "RESULT: FAIL"; fi
echo "pass_count=$(grep -cE '^--- PASS' "$LOG/$NAME.log" || true)"
echo "fail_count=$(grep -cE '^--- FAIL' "$LOG/$NAME.log" || true)"
grep -E '^--- FAIL' "$LOG/$NAME.log" | head -10
exit 0
