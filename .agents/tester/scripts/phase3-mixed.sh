#!/usr/bin/env bash
# Phase-3 gate — AC-07b binary-level mixed-version rollback proof (+ static no-column proof).
# Usage: phase3-mixed.sh '<token-create-json-payload>'
set -u
TOKEN_JSON="${1:-{\"name\":\"p3-mix\"}}"
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
GOLD=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-golden-3a71ae3
MAIN=/home/nea/Code/opensource-projects/llm-supervisor-proxy
PORT=14545; STUB=19995; DIR=/tmp/lpw-p3/mix-run; HOMEDIR=/tmp/lpw-p3/mix2-home
DB="$HOMEDIR/.config/llm-supervisor-proxy/config.db"
mkdir -p "$DIR"
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
unset DATABASE_URL LOG_LEVEL
OUT="$DIR/out.txt"; : > "$OUT"
say() { echo "$@" | tee -a "$OUT"; }

# port hygiene: kill a stale listener on our ports only (verify cmdline)
for P in "$PORT" "$STUB"; do
  PID=$(ss -ltnp 2>/dev/null | awk -v p=":$P " 'index($0,p){match($0,/pid=[0-9]+/); if(RSTART>0) print substr($0,RSTART+4,RLENGTH-4)}' | head -1)
  [ -n "${PID:-}" ] && grep -qa 'llmproxy\|stub.py' "/proc/$PID/cmdline" 2>/dev/null && { say "killing stale $PID on $P"; kill -9 "$PID"; sleep 0.5; }
done

if [ ! -e "$GOLD/.git" ]; then
  git -C "$MAIN" worktree add --detach "$GOLD" 3a71ae3 >/dev/null 2>&1 || { say "GOLD-WORKTREE-FAILED"; exit 8; }
fi
OSHA=$(git -C "$GOLD" rev-parse HEAD); say "old-worktree HEAD=$OSHA"
( cd "$GOLD" && timeout 300 go build -o "$DIR/old" ./cmd ) > "$DIR/build-old.log" 2>&1 || { say "OLD-BUILD-FAILED"; tail -5 "$DIR/build-old.log"; exit 8; }
( cd "$WT" && timeout 300 go build -o "$DIR/new" ./cmd ) > "$DIR/build-new.log" 2>&1 || { say "NEW-BUILD-FAILED"; tail -5 "$DIR/build-new.log"; exit 8; }
NEWSHA=$(git -C "$WT" rev-parse HEAD)
say "new HEAD=$NEWSHA old=$(sha256sum "$DIR/old" | cut -d' ' -f1) new=$(sha256sum "$DIR/new" | cut -d' ' -f1)"

