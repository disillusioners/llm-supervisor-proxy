#!/usr/bin/env bash
# Phase-3 gate — FE gate at the current HEAD worktree: tsc delta vs the re-measured baseline + full vitest.
# Usage: phase3-fe-gate.sh
set -u
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
FE="$WT/pkg/ui/frontend"
LOG=/tmp/lpw-p3/fe
mkdir -p "$LOG" /tmp/lpw-p3/fe-home
BASE_MD="$WT/.agents/tester/RESULTS/2026-12-13-cred-group-weight-baseline-fe.md"
B_TOTAL=$(grep -oE 'total errors \*\*[0-9]+\*\*' "$BASE_MD" 2>/dev/null | grep -oE '[0-9]+' | head -1)
B_FILES=$(grep -oE 'across \*\*[0-9]+\*\* files' "$BASE_MD" 2>/dev/null | grep -oE '[0-9]+' | head -1)
B_NFILES=$(grep -oE 'FE test files: \*\*[0-9]+\*\*' "$BASE_MD" 2>/dev/null | grep -oE '[0-9]+' | head -1)
echo "baseline: tsc_total=${B_TOTAL:-?} tsc_files=${B_FILES:-?} fe_files=${B_NFILES:-?}"
cd "$WT" || { echo "WT-MISSING"; exit 8; }
HEAD=$(git rev-parse HEAD)
T0=$(date +%s)
( cd "$FE" && timeout 240 env HOME=/tmp/lpw-p3/fe-home npx --no-install tsc --noEmit > "$LOG/tsc.log" 2>&1 ); TSC_RC=$?
T1=$(date +%s)
TS_TOTAL=$(grep -c 'error TS' "$LOG/tsc.log" || true)
sed 's/(.*//' "$LOG/tsc.log" | grep -E '\.tsx?$' | sort | uniq -c | sort -rn > "$LOG/tsc-perfile.txt" || true
TS_FILES=$(wc -l < "$LOG/tsc-perfile.txt")
[ -n "${B_TOTAL:-}" ] && DELTA_TOTAL=$((TS_TOTAL - B_TOTAL)) || DELTA_TOTAL="?"
[ -n "${B_FILES:-}" ] && DELTA_FILES=$((TS_FILES - B_FILES)) || DELTA_FILES="?"
T2=$(date +%s)
( cd "$FE" && timeout 300 env HOME=/tmp/lpw-p3/fe-home npx vitest run > "$LOG/vitest.log" 2>&1 ); V_RC=$?
T3=$(date +%s)
NFILES=$(cd "$FE" && find src -name '*.test.ts*' | wc -l)
V_SUMMARY=$(grep -E 'Test Files|Tests[[:space:]]|FAIL' "$LOG/vitest.log" | tail -8)
EV="$WT/.agents/tester/RESULTS/ac-10bc-fe-gate.md"
{
  echo "# AC-10b/AC-10c FE gate — HEAD"
  echo
  echo "HEAD: \`$HEAD\` · baseline: tsc ${B_TOTAL:-?} errors / ${B_FILES:-?} files · FE files ${B_NFILES:-?}"
  echo
  echo "## tsc --noEmit"
  echo "Exit: $TSC_RC · wall: $((T1-T0))s · total: $TS_TOTAL · files: $TS_FILES · DELTA vs baseline: total=$DELTA_TOTAL files=$DELTA_FILES"
  echo
  echo '```'
  cat "$LOG/tsc-perfile.txt"
  echo '```'
  echo
  echo "## vitest run"
  echo "Exit: $V_RC · wall: $((T3-T2))s · FE test files on disk: $NFILES"
  echo
  echo '```'
  echo "$V_SUMMARY"
  echo '```'
  echo
  echo "Raw logs: \`$LOG/tsc.log\`, \`$LOG/vitest.log\`"
} > "$EV"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git add -f "$EV" >/dev/null 2>&1 || true
  if git diff --cached --quiet 2>/dev/null; then echo "nothing-to-commit"; break; fi
  if git commit -m "test: cred-group shares: AC-10b/10c FE gate (tsc delta $DELTA_TOTAL/$DELTA_FILES, vitest exit $V_RC)" >/dev/null 2>&1; then echo "committed: fe-gate"; break; fi
  sleep 5
done
echo "TSC_RC=$TSC_RC TS_TOTAL=$TS_TOTAL TS_FILES=$TS_FILES DELTA_TOTAL=$DELTA_TOTAL DELTA_FILES=$DELTA_FILES VITEST_RC=$V_RC FE_FILES=$NFILES"
echo "$V_SUMMARY"
head -12 "$LOG/tsc-perfile.txt"
exit 0
