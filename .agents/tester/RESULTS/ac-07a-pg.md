# AC-07a — Migration 037 forward on PostgreSQL — RAN / PASS

Leg: Phase-3 gate leg LPG (AC-07a PG / AC-07c). 2026-12-13 UTC.
WT: feature/credential-group-weight @ 0b2baef (production code frozen; this leg adds test files only).
Plan: §9 AC-07a/AC-07c, §10 rollback basis.

## Verdict
**RAN — PASS.** 037 applies cleanly through the boot runner on a real PostgreSQL, on a store the
OLD binary (3a71ae3) created and populated via its own admin API; every pre-existing row reads
NULL; the NEW binary then writes and re-reads shares through the admin API on the same store.

## Auth discovery (presence only — no values)
- `psql -w -d postgres -tAc 'select current_user'` (unix socket, no -h) → `nea` — peer auth works.
- `psql -w -h 127.0.0.1 -U nea` fails (password required); `TEST_DATABASE_URL` UNSET; no ~/.pgpass.
- Fenced WT `.env` (POSTGRES_HOST/PORT/DB/USER/PASSWORD, mode 600, gitignored) exists but was NOT
  sourced — the whole leg ran on the socket peer path. No credential value was read or printed.
- env POSTGRES_* names in the process env: none.

## Environment
- PostgreSQL: local, unix socket `/var/run/postgresql`. Throwaway DBs only (prefix `tester_`).
  `ensemble_dev` and every pre-existing database were never connected to.
- OLD binary: `go build ./cmd` in `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-golden-3a71ae3`
  (3a71ae3, detached worktree) → `/tmp/lpw-p3/old-bin` (27,338,427 B).
- NEW binary: `go build ./cmd` in the WT → `/tmp/lpw-p3/new-bin` (27,381,092 B).
- Boot env (both): `HOME=/tmp/lpw-p3/pg-home` (quarantine) `PORT=14549` `APPLY_ENV_OVERRIDES=1`
  `DATABASE_URL=postgres://nea@/<db>?host=/var/run/postgresql&sslmode=disable` (no password).
- Toolchain: cached Go 1.26 (`GOTOOLCHAIN=local`, GOPROXY=off, GOSUMDB=off).

## Throwaway DB lifecycle (both DROPPED; `tester_credgrp_037_%` remaining = 0)
| DB | purpose | end state |
|---|---|---|
| `tester_credgrp_037_1797193254` | first run (API steps 400: members were not credential rows; legacy row via SQL fallback) | dropped |
| `tester_credgrp_037_1797193470` | corrected run — full leg below | dropped |

## Exact commands (corrected run)
```
createdb -w tester_credgrp_037_1797193470
# OLD @3a71ae3 boot → migrations 001–036
HOME=/tmp/lpw-p3/pg-home DATABASE_URL=postgres://nea@/tester_credgrp_037_1797193470?host=/var/run/postgresql&sslmode=disable \
  PORT=14549 APPLY_ENV_OVERRIDES=1 /tmp/lpw-p3/old-bin &
curl -s -X POST -H 'Content-Type: application/json' \
  -d '{"id":"cred-a","name":"Cred cred-a","provider":"openai","api_key":"<dummy>"}' http://127.0.0.1:14549/fe/api/credentials   # 201
curl -s -X POST -H 'Content-Type: application/json' -d '{"id":"cred-b", ...}' .../fe/api/credentials                                  # 201
curl -s -X POST -H 'Content-Type: application/json' \
  -d '{"id":"legacy-grp-037","name":"Legacy 037 group","provider":"openai","members":["cred-a","cred-b"]}' \
  http://127.0.0.1:14549/fe/api/credential-groups                                                                              # 201
kill <old>; # NEW @WT boot on the SAME DATABASE_URL → 037 applies
psql -w -d tester_credgrp_037_1797193470 -tAc "select count(*) from schema_migrations where version='037'"                      # 1
psql -w -d tester_credgrp_037_1797193470 -tAc "select column_name,data_type,is_nullable,column_default from information_schema.columns
  where table_name='credential_groups' and column_name='member_shares_json'"                                                   # text | YES | NULL
psql -w -d tester_credgrp_037_1797193470 -tAc "select member_shares_json is null from credential_groups where id='legacy-grp-037'" # t
curl -s -X PUT -H 'Content-Type: application/json' \
  -d '{"name":"Legacy 037 group","provider":"openai","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40}}' \
  http://127.0.0.1:14549/fe/api/credential-groups/legacy-grp-037                                                              # 200
curl -s -X PUT -H 'Content-Type: application/json' \
  -d '{"name":"Legacy 037 group (renamed)","provider":"openai","members":["cred-a","cred-b"]}' \
  http://127.0.0.1:14549/fe/api/credential-groups/legacy-grp-037                                                              # 200 (nil-preserving)
kill <new>
TEST_DATABASE_URL=<same DSN> HOME=/tmp/lpw-p3/pg-home timeout 300 \
  go test -tags pg_integration -run 'TestMigration037|TestStore_APIType_Postgres' -v -count=1 ./pkg/store/database/
grep -c '\.down' pkg/store/database/migrate.go                                                                                 # 0
dropdb -w tester_credgrp_037_1797193470
```

