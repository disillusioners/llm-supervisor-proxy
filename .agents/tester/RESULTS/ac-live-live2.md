# Live API matrix (live2) — HEAD `12916bec9ba73e9f6c1d335deabf212586c02e2d`

Ports: server 14541 · stub 19992 · HOME `/tmp/lpw-p3/api-live2-home` · log `/tmp/lpw-p3/api-live2/server.log`

```
HEAD=12916bec9ba73e9f6c1d335deabf212586c02e2d binary=171c05f676922f844ee5468463fab1fa6bd06291cb47e3ad5bf96dd33502bb26
BOOTED pid=3019044 port=14541
--- seed ---
cred-a: 201 {"id":"cred-a","provider":"opencode","api_key":"***","base_url":"http://127.0.0.1:19992/v1"}
cred-b: 201
cred-c: 201
pool-0: 201
ac-model: 201 {"id":"ac-model","name":"AC Model","enabled":true,"fallback_chain":null,"internal":true,"credentials
--- AC-01a ---
POST pool-1=201 body={"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40},"used_by":[]}
GET pool-1=200 body={"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40},"used_by":[]}
GET list=200 contains_pool1=1
--- AC-01b ---
PUT 40/60=200
GET=200 body={"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":40,"cred-b":60},"used_by":[]}
--- AC-06a/b ---
PUT omit-shares=200
GET after omit=200 body={"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":40,"cred-b":60},"used_by":[]}
PUT null=200
GET after null=200 body={"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":40,"cred-b":60},"used_by":[]}
--- AC-01c ---
PUT {}: 200
GET after clear=200 body={"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
DB member_shares_json=(None,)
--- AC-01d ---
PUT 60/40 again=200
GET after restart=200 body={"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40},"used_by":[]}
restart log errors=2
--- AC-05a live ---
PUT park cred-a=200
parked-WARN-lines=1
--- AC-05b ---
POST all-zero=400 body={"error":"credential group shares sum to zero — at least one member must have a share \u003e 0: credential group shares invalid"}
GET pool-z=404
--- AC-05c ---
missing=400 body={"error":"credential group member \"cred-b\" is missing a share (shares must cover exactly the current members): credential group shares invalid"}
unknown=400 body={"error":"credential group shares reference unknown member \"ghost\": credential group shares invalid"}
negative=400 body={"error":"credential group share for member \"cred-a\" must be \u003e= 0, got -1: credential group shares invalid"}
ceiling=400 body={"error":"credential group share for member \"cred-a\" must be \u003c= 1000000000, got 1000000001: credential group shares invalid"}
multi-violation=400 body={"error":"credential group share for member \"cred-a\" must be \u003e= 0, got -1: credential group shares invalid"}
--- AC-05d ---
sql=
AC-05d chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05d warn_lines=1
--- AC-05e ---
sql=
AC-05e chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05e warn_lines=1
--- AC-05f ---
sql=
AC-05f chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05f warn_lines=3
--- AC-05g ---
sql=
AC-05g chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05g warn_lines=1
--- AC-05h ---
sql=
AC-05h chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05h warn_lines=1
--- AC-07a ---
schema_migrations037=('037',)
table_info=[(6, 'member_shares_json', 'TEXT', 0, None, 0)]
null_rows=(0,)
--- AC-08a live ---
PUT 40/60 live=200
PID_before=3019424 PID_now=3019424 alive=yes
chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
CLEANUP done (server+stub stopped); HOME kept at /tmp/lpw-p3/api-live2-home ; server.log=/tmp/lpw-p3/api-live2/server.log
```
