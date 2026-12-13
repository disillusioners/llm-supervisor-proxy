#!/usr/bin/env bash
# Phase-3 gate — FULL live API row matrix on a hermetic local instance (one bash call, own ports/HOME).
# Usage: phase3-api-live.sh [suffix] [port] [stub-port]   (defaults: live2 14541 19992)
set -u
SUF="${1:-live2}"; PORT="${2:-14541}"; STUB="${3:-19992}"
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
DIR="/tmp/lpw-p3/api-$SUF"; HOMEDIR="/tmp/lpw-p3/api-$SUF-home"
DB="$HOMEDIR/.config/llm-supervisor-proxy/config.db"
mkdir -p "$DIR"
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
unset DATABASE_URL LOG_LEVEL
EV="$WT/.agents/tester/RESULTS/ac-live-$SUF.md"
OUT="$DIR/out.txt"; : > "$OUT"
say() { echo "$@" | tee -a "$OUT"; }

# --- build ---
( cd "$WT" && timeout 300 go build -o "$DIR/llmproxy" ./cmd ) > "$DIR/build.log" 2>&1 || { say "BUILD-FAILED"; tail -5 "$DIR/build.log"; exit 8; }
HEAD=$(git -C "$WT" rev-parse HEAD); say "HEAD=$HEAD binary=$(sha256sum "$DIR/llmproxy" | cut -d' ' -f1)"

# --- stub upstream ---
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

boot() {
  env -u DATABASE_URL APPLY_ENV_OVERRIDES=1 PORT="$PORT" HOME="$HOMEDIR" "$DIR/llmproxy" >> "$DIR/server.log" 2>&1 &
  SRV_PID=$!
  local i c
  for i in $(seq 1 80); do
    c=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/fe/api/version" 2>/dev/null)
    [ "$c" = "200" ] && return 0
    sleep 0.5
  done
  return 1
}
stop() { kill -TERM "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; sleep 0.5; }
api() { local m="$1" p="$2" d="${3:-}"; if [ -n "$d" ]; then curl -s -o "$DIR/body.json" -w '%{http_code}' -X "$m" "http://127.0.0.1:$PORT$p" -H 'Content-Type: application/json' -d "$d"; else curl -s -o "$DIR/body.json" -w '%{http_code}' -X "$m" "http://127.0.0.1:$PORT$p" -H 'Content-Type: application/json'; fi; }
chat() { curl -s -o "$DIR/chat.json" -w '%{http_code}' -X POST "http://127.0.0.1:$PORT/v1/chat/completions" -H 'Content-Type: application/json' -d '{"model":"ac-model","messages":[{"role":"user","content":"degrade-check"}]}'; }
sq() { python3 -c "import sqlite3,sys;c=sqlite3.connect(sys.argv[1]);r=c.execute(sys.argv[2]).fetchone();print(r)" "$DB" "$1" 2>&1; }
squ() { python3 -c "import sqlite3,sys;c=sqlite3.connect(sys.argv[1]);c.execute(sys.argv[2]);c.commit()" "$DB" "$1" 2>&1; }
marker() { echo "=== $1 $(date -u +%FT%TZ) ===" >> "$DIR/server.log"; }
since_marker() { awk -v m="=== $1 " 'index($0,m){f=1;next} f' "$DIR/server.log"; }

boot || { say "BOOT-FAILED"; tail -20 "$DIR/server.log"; exit 9; }
say "BOOTED pid=$SRV_PID port=$PORT"

# --- seed PRELUDE ---
say "--- seed ---"
say "cred-a: $(api POST /fe/api/credentials '{"id":"cred-a","provider":"opencode","api_key":"sk-a","base_url":"http://127.0.0.1:'"$STUB"'/v1"}') $(head -c 120 "$DIR/body.json")"
say "cred-b: $(api POST /fe/api/credentials '{"id":"cred-b","provider":"opencode","api_key":"sk-b","base_url":"http://127.0.0.1:'"$STUB"'/v1"}')"
say "cred-c: $(api POST /fe/api/credentials '{"id":"cred-c","provider":"opencode","api_key":"sk-c","base_url":"http://127.0.0.1:'"$STUB"'/v1"}')"
say "pool-0: $(api POST /fe/api/credential-groups '{"id":"pool-0","name":"Pool Zero","provider":"opencode","members":["cred-a","cred-b"]}')"
say "ac-model: $(api POST /fe/api/models '{"id":"ac-model","name":"AC Model","enabled":true,"internal":true,"internal_model":"stub-model","credentials":[{"group_id":"pool-0","weight":50,"position":0},{"credential_id":"cred-c","weight":50,"position":1}]}') $(head -c 100 "$DIR/body.json")"

# --- AC-01a ---
say "--- AC-01a ---"
say "POST pool-1=$(api POST /fe/api/credential-groups '{"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40}}') body=$(cat "$DIR/body.json")"
say "GET pool-1=$(api GET /fe/api/credential-groups/pool-1) body=$(cat "$DIR/body.json")"
say "GET list=$(api GET /fe/api/credential-groups) contains_pool1=$(grep -c '"pool-1"' "$DIR/body.json")"