## Observations (corrected run)
- OLD (3a71ae3) boot: `schema_migrations` = 36 rows (top 036 | 035 | 034). `credential_groups`
  columns: `id,name,provider,members_json,created_at,updated_at` — NO `member_shares_json`.
- OLD admin API: POST credentials cred-a / cred-b → 201 each; POST credential group → 201, echo has no
  `member_shares` key (pre-037 DTO shape). On-disk row: `legacy-grp-037 | ["cred-a","cred-b"]`.
- NEW (WT) boot on the same store: `schema_migrations` 037 rows = **1**, total = **37**.
- `information_schema.columns`: `member_shares_json | text | is_nullable=YES | column_default=NULL`.
- Pre-existing row: `legacy-grp-037 member_shares_json IS NULL = true` (no backfill, no default).
- GET legacy-grp-037 → 200, no `member_shares` key (legacy shape preserved for old rows).
- PUT with `member_shares {cred-a:60, cred-b:40}` → 200; echo carries `member_shares`;
  stored = `{"cred-a":60,"cred-b":40}` (canonical, sorted keys).
- PUT WITHOUT `member_shares` (rename) → 200; stored shares unchanged `{"cred-a":60,"cred-b":40}`,
  name = "Legacy 037 group (renamed)" — nil-preserving semantics hold on PG (in-store preserve).
- `grep -c '\.down' pkg/store/database/migrate.go` = **0** — no down-runner; no down SQL executed.

## pg_integration run (corrected run, fresh DB)
```
=== RUN   TestStore_APIType_PostgresUpsertConflictPropagates
--- PASS: TestStore_APIType_PostgresUpsertConflictPropagates (0.07s)
=== RUN   TestMigration037_PGForward
--- PASS: TestMigration037_PGForward (0.08s)
PASS
ok  	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	0.185s
```
Same result on the first-run DB (0.06s / 0.05s). `go vet -tags pg_integration ./pkg/store/database/` → exit 0.

## First-run note (honest)
In the first run the API steps returned 400 `credential group member not found` (cred-a/cred-b were not
credential rows), so the legacy row was inserted by SQL on the OLD schema. The migration / column-shape /
NULL checks and the pg test passed, but the API shares write was NOT exercised there. The corrected run
created the credentials via the OLD admin API first and exercised the full API path.

## New test file (required evidence; committed)
`pkg/store/database/migration_037_pg_test.go` — `//go:build pg_integration`, DSN from
`TEST_DATABASE_URL`, skips cleanly when unset. Asserts on PG: 037 recorded exactly once after an
idempotent `RunMigrations` re-run; column `text` / `YES` / no default; a pre-037-shaped INSERT
(explicit column list) reads NULL; a shares round-trip stores the canonical bytes and parses back via
`credentialGroupMemberSharesFromRow`; a pre-037-shaped UPDATE (never names the column) preserves the
stored shares. Sentinel row `pg-037-sentinel` is pre-cleaned and torn down.
