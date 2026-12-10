# Research — Backend Binding Lifecycle for `/v1/responses` Upstream Adapter + `api_type` Flag

_Commission wi-ac82df5d · worktree `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-responses-api-adapter` (branch `feature/responses-api-adapter`, base `latest@298d1c7`) · READ-ONLY research, 2026-12-09._
_All file:line citations verified by direct reads of the WORKTREE files (main checkout was not used — it is stale at master 5ce0ead per POK `main-checkout-stale-tree-trap`)._

---

## 0. TL;DR for the planner

- The "Secondary Upstream Model" binding is **ONE string column** on the `models` table: `secondary_upstream_model` (migration 021). It stores an upstream **model NAME only** — there is **no** per-secondary credential, base URL, weight/priority, or enabled column. At request time the executor **inherits the primary credential pool / base URL** and swaps only the model name (`pkg/proxy/race_executor.go:539-545`).
- An `api_type` flag therefore lands on the `models` row next to `secondary_upstream_model` (nullable TEXT, absent ⇒ `chat_completions`). The established add-a-flag pattern is `secondary_upstream_model` itself (021) and the nullable-TEXT pattern of 031 (`members_json`/`shadow_model_id`), plus the now-retired `exclude_from_ultimate_switching` (027) as the inert-column precedent.
- Per-attempt wire-protocol seam: `race_executor.go:606-617` — after `resolved` (provider/apiKey/baseURL) and `internalModel` (possibly secondary-overridden) are final, `newProviderClient(provider, apiKey, baseURL)` is called at `:614`. The `/chat/completions` suffix is composed **inside** the provider (`pkg/providers/openai.go:126`, `:221`), never by the caller.
- Admin API decode is plain `json.NewDecoder` with **no** `DisallowUnknownFields` — an `api_type` field absent from the `Model` DTO would be **silently dropped** on POST/PUT (`pkg/ui/server.go:1071-1077`, `:1615-1621`).
- Latest migration is **035** in both dialects; the next migration is **036**, and the registry append in `migrate.go` is mandatory (the documented "Amendment-1 trap", 7 occurrences).

---

## 1. SECONDARY BINDING SCHEMA

**Table: `models`. The secondary binding is a single TEXT column, not a structured row.**

- `pkg/store/database/migrations/sqlite/021_add_secondary_upstream_model.up.sql:1` — `ALTER TABLE models ADD COLUMN secondary_upstream_model TEXT NOT NULL DEFAULT '';`
- `pkg/store/database/migrations/postgres/021_add_secondary_upstream_model.up.sql:1` — identical statement for Postgres.
- Registered: `pkg/store/database/migrate.go:45` — `{"021", "021_add_secondary_upstream_model.up"}`.
- Go field: `pkg/models/config.go:388-389` — `SecondaryUpstreamModel string \`json:"secondary_upstream_model,omitempty"\`` with comment "Secondary upstream model for retry logic (only valid for internal=true)".

**Semantics of what exists vs what the commission's "binding (model, credential, base URL, priority/weight, enabled)" implies:**

| Attribute | Where it lives for the SECONDARY binding |
|---|---|
| model | `models.secondary_upstream_model` (the upstream model name string) |
| credential | **NONE** — inherited from the model's PRIMARY credential pool at execution time (`pkg/proxy/race_executor.go:536-545`: "The secondary path inherits the primary credential (do NOT call the engine a second time per the contract)"; `:543` calls the same `ResolveInternalConfigWithAffinity(req.modelID, ...)` used for primary) |
| base URL | **NONE** — inherited from the same primary resolution (`race_executor.go:606-608`) |
| priority/weight | **NONE** — the secondary fires exactly once, as the `modelTypeSecond` idle-timeout hedge (`pkg/proxy/race_coordinator.go:445-459`, comment `:449-451` "The secondary upstream re-drives models[0] on the model's secondary credential/model (credential-level hedge)") |
| enabled | **NONE** — empty string = not configured = feature off (`pkg/models/config.go:1129-1134` validates only when non-empty) |

**The PRIMARY binding columns on the same row (for contrast):**
- `credentials_json TEXT NOT NULL DEFAULT '[]'` — ordered, weighted JSON array of `{credential_id, weight, position}` (`pkg/store/database/migrations/sqlite/028_add_model_credentials.up.sql:21`, backfill `:39-43`; Go struct `CredentialRef` at `pkg/models/config.go:334-339` with `CredentialID`, `GroupID`, `Weight`, `Position`; "Position … define[s] the 'primary' credential (Credentials[0])" `config.go:331-333`).
- `credential_id` — retained DERIVED SHADOW column (028 amendment, `028_add_model_credentials.up.sql:4-10`, `:21`, `:39-45`); every write to `credentials_json` must also write `credential_id` (query builder enforces this: `pkg/store/database/querybuilder.go:83-91`, `:129-133`).
- `internal_base_url` — base-URL override for the primary binding (`pkg/models/config.go:359`); precedence applied in `pkg/store/database/store.go:2675-2691` (`resolveWithCredential` → `models.ResolveCredentialFor`, "the SINGLE source of truth").
- `internal_model` — the primary upstream model name (`pkg/models/config.go:360`).

