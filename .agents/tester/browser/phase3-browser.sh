#!/usr/bin/env bash
# phase3-browser.sh — Phase-3 gate leg LBROWSER runner (AC-01e / AC-11 / AC-12a).
# Production code FROZEN: everything is built in a SCRATCH copy of HEAD under
# /tmp/lpw-p3/browser (git archive | tar), never in the worktree.
#
#   1. scratch tree = git archive HEAD (source only, no .git, no node_modules)
#   2. FE           = symlink node_modules from the WT; `npm run build` IN THE SCRATCH
#   3. binary       = go build ./cmd IN THE SCRATCH (cached Go 1.26, GOTOOLCHAIN=local)
#   4. boot         = hermetic: env -u DATABASE_URL APPLY_ENV_OVERRIDES=1 PORT=14531 HOME=<scratch>/home
#   5. harness      = node phase3-browser.mjs (self-timeout 240s; caller wraps in `timeout 600`)
#   6. cleanup      = kill ONLY our PIDs (cmdline verified), free the port, wipe the scratch tree
#
# Ports: 14531 (server) + 19994 (stub, unused by this leg). Never 14537/14541/14543/19991/19992/19993/8088.
# Output: harness stderr (per-assertion lines), then the single `BROWSER:` line, then the
#         CI-static answer and the committed-bundle staleness answer.
set -uo pipefail

WT="${WT:-/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight}"
S=/tmp/lpw-p3/browser
TREE="$S/tree"
HOMEDIR="$S/home"
TMPDIR_S="$S/tmp"
PORT="${PORT:-14531}"
NODE=/home/nea/.nvm/versions/node/v24.23.0/bin/node
GO_BIN=/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin
HARNESS="$WT/.agents/tester/browser/phase3-browser.mjs"
SERVER_PID=""
HARNESS_RC=""

say() { printf '[phase3-browser] %s\n' "$*"; }
fail() { say "FAIL: $*"; echo "BROWSER: FAIL — runner: $*"; exit 1; }
port_busy() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

cleanup() {
  local rc=$?
  if [ -n "$SERVER_PID" ] && [ -r "/proc/$SERVER_PID/cmdline" ]; then
    if tr '\0' ' ' < "/proc/$SERVER_PID/cmdline" | grep -q "$S/llmproxy"; then
      kill "$SERVER_PID" 2>/dev/null
      for _ in $(seq 1 40); do [ -d "/proc/$SERVER_PID" ] || break; sleep 0.25; done
      [ -d "/proc/$SERVER_PID" ] && kill -9 "$SERVER_PID" 2>/dev/null
      say "server pid $SERVER_PID stopped (cmdline verified as $S/llmproxy)"
    else
      say "pid $SERVER_PID is NOT our binary — left untouched"
    fi
  fi
  # chromium children launched by the harness carry OUR scratch TMPDIR in --user-data-dir
  pkill -TERM -f "user-data-dir=$TMPDIR_S" 2>/dev/null
  sleep 0.5
  if port_busy "$PORT"; then say "WARN: port $PORT still busy after cleanup"; else say "port $PORT free"; fi
  case "$S" in
    /tmp/lpw-p3/browser)
      say "scratch footprint before wipe: $(du -sh "$TREE" "$S/llmproxy" 2>/dev/null | tr '\n' ' ')"
      rm -rf "$TREE" "$S/llmproxy" "$HOMEDIR" "$TMPDIR_S"
      say "scratch tree/binary/home wiped (logs kept: $S/*.log)";;
    *) say "refusing to wipe unexpected scratch path $S";;
  esac
  exit "$rc"
}
trap cleanup EXIT

cd "$WT" || fail "cannot cd to WT"
case "$PORT" in 14537|14541|14543|19991|19992|19993|8088) fail "forbidden port $PORT";; esac
say "WT=$WT HEAD=$(git -C "$WT" rev-parse --short HEAD) PORT=$PORT"
[ -f "$HARNESS" ] || fail "harness missing: $HARNESS"
[ -x "$NODE" ] || fail "node missing: $NODE"
[ -x "$GO_BIN/go" ] || fail "go toolchain missing: $GO_BIN/go"
[ -d "$WT/pkg/ui/frontend/node_modules" ] || fail "WT node_modules missing (symlink source)"
if port_busy "$PORT"; then fail "port $PORT already busy — refusing to start (never killing a foreign listener)"; fi

# ---------------------------------------------------------------- 1. scratch tree
mkdir -p "$TREE" "$HOMEDIR" "$TMPDIR_S" || fail "cannot create scratch dirs"
rm -rf "$TREE" && mkdir -p "$TREE"
say "scratch tree: git archive HEAD | tar -x -> $TREE"
git -C "$WT" archive HEAD | tar -x -C "$TREE" || fail "git archive/tar failed"
ln -sfn "$WT/pkg/ui/frontend/node_modules" "$TREE/pkg/ui/frontend/node_modules"

# ---------------------------------------------------------------- 2. FE build (scratch)
say "FE build (scratch): npm run build (= vite build)"
( cd "$TREE/pkg/ui/frontend" && PATH=/home/nea/.nvm/versions/node/v24.23.0/bin:$PATH npm run build ) > "$S/fe-build.log" 2>&1 \
  || { tail -20 "$S/fe-build.log"; fail "npm run build failed (log: $S/fe-build.log)"; }
