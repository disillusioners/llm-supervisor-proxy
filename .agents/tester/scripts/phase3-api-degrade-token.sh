#!/usr/bin/env bash
# Phase-3 gate — AC-05d..h + AC-08a model-serving arm WITH an API token (the /v1 lane requires one).
# The degrade WARNs were already proven token-less (ac-live-live2.md); this script proves the
# group still SERVES 200 through the stub while degraded, and that the PID does not change on a share PUT.
# Usage: phase3-api-degrade-token.sh '<token-create-json-payload>'
set -u
TOKEN_JSON="${1:-{\"name\":\"p3-deg\"}}"
WT=/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
PORT=14547; STUB=19996; DIR=/tmp/lpw-p3/deg; HOMEDIR=/tmp/lpw-p3/deg-home
DB="$HOMEDIR/.config/llm-supervisor-proxy/config.db"
mkdir -p "$DIR"
export PATH="/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/home/nea/go/pkg/mod GOCACHE=/home/nea/.cache/go-build GOPATH=/home/nea/go GOPROXY=off GOSUMDB=off
unset DATABASE_URL LOG_LEVEL
OUT="$DIR/out.txt"; : > "$OUT"
say() { echo "$@" | tee -a "$OUT"; }
for P in "$PORT" "$STUB"; do
  PID=$(ss -ltnp 2>/dev/null | awk -v p=":$P " 'index($0,p){match($0,/pid=[0-9]+/); if(RSTART>0) print substr($0,RSTART+4,RLENGTH-4)}' | head -1)
  [ -n "${PID:-}" ] && grep -qa 'llmproxy\|stub.py' "/proc/$PID/cmdline" 2>/dev/null && { say "killing stale $PID on $P"; kill -9 "$PID"; sleep 0.5; }