# --- AC-01b ---
say "--- AC-01b ---"
say "PUT 40/60=$(api PUT /fe/api/credential-groups/pool-1 '{"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":40,"cred-b":60}}')"
say "GET=$(api GET /fe/api/credential-groups/pool-1) body=$(cat "$DIR/body.json")"

# --- AC-06a / AC-06b (preserve) ---
say "--- AC-06a/b ---"
say "PUT omit-shares=$(api PUT /fe/api/credential-groups/pool-1 '{"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"]}')"
say "GET after omit=$(api GET /fe/api/credential-groups/pool-1) body=$(cat "$DIR/body.json")"
say "PUT null=$(api PUT /fe/api/credential-groups/pool-1 '{"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"member_shares":null}')"
say "GET after null=$(api GET /fe/api/credential-groups/pool-1) body=$(cat "$DIR/body.json")"

# --- AC-01c clear ---
say "--- AC-01c ---"
say "PUT {}: $(api PUT /fe/api/credential-groups/pool-1 '{"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{}}')"
say "GET after clear=$(api GET /fe/api/credential-groups/pool-1) body=$(cat "$DIR/body.json")"
say "DB member_shares_json=$(sq "select member_shares_json from credential_groups where id='pool-1'")"

# --- AC-01d restart (shares set again first) ---
say "--- AC-01d ---"
say "PUT 60/40 again=$(api PUT /fe/api/credential-groups/pool-1 '{"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40}}')"
marker RESTART-01d
stop; boot || { say "RESTART-FAILED"; exit 9; }
say "GET after restart=$(api GET /fe/api/credential-groups/pool-1) body=$(cat "$DIR/body.json")"
say "restart log errors=$(since_marker RESTART-01d | grep -ciE 'error|panic' || true)"

# --- AC-05a live write-seam WARN ---
say "--- AC-05a live ---"
marker WARN-PARKED
say "PUT park cred-a=$(api PUT /fe/api/credential-groups/pool-1 '{"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":0,"cred-b":100}}')"
PARKED=$(since_marker WARN-PARKED | grep -c 'parked' || true)
say "parked-WARN-lines=$PARKED"
since_marker WARN-PARKED | grep 'parked' | head -2