cat > "$DIR/stub.py" <<'PY'
from http.server import BaseHTTPRequestHandler, HTTPServer
import json, sys
class H(BaseHTTPRequestHandler):
    def do_POST(self):
        b = json.dumps({"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}).encode()
        self.send_response(200); self.send_header('Content-Type','application/json'); self.send_header('Content-Length',str(len(b))); self.end_headers(); self.wfile.write(b)
    def do_GET(self):
        b = json.dumps({"object":"list","data":[{"id":"stub-model","object":"model","owned_by":"stub"}]}).encode()
        self.send_response(200); self.send_header('Content-Type','application/json'); self.send_header('Content-Length',str(len(b))); self.end_headers(); self.wfile.write(b)
    def log_message(self, *a): pass
HTTPServer(('127.0.0.1', int(sys.argv[1])), H).serve_forever()
PY
python3 "$DIR/stub.py" "$STUB" > "$DIR/stub.log" 2>&1 & STUB_PID=$!
sleep 0.5

BIN=""
boot() {
  env -u DATABASE_URL APPLY_ENV_OVERRIDES=1 PORT="$PORT" HOME="$HOMEDIR" "$BIN" >> "$DIR/server.log" 2>&1 & SRV_PID=$!
  local i c; for i in $(seq 1 80); do c=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/fe/api/version" 2>/dev/null); [ "$c" = "200" ] && return 0; sleep 0.5; done; return 1
}
stop() { kill -TERM "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; sleep 0.5; }
api() { local m="$1" p="$2" d="${3:-}"; if [ -n "$d" ]; then curl -s -o "$DIR/b.json" -w '%{http_code}' -X "$m" "http://127.0.0.1:$PORT$p" -H 'Content-Type: application/json' -d "$d"; else curl -s -o "$DIR/b.json" -w '%{http_code}' -X "$m" "http://127.0.0.1:$PORT$p" -H 'Content-Type: application/json'; fi; }
chat() { curl -s -o "$DIR/c.json" -w '%{http_code}' -X POST "http://127.0.0.1:$PORT/v1/chat/completions" -H 'Content-Type: application/json' -H "Authorization: Bearer $TOKEN" -d '{"model":"mix-model","messages":[{"role":"user","content":"old-binary-check"}]}'; }
sq() { python3 -c "import sqlite3,sys;c=sqlite3.connect(sys.argv[1]);print(c.execute(sys.argv[2]).fetchone())" "$DB" "$1" 2>&1; }
squ() { python3 -c "import sqlite3,sys;c=sqlite3.connect(sys.argv[1]);c.execute(sys.argv[2]);c.commit()" "$DB" "$1" 2>&1; }

BIN="$DIR/new"; boot || { say "NEW-BOOT-FAILED"; tail -10 "$DIR/server.log"; exit 9; }
say "NEW booted pid=$SRV_PID"
say "seed cred-a=$(api POST /fe/api/credentials '{"id":"cred-a","provider":"opencode","api_key":"sk-a","base_url":"http://127.0.0.1:'"$STUB"'/v1"}')"
say "seed cred-b=$(api POST /fe/api/credentials '{"id":"cred-b","provider":"opencode","api_key":"sk-b","base_url":"http://127.0.0.1:'"$STUB"'/v1"}')"
say "seed pool-0=$(api POST /fe/api/credential-groups '{"id":"pool-0","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40}}')"
say "seed mix-model=$(api POST /fe/api/models '{"id":"mix-model","name":"Mix","enabled":true,"internal":true,"internal_model":"stub-model","credentials":[{"group_id":"pool-0","weight":50,"position":0}]}')"
TOKRESP=$(curl -s -X POST "http://127.0.0.1:$PORT/fe/api/tokens" -H 'Content-Type: application/json' -d "$TOKEN_JSON")
say "token-create-resp=$(echo "$TOKRESP" | head -c 300)"
TOKEN=$(printf '%s' "$TOKRESP" | python3 -c 'import json,sys
try:
  d=json.load(sys.stdin)
except Exception:
  d={}
print(d.get("token") or d.get("api_key") or d.get("key") or "")' 2>/dev/null)
say "token-empty=$([ -z "$TOKEN" ] && echo yes || echo no)"
say "GET pool-0 (new)=$(api GET /fe/api/credential-groups/pool-0) $(head -c 220 "$DIR/b.json")"
BEFORE_JSON=$(sq "select member_shares_json from credential_groups where id='pool-0'")
say "DB before old PUT=$BEFORE_JSON"
say "NEW chat=$(chat) $(head -c 160 "$DIR/c.json")"
stop

BIN="$DIR/old"; boot || { say "OLD-BOOT-FAILED"; tail -10 "$DIR/server.log"; exit 9; }
say "OLD booted pid=$SRV_PID (version=$(api GET /fe/api/version) $(head -c 80 "$DIR/b.json"))"
say "OLD GET pool-0=$(api GET /fe/api/credential-groups/pool-0) body=$(head -c 260 "$DIR/b.json")"
say "OLD PUT rename=$(api PUT /fe/api/credential-groups/pool-0 '{"id":"pool-0","name":"PoolRenamed","provider":"opencode","members":["cred-a","cred-b"]}')"
say "OLD GET after rename=$(api GET /fe/api/credential-groups/pool-0) body=$(head -c 260 "$DIR/b.json")"
AFTER_JSON=$(sq "select member_shares_json from credential_groups where id='pool-0'")
say "DB after old PUT=$AFTER_JSON unchanged=$([ "$BEFORE_JSON" = "$AFTER_JSON" ] && echo YES || echo NO)"
say "OLD chat=$(chat) body=$(head -c 200 "$DIR/c.json")"
stop

BIN="$DIR/new"; boot || { say "NEW-REBOOT-FAILED"; tail -10 "$DIR/server.log"; exit 9; }
say "NEW rebooted: GET pool-0=$(api GET /fe/api/credential-groups/pool-0) body=$(head -c 260 "$DIR/b.json")"
say "NEW after reboot: 037=$(sq "select version from schema_migrations where version='037'")"
stop

say "--- static no-column proof ---"
say "golden(3a71ae3) member_shares hits=$(git -C "$GOLD" show HEAD:pkg/store/database/credential_group.go | grep -c member_shares)"
say "origin/master sha=$(git -C "$WT" rev-parse origin/master 2>/dev/null)"
say "origin/master member_shares hits=$(git -C "$WT" show origin/master:pkg/store/database/credential_group.go 2>/dev/null | grep -c member_shares)"
say "SELECT literals (old):"; git -C "$GOLD" show HEAD:pkg/store/database/credential_group.go | grep -n 'SELECT' | head -6 | tee -a "$OUT"
say "down-runner refs in migrate.go=$(git -C "$WT" show HEAD:pkg/store/database/migrate.go | grep -c 'down' || true)"
kill -TERM "$STUB_PID" 2>/dev/null
say "CLEANUP done"

{
  echo "# AC-07b mixed-version rollback proof"
  echo
  echo "old worktree \`$GOLD\` (HEAD $OSHA) · new HEAD \`$NEWSHA\` · ports $PORT/$STUB · HOME \`$HOMEDIR\`"
  echo
  echo '```'
  cat "$OUT"
  echo '```'
} > "$WT/.agents/tester/RESULTS/ac-07b.txt"
cp "$WT/.agents/tester/RESULTS/ac-07b.txt" "$DIR/ac-07b.md"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git -C "$WT" add -f "$WT/.agents/tester/RESULTS/ac-07b.txt" >/dev/null 2>&1 || true
  if git -C "$WT" diff --cached --quiet 2>/dev/null; then echo "nothing-to-commit"; break; fi
  if git -C "$WT" commit -m "test: cred-group shares: mixed-version rollback proof (AC-07b)" >/dev/null 2>&1; then echo "committed: ac-07b"; break; fi
  sleep 5
done
tail -45 "$OUT"
exit 0