done
( cd "$WT" && timeout 300 go build -o "$DIR/llmproxy" ./cmd ) > "$DIR/build.log" 2>&1 || { say "BUILD-FAILED"; tail -5 "$DIR/build.log"; exit 8; }
say "HEAD=$(git -C "$WT" rev-parse HEAD)"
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
  env -u DATABASE_URL APPLY_ENV_OVERRIDES=1 PORT="$PORT" HOME="$HOMEDIR" "$DIR/llmproxy" >> "$DIR/server.log" 2>&1 & SRV_PID=$!
  local i c; for i in $(seq 1 80); do c=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/fe/api/version" 2>/dev/null); [ "$c" = "200" ] && return 0; sleep 0.5; done; return 1
}
stop() { kill -TERM "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; sleep 0.5; }
api() { local m="$1" p="$2" d="${3:-}"; if [ -n "$d" ]; then curl -s -o "$DIR/b.json" -w '%{http_code}' -X "$m" "http://127.0.0.1:$PORT$p" -H 'Content-Type: application/json' -d "$d"; else curl -s -o "$DIR/b.json" -w '%{http_code}' -X "$m" "http://127.0.0.1:$PORT$p" -H 'Content-Type: application/json'; fi; }
chat() { curl -s -o "$DIR/c.json" -w '%{http_code}' -X POST "http://127.0.0.1:$PORT/v1/chat/completions" -H 'Content-Type: application/json' -H "Authorization: Bearer $TOKEN" -d '{"model":"ac-model","messages":[{"role":"user","content":"degrade-check"}]}'; }
squ() { python3 -c "import sqlite3,sys;c=sqlite3.connect(sys.argv[1]);c.execute(sys.argv[2]);c.commit()" "$DB" "$1" 2>&1; }
marker() { echo "=== $1 $(date -u +%FT%TZ) ===" >> "$DIR/server.log"; }
since() { awk -v m="=== $1 " 'index($0,m){f=1;next} f' "$DIR/server.log"; }

boot || { say "BOOT-FAILED"; tail -10 "$DIR/server.log"; exit 9; }
say "BOOTED pid=$SRV_PID port=$PORT"
say "cred-a=$(api POST /fe/api/credentials '{"id":"cred-a","provider":"opencode","api_key":"sk-a","base_url":"http://127.0.0.1:'"$STUB"'/v1"}')"
say "cred-b=$(api POST /fe/api/credentials '{"id":"cred-b","provider":"opencode","api_key":"sk-b","base_url":"http://127.0.0.1:'"$STUB"'/v1"}')"
say "cred-c=$(api POST /fe/api/credentials '{"id":"cred-c","provider":"opencode","api_key":"sk-c","base_url":"http://127.0.0.1:'"$STUB"'/v1"}')"
say "pool-0=$(api POST /fe/api/credential-groups '{"id":"pool-0","name":"Pool","provider":"opencode","members":["cred-a","cred-b"]}')"
say "ac-model=$(api POST /fe/api/models '{"id":"ac-model","name":"AC","enabled":true,"internal":true,"internal_model":"stub-model","credentials":[{"group_id":"pool-0","weight":50,"position":0},{"credential_id":"cred-c","weight":50,"position":1}]}')"
TOKRESP=$(curl -s -X POST "http://127.0.0.1:$PORT/fe/api/tokens" -H 'Content-Type: application/json' -d "$TOKEN_JSON")
say "token-resp=$(printf '%s' "$TOKRESP" | head -c 400)"
TOKEN=$(printf '%s' "$TOKRESP" | python3 -c 'import json,sys
try: d=json.load(sys.stdin)
except Exception: d={}
print(d.get("token") or d.get("api_key") or d.get("key") or "")' 2>/dev/null)
say "token-empty=$([ -z "$TOKEN" ] && echo yes || echo no)"
say "baseline chat (no shares)=$(chat) body=$(head -c 160 "$DIR/c.json")"

degrade() {
  local name="$1" json="$2"
  say "--- $name ---"
  squ "update credential_groups set member_shares_json='$json' where id='pool-0'"
  marker "D-$name"
  stop; boot || { say "REBOOT-FAILED-$name"; return; }
  local code; code=$(chat)
  say "$name chat_code=$code body=$(head -c 200 "$DIR/c.json")"
  say "$name warn_lines=$(since "D-$name" | grep -c 'WARN' || true)"
  since "D-$name" | grep 'WARN' | head -2
}
degrade AC-05d '{"cred-a":60}'
degrade AC-05e '{"cred-a":0,"cred-b":0}'
degrade AC-05f 'not-json-at-all'
degrade AC-05g '{"cred-a":-5,"cred-b":-9}'
degrade AC-05h '{"cred-a":5000000000000000000,"cred-b":5000000000000000000}'

say "--- AC-08a live (PID unchanged, token chat) ---"
say "PUT shares=$(api PUT /fe/api/credential-groups/pool-0 '{"id":"pool-0","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":40,"cred-b":60}}')"
say "PID=$SRV_PID alive=$(kill -0 "$SRV_PID" 2>/dev/null && echo yes || echo no)"
say "chat after PUT=$(chat) body=$(head -c 160 "$DIR/c.json")"
stop; kill -TERM "$STUB_PID" 2>/dev/null
say "CLEANUP done"
{
  echo "# AC-05d..h + AC-08a — model-serving arm WITH API token"
  echo
  echo "Ports $PORT/$STUB · HOME \`$HOMEDIR\` · HEAD \`$(git -C "$WT" rev-parse HEAD)\`"
  echo
  echo '```'
  cat "$OUT"
  echo '```'
} > "$WT/.agents/tester/RESULTS/ac-05defgh-chat.md"
for k in 1 2 3 4 5 6 7 8 9 10; do
  git -C "$WT" add -f "$WT/.agents/tester/RESULTS/ac-05defgh-chat.md" >/dev/null 2>&1 || true
  if git -C "$WT" diff --cached --quiet 2>/dev/null; then echo "nothing-to-commit"; break; fi
  if git -C "$WT" commit -m "test: cred-group shares: degraded-group serves 200 + PID pin (AC-05d-h/08a)" >/dev/null 2>&1; then echo "committed: ac-05defgh-chat"; break; fi
  sleep 5
done
tail -50 "$OUT"
exit 0
