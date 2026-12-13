#!/usr/bin/env bash
# Phase-3 gate — anti-vacuity, corrected: the full-suite logs are NON-verbose (no `--- PASS` names),
# so prove execution per package with targeted VERBOSE runs of exactly the added test functions.
# Usage: phase3-anti-vacuous-2.sh
set -u
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
LOG=/tmp/lpw-p3/av2
mkdir -p "$LOG" /tmp/lpw-p3/av2-home
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
unset DATABASE_URL PORT APPLY_ENV_OVERRIDES LOG_LEVEL
cd "$WT" || { echo WT-MISSING; exit 8; }
HEAD=$(git rev-parse HEAD)
echo "HEAD=$HEAD"
git diff 58fbbcba..HEAD -U0 -- '*_test.go' | grep -E '^\+func Test[A-Za-z0-9_]+' \
  | sed -E 's/^\+func (Test[A-Za-z0-9_]+).*/\1/' | sort -u > "$LOG/added.txt"
echo "added=$(wc -l < "$LOG/added.txt")"
: > "$LOG/passed.txt"
for DIR in pkg/models pkg/store/database pkg/credentiallb pkg/modelscache pkg/ui; do
  RX=""
  while read -r N; do
    [ -z "$N" ] && continue
    if git grep -q "func ${N}(" -- "$DIR"/*_test.go 2>/dev/null; then RX="${RX}${N}|"; fi
  done < "$LOG/added.txt"
  RX="${RX%|}"
  [ -z "$RX" ] && { echo "dir=$DIR no-added-tests"; continue; }
  CNT=$(printf '%s' "$RX" | tr '|' '\n' | wc -l)
  echo "dir=$DIR targeted=$CNT"
  timeout 300 env HOME=/tmp/lpw-p3/av2-home go test -count=1 -timeout=240s -v -run "^(${RX})$" "./$DIR/" > "$LOG/${DIR//\//-}.log" 2>&1
  RC=$?
  echo "dir=$DIR exit=$RC pass_lines=$(grep -cE '^--- PASS' "$LOG/${DIR//\//-}.log" || true)"
  grep -E '^--- PASS: ' "$LOG/${DIR//\//-}.log" | sed -E 's/^--- PASS: ([^ ]+).*/\1/' | sort -u >> "$LOG/passed.txt"
done
sort -u "$LOG/passed.txt" -o "$LOG/passed.txt"
OKC=0; MISS=0; : > "$LOG/miss.txt"
while read -r N; do
  [ -z "$N" ] && continue
  if grep -qx "$N" "$LOG/passed.txt"; then OKC=$((OKC+1)); else MISS=$((MISS+1)); echo "$N" >> "$LOG/miss.txt"; fi
done < "$LOG/added.txt"
echo "GO_ANTIVACUOUS ok=$OKC miss=$MISS"
cat "$LOG/miss.txt" | head -40
{
  echo "# AC-10 anti-vacuity (corrected — targeted verbose runs)"
  echo
  echo "HEAD: \`$HEAD\` · added Go test funcs: $(wc -l < "$LOG/added.txt") · **ok=$OKC miss=$MISS**"
  echo
  echo "Method: the committed full-suite logs are non-verbose (package \`ok\` lines only), so each added test function was executed in a targeted \`go test -v -run '^(name|...)\$'\` per owning package; every name must appear as a literal \`--- PASS: <name>\`."
  echo
  echo '```'
  cat "$LOG/miss.txt"
  echo '```'
  echo
  echo "Raw logs: \`$LOG/*.log\`"
} > "$WT/.agents/tester/RESULTS/ac-10-anti-vacuous.md"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git add -f "$WT/.agents/tester/RESULTS/ac-10-anti-vacuous.md" >/dev/null 2>&1 || true
  if git diff --cached --quiet 2>/dev/null; then echo nothing-to-commit; break; fi
  if git commit -m "test: cred-group shares: AC-10 anti-vacuity (targeted verbose)" -- "$WT/.agents/tester/RESULTS/ac-10-anti-vacuous.md" >/dev/null 2>&1; then echo "committed: anti-vacuous2"; break; fi
  sleep 5
done
exit 0
