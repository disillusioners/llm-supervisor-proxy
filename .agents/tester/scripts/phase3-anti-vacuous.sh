#!/usr/bin/env bash
# Phase-3 gate — anti-vacuity: every test function ADDED on this branch must appear as a literal
# `--- PASS: <name>` line in at least one HEAD full-suite log. FE: every added/changed test file must
# contain positive `it(`/`test(` cases and the vitest suite must be green (file counts already recorded).
# Usage: phase3-anti-vacuous.sh
set -u
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
LOG=/tmp/lpw-p3/suite
OUT=/tmp/lpw-p3/anti-vacuous.txt
mkdir -p /tmp/lpw-p3
cd "$WT" || { echo WT-MISSING; exit 8; }
HEAD=$(git rev-parse HEAD)
: > "$OUT"
say() { echo "$@" | tee -a "$OUT"; }
say "HEAD=$HEAD"

# --- Go: added test functions vs base ---
git diff 58fbbcba..HEAD -U0 -- '*_test.go' | grep -E '^\+func Test[A-Za-z0-9_]+' \
  | sed -E 's/^\+func (Test[A-Za-z0-9_]+).*/\1/' | sort -u > /tmp/lpw-p3/added-go.txt
say "added_go_test_funcs=$(wc -l < /tmp/lpw-p3/added-go.txt)"
LOGS=$(ls "$LOG"/run-*.log 2>/dev/null | wc -l)
say "suite_logs=$LOGS"
MISS=0; OKC=0; DUP=0
while read -r T; do
  [ -z "$T" ] && continue
  N=$(grep -hE "^--- PASS: ${T}([[:space:]]|$)" "$LOG"/run-*.log 2>/dev/null | wc -l)
  if [ "$N" -eq 0 ]; then MISS=$((MISS+1)); say "MISS $T"; else OKC=$((OKC+1)); [ "$N" -gt 1 ] && { DUP=$((DUP+1)); say "DUP($N) $T"; }; fi
done < /tmp/lpw-p3/added-go.txt
say "GO_ANTIVACUOUS ok=$OKC miss=$MISS dup=$DUP"

# --- FE: added/changed test files must contain positive cases ---
git diff --name-only 58fbbcba..HEAD -- 'pkg/ui/frontend/src/**' | grep -E '__tests__|\.test\.' > /tmp/lpw-p3/added-fe-files.txt || true
FE_FILES=$(wc -l < /tmp/lpw-p3/added-fe-files.txt)
say "fe_changed_test_files=$FE_FILES"
FE_ZERO=0
while read -r F; do
  [ -z "$F" ] && continue
  [ -f "$F" ] || { say "FE-MISSING $F"; continue; }
  C=$(grep -cE '(^|[[:space:]])(it|test)\(' "$F" || true)
  say "FE $F cases=$C"
  [ "$C" -eq 0 ] && FE_ZERO=$((FE_ZERO+1))
done < /tmp/lpw-p3/added-fe-files.txt
say "FE_ANTIVACUOUS zero_case_files=$FE_ZERO"

{
  echo "# AC-10 anti-vacuity"
  echo
  echo "HEAD: \`$HEAD\` · suite logs: $LOGS · added Go test funcs: $(wc -l < /tmp/lpw-p3/added-go.txt)"
  echo
  echo "Go: **ok=$OKC miss=$MISS dup=$DUP** (each added name must appear as a literal \`--- PASS: <name>\` at least once)"
  echo
  echo '```'
  cat /tmp/lpw-p3/added-go.txt
  echo '```'
  echo
  echo "FE: changed test files=$FE_FILES · zero-case files=$FE_ZERO"
  echo
  echo '```'
  cat /tmp/lpw-p3/added-fe-files.txt
  echo '```'
} > "$WT/.agents/tester/RESULTS/ac-10-anti-vacuous.md"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git add -f "$WT/.agents/tester/RESULTS/ac-10-anti-vacuous.md" >/dev/null 2>&1 || true
  if git diff --cached --quiet 2>/dev/null; then echo nothing-to-commit; break; fi
  if git commit -m "test: cred-group shares: AC-10 anti-vacuity" -- "$WT/.agents/tester/RESULTS/ac-10-anti-vacuous.md" >/dev/null 2>&1; then echo "committed: anti-vacuous"; break; fi
  sleep 5
done
tail -30 "$OUT"
exit 0