**Validation gates that already exist on the secondary field** (an `api_type` flag will mirror these):
- requires `internal=true`: `pkg/models/config.go:1129-1134`; store-layer mirror `pkg/store/database/store.go:2089-2094`; admin POST `pkg/ui/server.go:1259-1267`; admin PUT `pkg/ui/server.go:1817-1825` (the `updatedModel` twin).
- rejected on `kind=image-gen`: `pkg/models/config.go:260-261`; `kind=decision` D6: `config.go:309-310`; `kind=group` G6: `pkg/models/group.go:78-79`; admin POST group gate `pkg/ui/server.go:1131-1134`.

---

## 2. MIGRATIONS

**Layout & latest number**
- Dirs: `pkg/store/database/migrations/sqlite/` and `pkg/store/database/migrations/postgres/` — file lists are identical (verified by directory listing).
- Latest in BOTH dialects: **035** — `035_model_error_hourly_usage.up.sql` (+ `.down.sql`) in both dirs; registered `pkg/store/database/migrate.go:108`.
- Naming convention: `NNN_<snake_case_description>.up.sql`; `.down.sql` exists from **022 onward** (001–021 ship up-only — directory listing confirms 021 has no down file).
- Embedding: `pkg/store/database/migrate.go:11-15` — `//go:embed migrations/sqlite/*.sql` / `//go:embed migrations/postgres/*.sql`.
- Runner: `RunMigrations` `migrate.go:112+` tracks applied versions in `schema_migrations` (`migrate.go:113-116`).

**Registration pattern (CRITICAL — the Amendment-1 trap)**
- `migrations` is an ordered slice `[]migration{...}` at `migrate.go:24-109` — **NOT a directory scanner**. Seven consecutive comments document the trap ("without this append the 0NN SQL files are silently inert"): `migrate.go:53-57` (029), `:59-62` (030), `:64-68` (031), `:70-76` (032), `:78-82` (033), `:83-89` (034), `:96-102` (035).
- Order notes live in the comments (`migrate.go:91-94`: 034 must run after 030/031 because the repartition filters on `models.kind='group'`; `:104-107`: 035 is independent, runs last).
- A new migration = append `{"036", "036_add_....up"}` AND create the SQL pair in BOTH dialect dirs.

**Exact ADDITIVE NULLABLE column precedent — migration 031**
- SQLite up `pkg/store/database/migrations/sqlite/031_add_group_fields.up.sql:6-15,39-40`:
  - "Two purely additive nullable TEXT columns on `models` … NULL/'' for every legacy row … no backfill statement is needed. The load mappings normalize NULL → nil Members via `coalesce(members_json, '[]')`."
  - `:39-40` — `ALTER TABLE models ADD COLUMN members_json TEXT;` / `ALTER TABLE models ADD COLUMN shadow_model_id TEXT;` (no DEFAULT).
