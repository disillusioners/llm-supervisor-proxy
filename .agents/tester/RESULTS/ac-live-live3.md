# Live API matrix (live3) — HEAD `69b0dfec59b5f4f2e9363e3c16f3171091fa8a2d`

Ports: server 14543 · stub 19993 · HOME `/tmp/lpw-p3/api-live3-home` · log `/tmp/lpw-p3/api-live3/server.log`

```
HEAD=69b0dfec59b5f4f2e9363e3c16f3171091fa8a2d binary=171c05f676922f844ee5468463fab1fa6bd06291cb47e3ad5bf96dd33502bb26
BOOTED pid=3020831 port=14543
--- seed ---
cred-a: 400 {"error":"constraint failed: UNIQUE constraint failed: credentials.id (1555)"}
cred-b: 400
cred-c: 201
pool-0: 400
ac-model: 201 {"id":"ac-model","name":"AC Model","enabled":true,"fallback_chain":null,"internal":true,"credentials
--- AC-01a ---
POST pool-1=201 body={"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
GET pool-1=200 body={"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
GET list=200 contains_pool1=1
--- AC-01b ---
PUT 40/60=200
GET=200 body={"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
--- AC-06a/b ---
PUT omit-shares=200
GET after omit=200 body={"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
PUT null=200
GET after null=200 body={"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
--- AC-01c ---
PUT {}: 200
GET after clear=200 body={"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
DB member_shares_json=None
--- AC-01d ---
PUT 60/40 again=200
GET after restart=200 body={"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
restart log errors=2
--- AC-05a live ---
PUT park cred-a=200
parked-WARN-lines=0
--- AC-05b ---
POST all-zero=201 body={"id":"pool-z","name":"Z","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
GET pool-z=200
--- AC-05c ---
missing=201 body={"id":"pool-c1","name":"C1","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
unknown=201 body={"id":"pool-c2","name":"C2","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
negative=201 body={"id":"pool-c3","name":"C3","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
ceiling=201 body={"id":"pool-c4","name":"C4","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
multi-violation=201 body={"id":"pool-c5","name":"C5","provider":"opencode","members":["cred-a","cred-b"],"used_by":[]}
--- AC-05d ---
sql=
AC-05d chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05d warn_lines=0
--- AC-05e ---
sql=
AC-05e chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05e warn_lines=0
--- AC-05f ---
sql=
AC-05f chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05f warn_lines=0
--- AC-05g ---
sql=
AC-05g chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05g warn_lines=0
--- AC-05h ---
sql=
AC-05h chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
AC-05h warn_lines=0
--- AC-07a ---
schema_migrations037=('037',)
table_info=[(6, 'member_shares_json', 'TEXT', 0, None, 0)]
null_rows=(0,)
--- AC-08a live ---
PUT 40/60 live=200
PID_before=3021171 PID_now= alive=no
chat_code=401 body={"error":{"type":"authentication_error","message":"Invalid or expired API key"}}
CLEANUP done (server+stub stopped); HOME kept at /tmp/lpw-p3/api-live3-home ; server.log=/tmp/lpw-p3/api-live3/server.log
```