tail -4 "$S/fe-build.log"
if grep -rlq 'credential-group-member-share-input' "$TREE/pkg/ui/static" 2>/dev/null; then
  say "fresh scratch bundle CONTAINS credential-group-member-share-input ($(du -sh "$TREE/pkg/ui/static" | cut -f1))"
else
  say "WARN: fresh scratch bundle does NOT contain credential-group-member-share-input"
fi

# ---------------------------------------------------------------- 3. binary (scratch)
say "Go build (scratch): go build -o $S/llmproxy ./cmd"
( cd "$TREE" && PATH="$GO_BIN:$PATH" GOTOOLCHAIN=local go build -o "$S/llmproxy" ./cmd ) > "$S/go-build.log" 2>&1 \
  || { tail -20 "$S/go-build.log"; fail "go build failed (log: $S/go-build.log)"; }
say "binary: $(ls -la "$S/llmproxy" | awk '{print $5" bytes"}')"

# ---------------------------------------------------------------- 4. hermetic boot
# strip any inherited OAUTH2_* env: a leaked OAUTH2_ENABLED would gate /fe/api/* (probe: /fe/api/version stays exempt, so readiness would lie)
OAUTH_UNSET=""
for k in $(env | grep -o '^OAUTH[A-Z0-9_]*'); do OAUTH_UNSET="$OAUTH_UNSET -u $k"; done
say "inherited OAuth2-ish env vars stripped:${OAUTH_UNSET:- none}"
say "hermetic boot: env -u DATABASE_URL$OAUTH_UNSET APPLY_ENV_OVERRIDES=1 PORT=$PORT HOME=$HOMEDIR"
( cd "$S" && exec env -u DATABASE_URL $OAUTH_UNSET APPLY_ENV_OVERRIDES=1 PORT="$PORT" HOME="$HOMEDIR" "$S/llmproxy" ) > "$S/server.log" 2>&1 &
SERVER_PID=$!
READY=0
for _ in $(seq 1 60); do
  [ -d "/proc/$SERVER_PID" ] || break
  if "$NODE" -e "fetch('http://127.0.0.1:$PORT/fe/api/version').then(r=>process.exit(r.ok?0:1)).catch(()=>process.exit(1))" >/dev/null 2>&1; then READY=1; break; fi
  sleep 1
done
if [ "$READY" != 1 ]; then
  tail -15 "$S/server.log"
  fail "server did not become ready on :$PORT within 60s (log: $S/server.log)"
fi
say "server ready pid=$SERVER_PID version=$("$NODE" -e "fetch('http://127.0.0.1:$PORT/fe/api/version').then(r=>r.text()).catch(()=>'n/a')")"

# ---------------------------------------------------------------- 5. harness
say "harness: $NODE $HARNESS (BASE_URL=http://127.0.0.1:$PORT, TMPDIR=$TMPDIR_S)"
BASE_URL="http://127.0.0.1:$PORT" TMPDIR="$TMPDIR_S" timeout 300 "$NODE" "$HARNESS" > "$S/harness.stdout.log" 2> "$S/harness.stderr.log"
HARNESS_RC=$?
cat "$S/harness.stderr.log"
if grep -q '^BROWSER: ' "$S/harness.stdout.log"; then cat "$S/harness.stdout.log"; else echo "BROWSER: FAIL — harness exited rc=$HARNESS_RC without a verdict line (stdout: $(head -c 300 "$S/harness.stdout.log"))"; fi
say "harness exit code: $HARNESS_RC"

# ---------------------------------------------------------------- 6. answers the gate asked for
echo "=== CI-static: grep -rn 'npm run build\\|vite build' Dockerfile .github/workflows/ ==="
CI_GREP="$(grep -rn 'npm run build\|vite build' Dockerfile .github/workflows/ 2>/dev/null | head -10)"
if [ -n "$CI_GREP" ]; then
  echo "$CI_GREP"; echo "CI-static answer: YES — CI/Dockerfile rebuilds the FE"
else
  echo "(no match)"; echo "CI-static answer: NO — nothing in Dockerfile/.github/workflows regenerates pkg/ui/static; the image embeds the COMMITTED bundle"
fi
echo "=== stale bundle: git grep -l credential-group-member-share-input HEAD -- pkg/ui/static ==="
if STALE="$(git -C "$WT" grep -l credential-group-member-share-input HEAD -- pkg/ui/static 2>/dev/null)"; then
  echo "$STALE" | sed "s|^HEAD:||"; echo "stale-bundle answer: NO — the committed bundle at HEAD contains credential-group-member-share-input"
else
  echo "(no match)"; echo "stale-bundle answer: YES — the committed bundle at HEAD is STALE (lacks credential-group-member-share-input)"
fi
echo "=== screenshots ==="
ls -la "$WT"/.agents/tester/RESULTS/cred-group-weight-*.png 2>/dev/null | awk '{print $5, $NF}'
echo "=== worktree status (tracked dirt must be unchanged by this leg) ==="
git -C "$WT" status --porcelain | head -20
exit "$HARNESS_RC"