# --- AC-05b / AC-05c ---
say "--- AC-05b ---"
say "POST all-zero=$(api POST /fe/api/credential-groups '{"id":"pool-z","name":"Z","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":0,"cred-b":0}}') body=$(cat "$DIR/body.json")"
say "GET pool-z=$(api GET /fe/api/credential-groups/pool-z)"
say "--- AC-05c ---"
say "missing=$(api POST /fe/api/credential-groups '{"id":"pool-c1","name":"C1","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60}}') body=$(cat "$DIR/body.json")"
say "unknown=$(api POST /fe/api/credential-groups '{"id":"pool-c2","name":"C2","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40,"ghost":1}}') body=$(cat "$DIR/body.json")"
say "negative=$(api POST /fe/api/credential-groups '{"id":"pool-c3","name":"C3","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":-1,"cred-b":2}}') body=$(cat "$DIR/body.json")"
say "ceiling=$(api POST /fe/api/credential-groups '{"id":"pool-c4","name":"C4","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":1000000001,"cred-b":2}}') body=$(cat "$DIR/body.json")"
say "multi-violation=$(api POST /fe/api/credential-groups '{"id":"pool-c5","name":"C5","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":-1,"ghost":1}}') body=$(cat "$DIR/body.json")"

# --- AC-05d..05h degrade rows (direct SQL + restart + chat) ---
degrade() {
  local name="$1" json="$2"
  say "--- $name ---"
  say "sql=$(squ "update credential_groups set member_shares_json='$json' where id='pool-0'")"
  marker "DEGRADE-$name"
  stop; boot || { say "RESTART-FAILED-$name"; return; }
  local code; code=$(chat)
  say "$name chat_code=$code body=$(head -c 160 "$DIR/chat.json")"
  say "$name warn_lines=$(since_marker "DEGRADE-$name" | grep -c 'WARN' || true)"
  since_marker "DEGRADE-$name" | grep 'WARN' | head -2
}
degrade AC-05d '{"cred-a":60}'
degrade AC-05e '{"cred-a":0,"cred-b":0}'
degrade AC-05f 'not-json-at-all'
degrade AC-05g '{"cred-a":-5,"cred-b":-9}'
degrade AC-05h '{"cred-a":5000000000000000000,"cred-b":5000000000000000000}'

# --- AC-07a sqlite migration ---
say "--- AC-07a ---"
say "schema_migrations037=$(sq "select version from schema_migrations where version='037'")"
say "table_info=$(python3 -c "import sqlite3,sys;c=sqlite3.connect(sys.argv[1]);print([r for r in c.execute('pragma table_info(credential_groups)') if r[1]=='member_shares_json'])" "$DB" 2>&1)"
say "null_rows=$(sq "select count(*) from credential_groups where member_shares_json is null")"

# --- AC-08a live PID ---
say "--- AC-08a live ---"
P1=$SRV_PID
say "PUT 40/60 live=$(api PUT /fe/api/credential-groups/pool-1 '{"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":40,"cred-b":60}}')"
say "PID_before=$P1 PID_now=$(ps -o pid= -p "$SRV_PID" | tr -d ' ') alive=$(kill -0 "$SRV_PID" 2>/dev/null && echo yes || echo no)"
say "chat_code=$(chat) body=$(head -c 120 "$DIR/chat.json")"

# --- shutdown ---
stop; kill -TERM "$STUB_PID" 2>/dev/null
say "CLEANUP done (server+stub stopped); HOME kept at $HOMEDIR ; server.log=$DIR/server.log"

{
  echo "# Live API matrix ($SUF) — HEAD \`$HEAD\`"
  echo
  echo "Ports: server $PORT · stub $STUB · HOME \`$HOMEDIR\` · log \`$DIR/server.log\`"
  echo
  echo '```'
  cat "$OUT"
  echo '```'
} > "$EV"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git -C "$WT" add -f "$EV" >/dev/null 2>&1 || true
  if git -C "$WT" diff --cached --quiet 2>/dev/null; then echo "nothing-to-commit"; break; fi
  if git -C "$WT" commit -m "test: cred-group shares: live API matrix ($SUF)" >/dev/null 2>&1; then echo "committed: live-$SUF"; git -C "$WT" rev-parse --short HEAD; break; fi
  sleep 5
done
tail -60 "$OUT"
exit 0