- Postgres up `pkg/store/database/migrations/postgres/031_add_group_fields.up.sql:6-11` — "identical aside from the dialect: two nullable TEXT columns, no DEFAULT, no backfill — NULL … normalizes … via coalesce".
- SQLite down `pkg/store/database/migrations/sqlite/031_add_group_fields.down.sql:16-17` — plain `ALTER TABLE models DROP COLUMN …;` explicitly NOT `DROP COLUMN IF EXISTS` ("SQLite's grammar has no IF EXISTS", `:3-4`).
- Down is a MANUAL artifact, not auto-run by `runMigration()`; operators must `DELETE FROM schema_migrations WHERE version='031'` between down/up (`031_add_group_fields.down.sql:6-10`).
- Rollback drops columns but "the ModelConfig fields in Go are untouched" (`:12-14`).
- Read-side normalization pairs with the columns: every model SELECT wraps them in `coalesce(kind, '')`, `coalesce(members_json, '[]')`, `coalesce(shadow_model_id, '')` (`pkg/store/database/querybuilder.go:201`, `:211`, `:225`, `:235`, `:249`, `:259`, `:272`, `:282`).
- Alternate house style — `NOT NULL DEFAULT ''` (021/027): `021_add_secondary_upstream_model.up.sql:1`; 027 uses dialect-typed booleans (`sqlite/027_add_exclude_from_ultimate_switching.up.sql:9` `INTEGER NOT NULL DEFAULT 0` vs `postgres/027_...up.sql:9` `BOOLEAN NOT NULL DEFAULT false`).
- No Go-side migration registration exists beyond the slice entry (no per-migration Go code; Go-side data backfills are done inside the SQL, e.g. 028's UPDATE `028_add_model_credentials.up.sql:39-43`).

---

## 3. STORE CRUD — every touchpoint a nullable string column flows through

All in `pkg/store/database/store.go` unless noted. The models table SELECT list is 21 columns; a new column makes it 22.

**Row struct** — `dbModelRow` `store.go:522-556`: fields for every column (`SecondaryUpstreamModel string` at `:543-544`; `Kind` at `:545-548` with the "NULL, normalized to '' by coalesce" comment; `MembersJSON`/`ShadowModelID` `:549-555`). Dialect-flexible bool fields typed `interface{}` (`:526`, `:533`, `:538`) with converters `isEnabled`/`isInternal`/`isPeakHourEnabled` `:568-602`.

**Scan & mapping**
- `scanModelsContext` `store.go:997-1072` — `rows.Scan(...)` list `:1007-1029` (SecondaryUpstreamModel target `:1025`); mapping into `models.ModelConfig` `:1034-1052` (`:1048`).
- `dbModelRowToConfig` `store.go:1371-1405` — shared by strict single-row reads; mapping `:1388`.
- `getModelStrict` `store.go:1411-1446` — `QueryRowContext(...).Scan(...)` `:1416-1438` (`:1434`); `ErrModelNotFound` discrimination `:1439-1445`.
- `GetTruncateParams` `store.go:1490-1500+` — scans the FULL `qb.GetModelByID()` row into a `dbModelRow` (`:1495-1499`), so its scan list must grow with a new column (the prior plan's "not a dummy scan, but its scan list is updated" note still holds; `GetFallbackChain` likewise).
- Retired-column posture precedent: `store.go:604-608` — a retired column "stays in the DB, inert (NOT NULL DEFAULT, migration 027 untouched); it is no longer SELECTed, INSERTed, or mapped."

**Reads**: `GetModel` (claims-first client-facing) `store.go:1084-1086`; `GetModelNative` (row-identity, execution reads) `:1106`; `getModelRowByID` `:1114` (query `:1120`, scan `:1129`, mapping `:1204`); `GetModelByName` `:1195` (query `:1204`, scan `:1213`); `GetModels` `:1279-1283` (qb.GetAllModels); `GetEnabledModels` `:1291-1295`; strict twins `GetModelStrict` `:1454-1456`, `GetModelByNameStrict` `:1460-1462` (via `modelSelectQuery`), `GetModelsStrict` `:1468-1476`, `GetEnabledModelsStrict` `:1480-1488`.

**Writes**
- `AddModel` `store.go:1605-1702`: `Internal=true` write-stamp BEFORE validate (ordering mandate, approver NB7) `:1613-1620`; `validateBeforeWrite` `:1625`; duplicate-check dummy scan `:1632-1639` — **21 `&dummy` args** (`:1636`); INSERT exec `:1656-1678` with `model.SecondaryUpstreamModel` bound at `:1674` (arg order matches `qb.InsertModel()` exactly); post-write engine invalidation `:1683-1689` (`engine.OnModelChanged` `:1688`, `publishCredentialsChanged` `:1689`), claim-index rebuild `:1699`, group-engine notify `:1700`.
- `UpdateModel` `store.go:1746-1844`: write-stamp `:1757-1760`; kind-immutability guard `:1768`; `validateBeforeWrite` `:1773`; exists-check dummy scan `:1780-1787` — **21 args** (`:1784`); UPDATE exec `:1803-1825` with `model.SecondaryUpstreamModel` at `:1820`; post-write invalidation `:1830-1842`.
- `RemoveModel` `store.go:1854-1882+`: exists dummy scan **21 args** `:1862`; Am27 group-member scan blocks delete `:1867-1882`.
- Group-engine feed `notifyGroupEngineLocked` `store.go:1704-1718`; `GroupMemberRefs` `:1720-1729`.

**Query builder** — `pkg/store/database/querybuilder.go`
- `InsertModel()` `:92-126`: PG `:94-119` (20 columns/values, `secondary_upstream_model` in column list `:97` and `EXCLUDED` upsert `:115`); SQLite `:121-125` (INSERT OR REPLACE, `:124`).
- `UpdateModel()` `:134-181`: PG `secondary_upstream_model = $16` `:152`; SQLite `= ?` `:175`.
- `DeleteModel()` `:183-189`. Selects: `GetModelByID` `:192-213` (`coalesce(secondary_upstream_model, '')` at PG `:200` / SQLite `:210`), `GetModelByName` `:216-237` (`:224`/`:234`), `GetAllModels` `:240-261` (`:248`/`:258`), `GetEnabledModels` `:264-285` (`:272`/`:282`).
- Dialect helpers: placeholder `:20-25`, `Now()` `:37-42`, `BooleanLiteral` `:45-53`.

**Validation on the write path** — `validateModelAgainstCredentials` secondary gate `store.go:2089-2094`; provider-match invariant `:2041-2058`; `internal_model` required `:2060-2062`; group-aware refs R-1..R-7 `:2064-2076`; peak-hour `:2096-2132`.

**Config persistence context** — `cmd/main.go` uses the DB-backed ConfigManager; migration `017_config_json` moved config into the DB `configs` table; config.json is never written (POK `llmproxy-config-db-backed`). The JSON-file backend (`pkg/models/config.go`) auto-carries new fields via the `json` tag.

**Cache decorator (no schema work, but know it)** — `pkg/modelscache/models.go`: `CachedModelsConfig` wraps the store with boot priming + 60s reconciler (`.agents/shared/context.md:9`); read methods `GetModel` `:496`, `GetModelByName` `:549`, `GetModels` `:576`, `GetEnabledModels` `:585`, `ResolveInternalConfigWithAffinity` `:929`, `GetModelNative` `:1526`; write-through mutators `AddModel` `:1062`, `UpdateModel` `:1096`. Because the cache stores whole `ModelConfig` values, a new struct field flows through untouched; strict fills treat ANY error as "snapshot unusable" (`context.md` + `store.go:1464-1467`).

---

## 4. MODELS MANAGER — `pkg/models`

**`ModelConfig` struct** — `pkg/models/config.go:350-405+`:
- `Internal` `:358`, `InternalBaseURL` `:359`, `InternalModel` `:360`, `Credentials []CredentialRef` `:369`, `ReleaseStreamChunkDeadline` `:379` (documented DORMANT `:375-378`), `PeakHour*` `:382-386`, `SecondaryUpstreamModel` `:389`, `Kind` `:403`, `Members`/`ShadowModelID` following.
- `CredentialRef` `:334-339` with `IsGroupRef()` `:345-347` (exactly one of direct/group ref).

**Kinds** — `KindChat = "chat"` `:95`, `KindImageGen = "image-gen"` `:103`, `KindDecision = "decision"` `:114`, `KindGroup = "group"` `:135`. Kind doc `:391-402`: "`chat` (default; also implied by an empty value)"; unknown values rejected via `ValidateKindRules`; "Client `fallback_chain`, `secondary_upstream_model`, `peak_hour_*`, and `release_stream_chunk_deadline` are rejected on image-gen rows".

**Where an `api_type` enum would be validated/normalized**
- The precedent pattern for an absent-value enum is `Kind`: empty ⇒ `chat` default, unknown ⇒ reject. `ValidateKindRules(m *ModelConfig, internalProvider string)` at `config.go:217` is the shared kind-rule validator "called from BOTH ModelsConfig.Validate AND ModelsManager.validateModelAgainstCredentials" (`:396-398`).
- `Validate()` flow: per-model credentials existence + max refs `:1093-1095`, provider-match invariant `:1097-1118`, `internal_model` required `:1120-1122`, secondary gate `:1129-1134`, peak-hour block `:1136-1174`, `ValidateKindRules` call `:1186-1188`; credential loop `:1191-1198`.
- Kind-specific rejections of the secondary field: image-gen `:260-261`, decision `:309-310`, group `pkg/models/group.go:78-79`.
- Store-side mirror: `pkg/store/database/store.go:2089-2094` (+ `validateBeforeWrite` invoked at `:1625`/`:1773`).
- Tests to mirror: `pkg/models/config_secondary_test.go` (internal gate `:14-60`, empty-ok `:65-89`, peak-hour coexistence `:138-`, fallback coexistence `:171-`), `config_imggen_test.go:142-150`, `group_rules_test.go:67-69`, store matrix `pkg/store/database/database_test.go:1860-2140`, `models_manager_kind_test.go:137-141`, `:628-630`.

**validProviders** — `pkg/models/credential.go:14-15` `validProviders` map; `IsValidProvider` `:64`; `ValidProviderNames()` sorted snapshot `:68-77` (tests pin `lightllm`/`openrouter` membership: `credential_test.go:73-106`). `CredentialConfig` `:85-89` (`ID`, `Provider`, `APIKey` with `${ENV_VAR}` expansion, `BaseURL`).

**Absent/null → default on read (precedent)**
- `Kind`: empty ⇒ chat (`config.go:391-394`; DB `coalesce(kind, '')` `querybuilder.go:201/211`; `dbModelRow` comment `store.go:545-548`).
- `parseCredentialsJSON` `store.go:620-633`: unparseable/empty ⇒ empty slice, NO error ("house precedent" comment `:610-614`).
- `marshalCredentialsJSON` `store.go:635-643`: nil/empty ⇒ `'[]'`, marshal failure falls back to `'[]'` (protects AddModel).
- Deep-copy must carry the field: `pkg/models/copy.go:73-140` — `Copy()` copies `SecondaryUpstreamModel` at `:140`; the doc comment `:73` enumerates the field families that must round-trip.

---

## 5. ADMIN API — `pkg/ui/server.go`

**Wire DTO** — `type Model struct` `server.go:47-79`: `Kind` `:58`, `Internal` `:60`, `Credentials` `:61`, `InternalBaseURL` `:62`, `InternalModel` `:63`, `PeakHour*` `:67-71`, `SecondaryUpstreamModel` `:73`, `Members`/`ShadowModelID` `:77-78`. The struct doc `:40-46` documents the credentials deprecation-window behavior — **"POST/PUT payload is silently DROPPED by the decoder as an unknown field"** during the window — i.e., the decode contract tolerates unknown fields silently.

**Decoding — unknown fields NOT rejected**: POST `server.go:1067-1077` — `r.Body = http.MaxBytesReader(w, r.Body, 64*1024)` `:1069`, then `json.NewDecoder(r.Body).Decode(&newModel)` `:1072`; PUT identical `:1611-1621`. No `Decoder.DisallowUnknownFields()` anywhere in the file (grep verified). **An `api_type` value sent by the FE is lost unless the DTO gains the field first.**

**Endpoints** (route prefix `/fe/api/models`, dispatched from `handleModels` `:1004` and `handleModelDetail` `:1574`):
- GET `/fe/api/models` `:1006-1065`: optional `?kind=` filter `:1013-1052` (unknown kind ⇒ chat-arm treatment + server-log warning `:1049-1051`); maps rows via `modelConfigToDTO` `:1061`.
- POST `/fe/api/models` `:1067-1554`: group-kind gate rejects secondary `:1131-1134`; peak-hour-requires-internal `:1250-1257`; **secondary-requires-internal `:1259-1267`** (error `"secondary_upstream_model requires internal to be true"`); credential validation `:1269-1282` (errors joined to a single `{error}` 400 — "no array support in POST/PUT response per house style" `:1276-1277`); image-gen internal_model requirement `:1355`; decision gate `:1392`; kind-rejects-secondary mirrors `:1473`; DTO→ModelConfig mapping `:1511-1531` (`SecondaryUpstreamModel` `:1528`); `AddModel` `:1533`; `Save()` `:1541`; 201 + echo of the DTO `:1548-1550`; generated ID `model-<unixnano>` `:1505`.
- PUT `/fe/api/models/{id}` `handleModelDetail` `:1574+`: decode `:1615-1621`; route-id stamp `:1631-1633`; group gate `:1691-1694`; secondary-requires-internal `:1819`; image-gen `:1901`, `:1928`; decision `:1961`, `:1991`; mapping `SecondaryUpstreamModel: updatedModel.SecondaryUpstreamModel` `:2037`.
- Copy — POST `/fe/api/models/{id}/copy` `:1578-1602` → `handleModelCopy` `:2125`; the copy mapping carries `SecondaryUpstreamModel` `:2303`.
- Validate — POST `/fe/api/models/validate` `:2309+`.
- **Response payload the FE consumes**: the `Model` DTO itself, produced by `modelConfigToDTO` `:2285-2307` (`SecondaryUpstreamModel` `:2303`); error shape `{"error": "..."}`.

**Wiring note**: `Server` holds `modelsConfig models.ModelsConfigInterface` `:130` + `dbStore *database.Store` `:134`; writes go through the interface (the cached decorator in prod), then `Save()`.

---

## 6. REQUEST PATH — how a secondary upstream executes & the exact `api_type` seam

**Candidate building (handler)**
- `pkg/proxy/handler.go`: the modelList is assembled/rewritten — group rewrite `:957` (Am21 "THE modelList rewrite" comment `:942-947`), outcome applied `:989-990`, reach filter `:1132`, sticky re-order `:1133-1134`; coordinator created with the final list `:1182` (`newRaceCoordinatorWithEvents(... rc.modelList ...)`), started `:1214`; failure path `handleRaceFailure` `:1559`.

**Coordinator spawn** — `pkg/proxy/race_coordinator.go`
- `spawn(mType upstreamModelType, triggerInfo spawnTriggerInfo)` `:430`.
- `modelTypeMain` → `c.models[0]` `:438-444`.
- `modelTypeSecond` → **also `c.models[0]`** — F1/R5 comment `:445-459`: "The secondary upstream re-drives models[0] on the model's secondary credential/model (credential-level hedge) … at most one hedge row is ever created."
- `modelTypeFallback` → `triggerInfo.modelID` else `c.models[1]` `:460-482` (Layered credential fallback Fix 2 comment `:465-477`).
- `modelTypeCredFailover` → `triggerInfo.modelID` else `c.models[0]` `:483-509` (C1 fix comment `:484-495`; no spawn-window slot `:497-500`).
- Flag wiring: `req := newUpstreamRequest(idx, mType, modelID, ...)` `:512`; **`if mType == modelTypeSecond { req.SetUseSecondaryUpstream(true) }` `:514-517`**; groupPick attach for main+second `:519-526`; `req.reselectedCredentialID = triggerInfo.credentialID` for credFailover `:528-535`.

**Per-attempt struct** — `pkg/proxy/race_request.go`: `upstreamRequest` `:41-137` (`modelID` `:46`, `conversationKey` `:61` threaded from handler.go:401+ per `:57-60`, `reselectedCredentialID` `:92-97`, `useSecondaryUpstream` `:134-136`); `SetUseSecondaryUpstream` `:368-373`; `UseSecondaryUpstream` `:375-380`.

**Executor** — `pkg/proxy/race_executor.go`
- `executeRequest` `:144-212`: stashes conversationKey/engine/callback on the attempt `:157-167`; `directGetModel(cfg, req.modelID)` `:172`; internal branch → `executeInternalRequest` `:174-175`; publish site `:189`; non-internal ⇒ well-formed attempt error (external arm removed) `:194-211`.
- `executeInternalRequest` `:496-714`:
  - model-layer suppression gate `:497-512`;
  - **`useSecondary := req.UseSecondaryUpstream()` `:514-515`**;
  - credFailover specific-credential resolution `:521-534`;
  - **SECONDARY BRANCH `:536-563`**: comment "The secondary path inherits the primary credential (do NOT call the engine a second time per the contract)" `:536-538`; `directGetModel` `:540`; guard requires BOTH `SecondaryUpstreamModel != ""` AND `InternalModel != ""` `:541`; resolution `cfg.ModelsConfig.ResolveInternalConfigWithAffinity(req.modelID, req.conversationKey)` `:543` — same primary-pool call; **`internalModel = modelConfig.SecondaryUpstreamModel` `:545`** (the ONLY substitution — provider/apiKey/baseURL stay primary); `[SECONDARY]` log `:546-547`; `race_secondary_model_used` event `:549-561`;
  - normal resolution fallback `:566-569`;
  - D1 prefer-unmarked ordering — **explicitly skipped for the secondary hedge** (`internalModel != ""`) `:571-581`;
  - resolution capture `req.resolved`/`req.resolvedOK` `:583-588`; failure `:590-592`;
  - credFailover no-secondary-override comment `:594-604`;
  - **`provider := resolved.Provider; apiKey := resolved.APIKey; baseURL := resolved.BaseURL; if internalModel == "" { internalModel = resolved.InternalModel }` `:606-611`** ← the final per-attempt upstream config;
  - **`providerClient, err := newProviderClient(provider, apiKey, baseURL)` `:613-617`** (package var `= providers.NewProvider` `:45`, test-seamable — swarmed in tests e.g. `cache_layer_separation_test.go:419-423`);
  - `providers.AttachOpenCodeGoAttribution(...)` `:619-626`; debug log `:628`;
  - body parse + stream detect `:630-640`; MiniMax translator gate `:642-690`; `convertToProviderRequest(bodyMap, internalModel)` `:666-670`;
  - stream → `handleInternalStream(...)` `:692-698`; non-stream → repairer wiring on `*providers.OpenAIProvider` `:700-712` then `handleInternalNonStream` `:713` → `provider.ChatCompletion(ctx, req)` `:717-725`.

**EXACT seam for an `api_type` branch**: the point where `provider`, `baseURL`, and `internalModel` are final and the client is built — `race_executor.go:606-617` (primary path) — reached by BOTH the primary resolution and the secondary override (the secondary branch only mutates `internalModel` at `:545` before this point). A per-binding `api_type` must be (a) carried on `models.ModelConfig` next to `SecondaryUpstreamModel`, (b) read via `directGetModel` (execution reads bypass claims: `pkg/proxy/handler_groups.go:796-826`; the doc comment lists the secondary read as `race_executor.go:353` — **stale line number, the live read is `:514-563`**; function name accurate), and (c) consulted at `:606-617` to construct a responses-protocol client instead of the chat-completions one, then through `:667` (request conversion) and the call sites `:697`/`:718`.
- The **Anthropic passthrough lane is a separate walk** (`pkg/proxy/handler_anthropic.go`), listed as a directGetModel consumer at `handler_groups.go:813` (`attemptAnthropicModel`, `handler_anthropic.go:521`) — the FE protocol selector must decide whether that lane honors `api_type` too.
- Resolution internals (what feeds `resolved`): `ModelsManager.ResolveInternalConfig` `pkg/store/database/store.go:2637-2673` (row-identity read `:2646`, flatten `:2657-2661`, `resolveWithCredential` `:2671`); `ResolveInternalConfigWithAffinity` `:2711-2735+` (branch table `:2714-2734`: 0/1 credential fast paths, ≥2 → engine.GetOrSelect); shared field composer `resolveWithCredential` `:2675-2691` delegating to `models.ResolveCredentialFor` (peak-hour substitution + baseURL override — "SINGLE source of truth" `:2684-2689`). Return shape `ResolvedCredential` `pkg/models/config.go:523-530` (`Provider`, `APIKey`, `BaseURL`, `InternalModel`, `CredentialID`, `NewlyBound`).

---

## 7. PROVIDER FACTORY — `pkg/providers/factory.go`

- `NewProvider(providerType, apiKey, baseURL string) (Provider, error)` `factory.go:52-166` — switch on `ProviderType`.
- Most providers construct the SAME `OpenAIProvider` with a provider-specific default base URL when empty: openai `:54-55`; zhipu `:62-67`; zai `:68-73`; minimax `:74-79`; azure `:85-88`; grok `:89-94`; deepseek `:95-100`; opencode `:101-119` (sets `p.openCodeZen = true` `:118`); opencodego `:120-135` (sets `p.openCodeGo = true` `:134`); lightllm `:136-146`; openrouter `:147-154`.
- Not implemented (chat layer): anthropic `:56-58`, gemini `:59-61`, 9router `:80-84` ("image-generation only"), typesafe `:155-162` ("the decision handler builds its own upstream HTTP client in pkg/decision/typesafe.go"). Unknown ⇒ error `:163-165`.
- `ProviderType` consts `:10-49` (incl. `ProviderOpencode` `:26` "SCOPE v1: chat only", `ProviderLightLLM` `:41`, `ProviderOpenRouter` `:48`; `ProviderOpencodeGo` declared in `pkg/providers/opencodego.go`, consumed `factory.go:120`).
- `IsProviderSupported` `:169-176`; `ProviderInfo` metadata `:178-247` (`GetProviderTypes` list includes `ProviderOpencodeGo` `:351`).
- **The `/chat/completions` suffix is composed INSIDE the provider, never by the caller**: `pkg/providers/openai.go:126` (ChatCompletion: `http.NewRequestWithContext(ctx, "POST", p.baseURL+"/chat/completions", ...)`) and `:221` (StreamChatCompletion, same composition). Tests assert the path (`pkg/providers/lightllm_test.go:79-80`, `:211-212`).
- **Flavour-flag precedent at the provider layer**: `pkg/providers/openai.go:44-48` — unexported `openCodeGo bool` field ("gates session/UA attribution"); set ONLY in the factory case `factory.go:118`/`:134`; kind-checked per-request attach via `providers.AttachOpenCodeGoAttribution` (called `race_executor.go:626`; factory doc `:109-113` "the headers are stamped only after the proxy attaches the per-request attribution … never at construction"); `lightllm_test.go:64-65` asserts plain providers carry NO flavour flag.
- Implication for the adapter: a `responses` wire protocol is most naturally a new construction knob on `OpenAIProvider` (like `openCodeGo`) set from a new `ProviderType` case OR an explicit `api_type` argument threaded from the executor seam — the base-URL-path choice lives inside the provider either way. NOTE the Anthropic-provider TODO (`factory.go:56-58`): a non-OpenAI wire protocol currently has NO chat-lane provider precedent beyond OpenAIProvider.

---

## 8. PRECEDENT — established add-a-flag pattern end-to-end

**(a) `secondary_upstream_model` — the closest analogue (model-scoped string flag):**
1. migration 021 (both dialects, `NOT NULL DEFAULT ''`) + registry `migrate.go:45`;
2. `ModelConfig` field `config.go:389` + deep-copy `copy.go:140`;
3. validation: `Validate()` `config.go:1129-1134`, kind gates `config.go:260`/`:309`/`group.go:78`, store mirror `store.go:2089-2094`;
4. store plumbing: `dbModelRow` `store.go:544`, scans `:1025`/`:1434`, mappings `:1048`/`:1388`, INSERT/UPDATE binds `:1674`/`:1820`, dummy scans `:1636`/`:1784`/`:1862`, query builder `querybuilder.go:97/:115/:124/:152/:175/:200...`;
5. admin API: DTO `server.go:73`, POST gates `:1131`/`:1260`, mapping `:1528`, PUT gates `:1691`/`:1819`/`:1928`/`:1991`, mapping `:2037`, GET/copy `:2303`;
6. request path: spawn flag `race_coordinator.go:514-517`, attempt field `race_request.go:134-136` + accessors `:368-380`, executor branch `race_executor.go:514-563`, FE event `race_secondary_model_used` `:552`;
7. tests: `config_secondary_test.go`, `database_test.go:1860-2140`, `race_coordinator_test.go:1110-1430`.

**(b) `exclude_from_ultimate_switching` (027) — model-scoped bool, now RETIRED:**
- sqlite `INTEGER NOT NULL DEFAULT 0` / postgres `BOOLEAN NOT NULL DEFAULT false` (`027` up files `:9`);
- retirement pattern: column left in DB inert, no longer SELECTed/INSERTed/mapped, Go helper deleted (`store.go:604-608`; gate comments "Former D9/G7 exclusion flag — retired with the ultimate model subsystem" `config.go:320-321`, `server.go:1143-1144`).

**(c) 030/031 kind + group columns — nullable-TEXT + coalesce pattern and the registry trap** (see §2; `migrate.go:59-69`).

**(d) credential flavour (opencode/opencodego) — flag at the PROVIDER layer, not a DB column** (see §7; `factory.go:101-135`, `openai.go:44-48`).

**(e) weighted/ordered binding precedent** — `CredentialRef {credential_id, group_id, weight, position}` (`config.go:334-347`) stored as `credentials_json` (028) with Go-computed shadow `credential_id` (`querybuilder.go:83-91`, `store.go:1644-1648`, `:1792-1795`); weight>0 and provider-match invariants (`config.go:330`, `:1097-1118`); `MaxCredentialRefs` cap `config.go:1093-1095`.

**(f) dormant-field precedent** — `ReleaseStreamChunkDeadline`: persisted + surfaced by UI, no runtime consumer (`config.go:375-378`) — useful if a phased rollout leaves `api_type` read-but-unused on some lanes.

---

## 9. `.agents/shared/context.md` (worktree) — notes binding on backend changes

The file is dated 2026-08-28 (db-cache-layer Phase 1 landing) and records:
- `pkg/modelscache` decorators wrap models/token stores: boot priming, 60s reconciler with abort-on-swap, negative caching, **write-through/invalidate-only mutators** (context.md:9) — admin model writes flow through `CachedModelsConfig.AddModel/UpdateModel` (`pkg/modelscache/models.go:1062`/`:1096`); a new column needs NO cache change (whole-`ModelConfig` values) but must not break the strict-fill contract: strict reads treat ANY non-nil error as "snapshot unusable — do not swap" (`store.go:1464-1467`).
- Fail-fast 503 `config_store_unavailable` at the two `pkg/proxy` boundary sites (context.md:10) — nil model + unhealthy store; nil + healthy stays legit external passthrough.
- `cmd/main.go` wiring: `CACHE_LAYER_ENABLED` env (default ON), teardown order `srv.Shutdown → StopModels → StopTokens → credLB.Stop → modelsMgr.Close → dbStore.Close` (context.md:11).
- Standing notes: decrypted credentials live in process memory for the cache lifetime — "never logged, never metric-labeled, never disk-written" (context.md:25); unconfigured models during DB outage 503 (context.md:26); gzipmw baseline debt unchanged (context.md:27).
- Nothing in context.md constrains adding a nullable column; the binding constraints are the Amendment-1 registry append (§2) and keeping the 21→22-column scan/SELECT/dummy-scan lists in lock-step (§3).

---

## 10. Deltas vs the prior plan (`.agents/shared/planning/secondary-upstream-model/`)

The plan (created 2026-04-13, macOS paths) predicted the secondary-upstream feature correctly but its specifics have drifted. Verified deltas:

1. **Migration number**: plan targeted 021 as "next" (`phase1-plan.md:27`) — 021 SHIPPED as exactly that migration; **the next free number is 036** (latest = 035, `migrate.go:108`).
2. **Dummy-scan count**: plan says "increase from 17 to 18" (`phase1-plan.md:34`, `:127-128`) — STALE. Current dummy scans carry **21** args (`store.go:1636`, `:1784`, `:1862`) because `credentials_json`/`kind`/`members_json`/`shadow_model_id` (028/030/031) landed. A new column ⇒ 21→22 in THREE places.
3. **server.go anchors**: plan cites Model struct `~28-46`, GET `~389`, POST `~447`, PUT `~533` (`phase1-plan.md:36`, `:94-115`) — actual: struct `:47-79`, GET via `modelConfigToDTO` `:2285-2307`, POST mapping `:1511-1531`, PUT mapping `:2037`.
4. **Secondary resolution design**: plan Decision 2 (`plan-overview.md:88-91`) and Phase 2 Task 3 proposed a new `ResolveSecondaryConfig` method on the resolver interface (`phase2-plan.md:94-113`) — **NOT adopted**. Implemented instead as an executor-level flag + `internalModel` override inside `executeInternalRequest` (`race_executor.go:514-563`); the resolver interface is unchanged (`config.go:511` — only `ResolveInternalConfigWithAffinity(modelID, conversationKey)` exists).
5. **Validation scope**: plan required only `internal=true` (`phase1-plan.md:56-65`) — actual code adds kind-based rejections (image-gen `config.go:260-261`, decision `:309-310`, group `group.go:78-79`) mirrored at API layer (`server.go:1131-1134` etc.).
6. **"Binding" shape**: the plan's own model is a single model-name string sharing the primary credential (`plan-overview.md:89` "a different upstream model name with the same credential/provider") — VERIFIED in code (`race_executor.go:543-545`). The commission prompt's "binding (model, credential, base URL, priority/weight, enabled)" does **not** match the shipped schema: only the model name exists; the rest is inherited from the primary binding. An `api_type` flag therefore attaches to the `models` row beside `secondary_upstream_model`; a per-secondary credential/baseURL/weight would be NEW schema (no precedent column set exists for it).
7. **Doc-comment drift found**: `handler_groups.go:807` cites "race_executor.go:353" for the secondary read — the live secondary read is `race_executor.go:514-563` (function name in the comment is correct).
8. **Plan's JSON-config task** (`phase1-plan.md:35`) is moot in practice: config is DB-backed (migration 017; POK `llmproxy-config-db-backed`); the json tag auto-carries the field if the JSON backend is ever active.
