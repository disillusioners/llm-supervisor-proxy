#!/usr/bin/env bash
# Repair the Phase-0 baseline stable red set: the first version intersected full `--- FAIL:` lines
# including per-run durations, so the intersection was empty. Recompute with durations normalized,
# append a CORRECTED block to the baseline artifact, and commit.
set -u
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
LOG=/tmp/lpw-p3/base
MD="$WT/.agents/tester/RESULTS/2026-12-13-cred-group-weight-baseline.md"
norm() { sed -E 's/^--- FAIL: ([^ ]+).*/--- FAIL: \1/' "$1" | grep -E '^--- FAIL' | sort -u; }
FILES=$(ls "$LOG"/run-*.log 2>/dev/null | wc -l)
echo "run_logs=$FILES"
first=$(ls "$LOG"/run-*.log | head -1)
norm "$first" > "$LOG/_stable.txt"
for f in "$LOG"/run-*.log; do
  norm "$f" > "$LOG/_cur.txt"
  comm -12 "$LOG/_stable.txt" "$LOG/_cur.txt" > "$LOG/_tmp.txt"
  mv "$LOG/_tmp.txt" "$LOG/_stable.txt"
done
echo "=== CORRECTED STABLE RED SET ($FILES runs) ==="
cat "$LOG/_stable.txt"
{
  echo
  echo "## BASELINE TO DIFF AGAINST — CORRECTED ($(date -u +%Y-%m-%dT%H:%M:%SZ))"
  echo
  echo "The first stable-set computation intersected un-normalised \`--- FAIL:\` lines (they carry a per-run duration), so it produced an empty set. Re-computed with the duration stripped:"
  echo
  echo '```'
  cat "$LOG/_stable.txt"
  echo '```'
  echo
  echo "Known-quarantined families: TestEngine_GetOrSelect_TOCTOU_CoolingReverify; TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked / _RedirectToPrivateIPBlocked; TestStoreEngine_CloseLifecycle; TestStoreEngine_PeakHourParity; TestConcurrentIncrementModelUsage_Stress / TestConcurrentDifferentBuckets_Stress."
} >> "$MD"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git -C "$WT" add -f "$MD" >/dev/null 2>&1 || true
  if git -C "$WT" diff --cached --quiet 2>/dev/null; then echo nothing-to-commit; break; fi
  if git -C "$WT" commit -m "test: cred-group shares: Phase-0 baseline stable red set CORRECTED (duration-normalised)" >/dev/null 2>&1; then echo "committed: corrected-stable-set"; break; fi
  sleep 5
done
exit 0
