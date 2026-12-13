# AC-07c — Rollback basis (plan §10): IMAGE-ONLY, no schema reversal — SUPPORTED

Leg: Phase-3 gate leg LPG, 2026-12-13 UTC. Three independent legs agree.

## (1) PG forward run (AC-07a) — RAN / PASS, see `ac-07a-pg.md`
037 PG up = `ALTER TABLE credential_groups ADD COLUMN IF NOT EXISTS member_shares_json TEXT;`
(nullable TEXT, no default, no backfill; idempotent DDL separate from the schema_migrations record).
Recorded as 037 (total 37) on a store the OLD binary created; pre-existing rows read NULL; the NEW
binary wrote/re-read shares on the same store. Down-runner count in `migrate.go` = 0; the `.down.sql`
is a manual, documentation-only artifact and was NOT executed.

## (2) Static fact — no pre-037 SELECT/UPDATE names member_shares_json
- `git show 3a71ae3:pkg/store/database/credential_group.go | grep -c member_shares` → **0**
- `git show origin/master:pkg/store/database/credential_group.go | grep -c member_shares` → **0**
- Explicit column lists at 3a71ae3 (`pkg/store/database/credential_group.go`):
  - `:115` `SELECT id, name, provider, members_json, created_at, updated_at FROM credential_groups ORDER BY id`
  - `:148` / `:150` `SELECT id, name, provider, members_json, created_at, updated_at FROM credential_groups WHERE id = ?` (`$1` on PG)
  - `:262` / `:264` `INSERT INTO credential_groups (id, name, provider, members_json, created_at, updated_at) VALUES (...)`
  - `:307` / `:309` `UPDATE credential_groups SET name = ?, provider = ?, members_json = ?, updated_at = ... WHERE id = ?`
- Consequence: a pre-037 image reads and writes the row without touching the column, so stored shares
  survive an image rollback intact and a forward re-upgrade re-reads them. Proven live on PG by the pg
  test step (e) (legacy-shaped UPDATE leaves shares intact) and by the NEW binary's nil-preserving PUT.

## (3) SQLite post-upgrade schema check (from `.agents/tester/RESULTS/ac-live-live2.md`)
- `:67` `schema_migrations037=('037',)`
- `:68` `table_info=[(6, 'member_shares_json', 'TEXT', 0, None, 0)]` — nullable, no default
- `:32` `GET after restart=200 ... "member_shares":{"cred-a":60,"cred-b":40}` — shares survive a restart

## Rollback procedure (§10)
Restore the pre-037 image ONLY. Never run `DROP COLUMN` / the `.down.sql` as a rollback step. If an
operator ever ran the `.down` manually and wants to re-upgrade, run
`DELETE FROM schema_migrations WHERE version='037'` BEFORE re-applying the up (otherwise the runner
treats 037 as applied and skips the re-add; every credential-group read then fails on
"no such column: member_shares_json").

## AC-07b (SQLite mixed-version verdict) — verbatim from `.agents/tester/RESULTS/ac-07b.txt`
```
```text
# AC-07b mixed-version rollback proof

old worktree `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-golden-3a71ae3` (HEAD 3a71ae3fae46ccbefc77fc2a59968c116b6e1daf) · new HEAD `6066ddfc78ef0f46586a8dffb4f76637886068f4` · ports 14545/19995 · HOME `/tmp/lpw-p3/mix2-home`

```
old-worktree HEAD=3a71ae3fae46ccbefc77fc2a59968c116b6e1daf
new HEAD=6066ddfc78ef0f46586a8dffb4f76637886068f4 old=43212827c8f091857c26679bf4dac015accb331170e53839c3835c7dd3779398 new=171c05f676922f844ee5468463fab1fa6bd06291cb47e3ad5bf96dd33502bb26
NEW booted pid=3028702
seed cred-a=201
seed cred-b=201
seed pool-0=201
seed mix-model=201
token-create-resp={"id":"bbc625f5-fa8c-4a5d-9cb8-4789de7892bf","name":"p3","created_at":"2026-12-13T20:21:28Z","created_by":"api","allowed_models":null,"allowed_groups":null,"allowed_models_invalid":false,"allowed_groups_invalid":false,"token":"sk-f63ad531a4099f6bc871d347dce71ca330b01ef3647339bdfe22dc7249f40c42"}
token-empty=no
GET pool-0 (new)=200 {"id":"pool-0","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40},"used_by":["mix-model"]}
DB before old PUT=('{"cred-a":60,"cred-b":40}',)
NEW chat=200 {"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_re
OLD booted pid=3028770 (version=200 {"version":"dev"})
OLD GET pool-0=200 body={"id":"pool-0","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"used_by":["mix-model"]}
OLD PUT rename=200
OLD GET after rename=200 body={"id":"pool-0","name":"PoolRenamed","provider":"opencode","members":["cred-a","cred-b"],"used_by":["mix-model"]}
DB after old PUT=('{"cred-a":60,"cred-b":40}',) unchanged=YES
OLD chat=200 body={"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":
NEW rebooted: GET pool-0=200 body={"id":"pool-0","name":"PoolRenamed","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40},"used_by":["mix-model"]}
NEW after reboot: 037=('037',)
--- static no-column proof ---
golden(3a71ae3) member_shares hits=0
origin/master sha=e7ec4cec5de7b20e1867f2cdcfa8fd5f155b2ce1
origin/master member_shares hits=0
SELECT literals (old):
115:	query := `SELECT id, name, provider, members_json, created_at, updated_at FROM credential_groups ORDER BY id`
148:	query := `SELECT id, name, provider, members_json, created_at, updated_at FROM credential_groups WHERE id = ?`
150:		query = `SELECT id, name, provider, members_json, created_at, updated_at FROM credential_groups WHERE id = $1`
1027:		query := fmt.Sprintf(`SELECT id, provider FROM credentials WHERE id IN (%s)`, m.qb.Placeholders(len(chunk)))
1103:	query := `SELECT provider FROM credentials WHERE id = ?`
1105:		query = `SELECT provider FROM credentials WHERE id = $1`
down-runner refs in migrate.go=0
CLEANUP done
```
```
