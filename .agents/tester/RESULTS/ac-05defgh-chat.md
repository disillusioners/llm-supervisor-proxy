# AC-05d..h + AC-08a — model-serving arm WITH API token

Ports 14547/19996 · HOME `/tmp/lpw-p3/deg-home` · HEAD `0b2baeff28d9a7e844111fadd2b184011bc53dbb`

```
HEAD=0b2baeff28d9a7e844111fadd2b184011bc53dbb
BOOTED pid=3028180 port=14547
cred-a=201
cred-b=201
cred-c=201
pool-0=201
ac-model=201
token-resp={"id":"39e4fe38-d9c1-452a-a7c5-05030a9ef2d6","name":"p3","created_at":"2026-12-13T20:21:13Z","created_by":"api","allowed_models":null,"allowed_groups":null,"allowed_models_invalid":false,"allowed_groups_invalid":false,"token":"sk-a272953f620528df7409c4609a765366d94d87a802b8ca9749f72530033a34c5"}
token-empty=no
baseline chat (no shares)=200 body={"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_re
--- AC-05d ---
AC-05d chat_code=200 body={"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":
AC-05d warn_lines=3
--- AC-05e ---
AC-05e chat_code=200 body={"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":
AC-05e warn_lines=3
--- AC-05f ---
AC-05f chat_code=200 body={"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":
AC-05f warn_lines=3
--- AC-05g ---
AC-05g chat_code=200 body={"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":
AC-05g warn_lines=3
--- AC-05h ---
AC-05h chat_code=200 body={"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":
AC-05h warn_lines=3
--- AC-08a live (PID unchanged, token chat) ---
PUT shares=200
PID=3028406 alive=yes
chat after PUT=200 body={"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_re
CLEANUP done
```
