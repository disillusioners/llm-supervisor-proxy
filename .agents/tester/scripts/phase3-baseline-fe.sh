#!/usr/bin/env bash
# Phase-3 gate — FE baseline at base 58fbbcba: tsc error baseline (per file), vitest counts, test-file count.
# Usage: bash phase3-baseline-fe.sh
set -u
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
BASE=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-base-58fbbcba
MAIN=/home/nea/Code/opensource-projects/llm-supervisor-proxy
FE="$BASE/pkg/ui/frontend"
MD="$WT/.agents/tester/RESULTS/2026-12-13-cred-group-weight-baseline-fe.md"
LOG=/tmp/lpw-p3/base
mkdir -p "$LOG" /tmp/lpw-p3/base-fe-home

commit_md() {
  local msg="$1" k
  for k in 1 2 3 4 5 6 7 8 9 10; do
    git -C "$WT" add -f "$MD" >/dev/null 2>&1 || true
    if git -C "$WT" diff --cached --quiet 2>/dev/null; then echo "nothing-to-commit"; return 0; fi
    if git -C "$WT" commit -m "$msg" >/dev/null 2>&1; then echo "committed: $msg"; return 0; fi
    sleep 5
  done
  echo "COMMIT-FAILED"; return 1
}

if [ ! -e "$BASE/.git" ]; then
  for k in 1 2 3 4 5 6; do
    git -C "$MAIN" worktree add --detach "$BASE" 58fbbcba >/dev/null 2>&1 && break
    [ -d "$BASE/.git" ] && break
    sleep 10
  done
fi
BSHA=$(git -C "$BASE" rev-parse HEAD 2>/dev/null) || { echo "BASE-UNREADABLE"; exit 8; }
echo "base HEAD=$BSHA"
[ "$BSHA" = "58fbbcba82af2f2190fae83e7fb71a398488948c" ] || { echo "BASE-SHA-MISMATCH"; exit 9; }

LOCKDIFF=$(git -C "$WT" diff --name-only 58fbbcba..HEAD -- pkg/ui/frontend/package.json pkg/ui/frontend/package-lock.json)
echo "lockfile-delta=[${LOCKDIFF}]"
if [ ! -e "$FE/node_modules" ]; then
  ln -s "$WT/pkg/ui/frontend/node_modules" "$FE/node_modules" || echo "SYMLINK-FAILED (will npm ci fallback)"
  if [ ! -e "$FE/node_modules" ]; then
    ( cd "$FE" && timeout 600 npm ci --offline --no-audit --no-fund > "$LOG/npm-ci.log" 2>&1 ); echo "npm-ci exit=$?"
  fi
fi

T0=$(date +%s)
( cd "$FE" && timeout 240 env HOME=/tmp/lpw-p3/base-fe-home npx --no-install tsc --noEmit > "$LOG/tsc.log" 2>&1 )
TSC_RC=$?
T1=$(date +%s)
TS_TOTAL=$(grep -c 'error TS' "$LOG/tsc.log" || true)
sed 's/(.*//' "$LOG/tsc.log" | grep -E '\.tsx?$' | grep -v '^src/utils/__tests__/tsc-baseline' | sort | uniq -c | sort -rn > "$LOG/tsc-perfile.txt" || true
TS_FILES=$(wc -l < "$LOG/tsc-perfile.txt")

T2=$(date +%s)
( cd "$FE" && timeout 300 env HOME=/tmp/lpw-p3/base-fe-home npx vitest run > "$LOG/vitest.log" 2>&1 )
V_RC=$?
T3=$(date +%s)
NFILES=$(cd "$FE" && find src -name '*.test.ts*' | wc -l)
V_SUMMARY=$(grep -E 'Test Files|Tests[[:space:]]' "$LOG/vitest.log" | tail -4)

{
  echo "# Phase-0 FE baseline — credential-group internal shares"
  echo
  echo "Base commit: \`$BSHA\` · Worktree: \`$BASE\` · node \`$(node -v 2>/dev/null)\` · npm \`$(npm -v 2>/dev/null)\`"
  echo "FE manifest/lockfile delta base..HEAD: \`${LOCKDIFF:-EMPTY}\`"
  echo
  echo "## tsc --noEmit"
  echo
  echo "Command: \`timeout 240 npx --no-install tsc --noEmit\` (from pkg/ui/frontend)"
  echo "Exit: $TSC_RC · wall: $((T1-T0))s · total \`error TS\` lines: $TS_TOTAL · files: $TS_FILES"
  echo
  echo '```'
  cat "$LOG/tsc-perfile.txt"
  echo '```'
  echo
  echo "## vitest"
  echo
  echo "Command: \`timeout 300 npx vitest run\` · Exit: $V_RC · wall: $((T3-T2))s"
  echo
  echo '```'
  echo "$V_SUMMARY"
  echo '```'
  echo
  echo "Test files on disk (\`find src -name '*.test.ts*' | wc -l\`): **$NFILES**"
  echo
  echo "## BASELINE TO DIFF AGAINST"
  echo
  echo "- tsc: total errors **$TS_TOTAL** across **$TS_FILES** files (per-file table above; plan's expected 18/9 must be VERIFIED, not trusted)"
  echo "- FE test files: **$NFILES** (plan expected 60)"
  echo "- vitest: see summary block (files/tests counts); any later failure is net-new"
  echo
  echo "Raw logs: \`$LOG/tsc.log\`, \`$LOG/vitest.log\`"
} > "$MD"
commit_md "test: cred-group shares: Phase-0 FE baseline (tsc+vitest)"
echo "TSC_RC=$TSC_RC TS_TOTAL=$TS_TOTAL TS_FILES=$TS_FILES VITEST_RC=$V_RC FE_FILES=$NFILES"
cat "$LOG/tsc-perfile.txt" | head -15
echo "$V_SUMMARY"
exit 0
