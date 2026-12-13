# Credential Group Weight — Architecture Recommendation

Date: 2026-12-13 · Architect (controller)
Feature: `credential-group-weight` · Commission: Emperor — *"Credential group -> need support weight for Credential group."*
Worktree: `llm-supervisor-proxy-wt-cred-group-weight` · Branch `feature/credential-group-weight` · **Base `3a71ae3` (origin/latest, v213 — LIVE ON BOTH HOSTS).**
**Status: AMENDED — implementation-ready.** Round 1 (single group-weight scalar) is **superseded** by the Emperor's ruling below. Three analysts re-ran the mechanism (`data-flow-design` runtime path, `structural-design` storage/API, `structural-design` FE); their conflicts are adjudicated in §2, not blended.

> ⚠️ **DO NOT TOUCH `pkg/providers/responses*`** — a live fix lane owns those files.

---

## RULING (2026-12-13)

> **Emperor, verbatim:** *"Q1: Each cred group have their own internal share feature. This may cause system have some change ( i think this is C) example a model can have 2 cred, 1st is a cred-group with weight 50, 2nd is a direct cred with weight 50, then inside cred-group have 2 cred with 60+40. Why: this may cause the load balancing a bit more complicated because have 2 layer of weights but we can have backward compat and more flexible for user."*
> *"(i think my answer also affect the Q2 so i ned answer the Q2)"*

### The semantics, in two lines a non-engineer can read

**A credential group can be split internally: a group of two credentials set 60/40 sends 60% of that group's traffic to the first and 40% to the second — and the group as a whole still counts as exactly its model weight, not its weight multiplied by the number of members. If you never set an internal split, the group behaves exactly as it does today.**

### Normative statement

Let `W_ref` = the model-level group-ref weight (`int`, unchanged, ≥ 1), `S_i` = member *i*'s configured share (`int`, 0 ≤ `S_i` ≤ 1e9), `P` = the set of **participating** members (surviving flatten, `S_i > 0`), `Σ` = `Σ_{i∈P} S_i`.

```
No shares configured  →  w_i = W_ref                      group aggregate = N · W_ref   ← byte-identical to today
Shares configured     →  w_i = W_ref × S_i / Σ            group aggregate = W_ref        ← unit semantics
```

**Two layers, exactly as ruled:** the group ref is **one** weighted entry at the model layer (ref 50 vs direct cred 50 ⇒ 50/50), and that entry is then split inside the group (60/40 ⇒ 30% / 20% / 50%). Q2 is **moot** — there is no implicit `1/N`; shares are explicit configured integers. Never reintroduce it.

### The visible switch (non-negotiable)

The moment an operator sets internal shares, that group's **total** share becomes its ref weight (it was `W_ref × N`). This is a real traffic change and it **must be visible in the UI, never silent** — three surfaces carry it: the group form's mode note, the model form's effective-distribution line, and the payload rule that an unconfigured group sends **no key at all**.

### What the ruling retires (do not implement these)

| Round-1 item | Status |
|---|---|
| `credential_groups.weight` **scalar** column (`DOUBLE PRECISION`) | **RETIRED** — there is no group-level scalar. The ref weight *is* the group total. Column is `member_shares_json` instead. |
| `w_i = (W_ref · W_grp) / N` multiplicative rule | **RETIRED** — replaced by `W_ref × S_i / Σ`. |
| Q1 (total vs per-member meaning) and Q2 (may the share be fractional) | **ANSWERED BY THE RULING** — Q1 = two-layer, Q2 = moot. |
| Round-1 rule "`0` is rejected, not 'off'" (for the group scalar) | **SUPERSEDED for member shares** — see §2.2: `S_i = 0` is a legal, visible **park**. |
| Round-1 premise "the divisor is the survivor count `N`" | **REPLACED** — the divisor is `Σ` over participants. Survivor filtering still governs *which* members participate. |
| "Max one council question" / Q3 global-scope question | **CLOSED** — the ruling is per-group, which is inherently global per group; the per-model knob remains `W_ref`. |

---

## 1. State of play

- Model credential entry: `CredentialRef{CredentialID, GroupID, Weight int, Position}` (`pkg/models/config.go:446-451`), stored as a JSON array in `models.credentials_json` (migration 028).
- `credential_groups` (migration 033, **both dialects**): `id TEXT PK, name TEXT, provider TEXT, members_json TEXT NOT NULL DEFAULT '[]', created_at, updated_at`. `members_json` is **plain TEXT**, not JSONB.
- Today flatten copies the ref weight to every member → aggregate `W_ref × N` (`pkg/store/database/credential_group.go:640`; second implementation `pkg/modelscache/models.go:1616`).
- Selection: cumulative-prefix weighted pick (`pkg/credentiallb/selector.go:28-48`); **nil selector on any weight ≤ 0** (`:36-38`) → whole-model `ErrNoCredentials`.
- **The cooldown walk is a second, independent weight consumer** (`pkg/credentiallb/binding.go:126-148`) — it renormalises over non-cooling refs with `int` accumulation (`:131`, `:142`) and `rng.Intn` (`:136`).
- Migration registry is an explicit ordered slice, last entry `{"036", "036_add_api_type.up"}` (`migrate.go:122`); an unappended file is **silently inert**.
- **There is no down-runner in this repo.** `runMigration`/`loadMigrationSQL` (`migrate.go:140-210`) load only the `.up` name; zero `.down` references. 033's own down file states: *"documentation-only artifact. No down-runner exists in this repo (025/026/027 have NO down file); rollback = restore backup."* **This makes the SQLite `DROP COLUMN ≥ 3.35` question moot — see §2.3.**

---

## 2. Resolved decisions (the six points)

### 2.1 FRACTIONAL SAFETY — **VALIDATED: in-memory `EffectiveWeight float64` + dual-path selection**

**Decision.** Keep `CredentialRef.Weight` an **`int`**. Add:

```go
// pkg/models/config.go — CredentialRef
Weight          int     `json:"weight"`
EffectiveWeight float64 `json:"-"`   // set ONLY by flatten, ONLY when the group has shares
```

The selector takes the **float path** iff at least one ref carries `EffectiveWeight > 0`; otherwise the existing **int path runs byte-untouched** (`rng.Intn` at `binding.go:123`/`:136` unchanged), so legacy selection is bit-identical **including the rng stream** and no existing determinism test changes.

**Why not the integer apportionment the storage analyst proposed** (floor + largest-remainder, `Σ effective == W_ref` exactly, no selector change). It is genuinely safer on blast radius — and it is **rejected on the ruling's own acceptance criterion**: at `W_ref = 1` with 60/40 it yields `(1, 0)`. A member whose operator-set share is **40** would receive effective **0** without the operator ever setting a share to 0. The brief's requirement is *"no member can yield effective 0 **unless the operator set its share to 0**"* — integer apportionment violates that in the canonical small-`W_ref` case. Float is the only scheme where the ruled arithmetic is honoured exactly.

**Three mandatory deltas the naive dual-path misses** (all accepted, all from the runtime analyst):

- **Δ1 — the cooldown walk must be dual-pathed too** (`binding.go:126-148`). It is a *second* weight-consumption site with its own `int` accumulation and its own `rng.Intn`. If it stays int while the selector is float, a cooling member silently reverts the survivors to `W_ref`-per-member weighting — **precisely during failover**, and the sticky layer then re-binds conversations onto the mis-weighted credential for up to 30 min. Same effective basis, same float path, same `total <= 0` guard.
- **Δ2 — flatten must never emit `EffectiveWeight == 0` from a shares-configured group.** A naive `if EffectiveWeight > 0 { use it } else { use Weight }` would resurrect a computed-zero member at **full `W_ref`** — the exact inversion of operator intent. On any computed `≤ 0` or non-finite value, fall the **whole group** back to legacy `W_ref` + one `[WARN] [...]`. (With §2.2's integer shares this is unreachable arithmetic; it is the belt-and-braces path.)
- **Δ3 — `floatMode` is a build-time field** evaluated once in `newWeightedSelector` and stored on the struct (never scanned per pick; zero-allocation hot path), with a float twin of the `binding.go:118` `totalWeight <= 0` guard.

**Proof that no member can yield effective 0 unless parked.** Participating members have integer `S_i ≥ 1`; `Σ ≤ 16 × 1e9 = 1.6e10` (`MaxCredentialGroupMembers = 16`). Minimum ratio `= 1 / 1.6e10 = 6.25e-11`; minimum effective `≥ 6.25e-11` — roughly **200 orders of magnitude above** float64's smallest subnormal (`≈ 4.94e-324`), comfortably in normal range. Exact zero requires `S_i / Σ × W_ref < 4.94e-324`, which cannot occur for any `W_ref ≥ 1` and `S_i ≥ 1`. Float64 relative error `≤ 2^-53 ≈ 1.1e-16` — far below any acceptance band. **Truncation cannot occur: the float path never converts to int.** A member reaches effective 0 only by `S_i = 0`, i.e. by the operator parking it (§2.2). ∎

**Audit result:** no site outside `pkg/credentiallb` and the two flattens reads or accumulates `CredentialRef.Weight`. `pkg/proxy` consumers read `CredentialID`/count only (`race_executor.go:84-96`); `imggen`, `decision`, and `grouplb` operate on the separate `GroupMember.Weight float64` lane (the precedent, not `CredentialRef`).

### 2.2 SHARE CONTRACT — **integer `0 ≤ S ≤ 1e9`; `0` is a legal parked member; normalise by `Σ`; exact cover required**

| Rule | Decision | Rationale |
|---|---|---|
| Type | JSON **integer** | Matches the `W_ref` sibling and the FE `step={1}`; no float on the wire, ever. |
| Range | `0 ≤ S ≤ 1_000_000_000` | Bounds `Σ ≤ 1.6e10` finite and keeps the min ratio ~200 orders above underflow (§2.1). |
| `S = 0` | **Legal — "parked"** | Preserves a configured share across a temporary quarantine (real operational need on this substrate). **Skipped at flatten**, never emitted as `Weight: 0`, always `[WARN]`ed. Cannot create a black hole: all-zero is refused. |
| Normalisation | **By `Σ` over participants** | Ruled arithmetic. Raw `W_ref × S_i` would multiply the group's aggregate by `Σ` and break "ref 50 vs direct 50 ⇒ 50/50". Parked members contribute 0 to `Σ`, so including or excluding them is numerically identical — no ambiguity. |
| Cover | **Exactly the current members — all or nothing** | A partial map is `400`. This is the only rule under which "shares are set" is unambiguous and the mode flip is atomic and visible. Partial-silently-ignored is the forbidden silent behaviour. |
| All shares 0 | **`400`, visibly refused** | Never reaches a selector; the nil-selector black hole is unreachable from stored config. |

**Exact error strings** (lowercase house style, `ErrCredentialGroupSharesInvalid` sentinel so `credentialGroupStatus` `server.go:3357-3377` maps to **400**):

```
credential group share for member %q must be >= 0, got %d
credential group share for member %q must be <= 1000000000, got %d
credential group shares reference unknown member %q
credential group member %q is missing a share (shares must cover exactly the current members)
credential group shares sum to zero — at least one member must have a share > 0
```

**Runtime read-time degradation** (old-binary edit or direct SQL producing a non-covering map): `[WARN]` + **whole-group legacy fallback** (`w_i = W_ref`). Availability-first — never drop the group, which would risk 502s on the critical substrate.

### 2.3 STORAGE + MIGRATION 037 — **additive nullable `member_shares_json TEXT`**

**Chosen over** (ii) `members_json` → object array and (iii) a join table. (ii) is **critical-risk**: an old binary's `parseCredentialGroupMembersJSON` (`credential_group.go:79-91`) unmarshals into `[]string`; an object array fails → `[]` → the group reads **empty** → a group-referencing model loses its credentials during the backup-first mixed-version window. (iii) contradicts the house style explicitly recorded at `credential_group.go:60` ("no join tables") and needs a second query on every rebuild.

**Why `member_shares_json` and not `member_weights_json`.** The Emperor's own noun is *share*; the two contracts must stay distinct (§2.5), and putting the word *weight* in this column is precisely the confusion that rule exists to prevent.

```sql
-- postgres/037_add_credential_group_member_shares.up.sql
-- NULL = legacy (w_i = W_ref per member, aggregate W_ref x N, byte-identical).
-- '{"cred-a":60,"cred-b":40}' = shares mode (w_i = W_ref x S_i / sum(S)).
-- ADDITIVE: nullable TEXT, no default, no backfill; never queried by predicate.
ALTER TABLE credential_groups ADD COLUMN IF NOT EXISTS member_shares_json TEXT;
```
```sql
-- sqlite/037_add_credential_group_member_shares.up.sql
-- SQLite grammar has no ADD COLUMN IF NOT EXISTS (036 precedent).
ALTER TABLE credential_groups ADD COLUMN member_shares_json TEXT;
```
```sql
-- postgres/...down.sql   (DOCUMENTATION-ONLY — no down-runner exists)
ALTER TABLE credential_groups DROP COLUMN IF EXISTS member_shares_json;
-- sqlite/...down.sql     (DOCUMENTATION-ONLY — no down-runner exists)
ALTER TABLE credential_groups DROP COLUMN member_shares_json;
```
Both down files must carry the house note: manual artifact; if re-running up afterwards, `DELETE FROM schema_migrations WHERE version='037';` first.

**Registry append** — immediately after `{"036", ...}` at `migrate.go:122`, before the closing `}`:
```go
	// Amendment-1 trap (ninth occurrence): ordered slice, NOT a scanner.
	// Without this append the 037 SQL is silently inert and the credential-
	// group SELECTs fail with "no such column: member_shares_json" at boot.
	// ORDER: depends on nothing after 033; runs LAST; do not re-number.
	{"037", "037_add_credential_group_member_shares.up"},
```

**Rollback.** Because no down-runner exists, **image-only rollback to v213 (3a71ae3) requires NO schema reversal**: the old binary never `SELECT`s the column, and NULL rows are byte-identical. That is the primary anchor. The down SQL is a manual cleanup artifact only, and the SQLite `DROP COLUMN ≥ 3.35` question is therefore **moot** — it can never run automatically. If an operator chooses to run it manually on SQLite, confirm the bundled `modernc.org/sqlite` version supports `DROP COLUMN` first (unverified; not on any required path).

**Every site that must carry the column** — missing any one is a silent data drop:

| Site | File:line |
|---|---|
| `credentialGroupRow` struct + both `Scan` arg lists | `credential_group.go:63-70`, `:125`, `:153` |
| SELECT-all / SELECT-one | `:115`, `:148` (+ DTO maps `:132`, `:163`) |
| INSERT / UPDATE | `:262-264`, `:307-309` |
| parse + marshal twins of `:79-91`/`:96-102` (marshal sorts keys → canonical bytes) | new funcs in the same file |
| **`credentialGroupSnapshotsEqual`** | `:881-906` — add `maps.Equal(MemberShares)`; **without it the ≤60 s reconcile early-returns and silently reverts the operator's shares** |
| **`deepCopyCredentialGroupConfig`** | `pkg/modelscache/copy.go:115-123` — deep-copy the map (a shared map is a race + stale cache) |
| Domain field | `pkg/models/credential_group.go:14-21` |

**Compat.** *Forward:* the old binary never selects the column and its UPDATE omits it, so stored shares survive and `members_json` keeps its exact `[]string` shape. *Backward:* NULL → empty map → `Weight: ref.Weight` unchanged = byte-identical legacy. `parseCredentialsJSON` (`store.go:627-638`) is untouched — this design writes **nothing new** into `credentials_json`.

### 2.4 API — **pointer + read-modify-write on BOTH create and update; nil preserves**

```go
// request
type credentialGroupRequest struct {
    ID            string             `json:"id"`
    Name          string             `json:"name"`
    Provider      string             `json:"provider"`
    Members       []string           `json:"members"`
    MemberShares  *map[string]int    `json:"member_shares,omitempty"` // nil = preserve
}
// DTO (response)
MemberShares map[string]int `json:"member_shares,omitempty"`
```

**Three cases, exact JSON**

```jsonc
// (1) OMITTED — old client. Stored shares survive untouched.
//     POST: creates legacy (NULL).   PUT: preserves stored shares.
{"id":"g1","name":"n","provider":"opencode","members":["cred-a","cred-b"]}

// (2) EXPLICIT EMPTY — clear back to legacy (column → NULL). Response omits the key.
{"id":"g1","name":"n","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{}}

// (3) POPULATED — shares mode.
{"id":"g1","name":"n","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40}}
```
`null` ≡ omitted (both decode to a nil pointer). GET list/detail emit `member_shares` only when non-empty.

**Why not mirror the model-weight omitted→400 precedent** (`server.go:888-894`): that field has no legal absent state (0 is invalid by definition). Here absence **is** a defined state (legacy), and a full-row replace from an old binary during the mixed-version window must not erase operator shares. Nil-preserves wins; document `null` ≡ omitted.

**What must change in PUT** (`server.go:3598-3622`) — today it builds the group from the request (full-row replace) and **echoes the request struct**. New flow:
1. `stored := s.modelsConfig.GetCredentialGroup(id)` → 404 if nil.
2. If `req.MemberShares == nil`, copy `stored.MemberShares` into the merged group (all other fields still replace).
3. Validate the merged group (§2.2).
4. `UpdateCredentialGroup`.
5. **Echo the re-read stored row** via `newCredentialGroupDTO(...)` — never the request struct.

Apply the same re-read echo on POST so create and update return identical canonical shapes.

### 2.5 THE TWO CONTRACTS STAY DISTINCT

| | Model layer | Group layer |
|---|---|---|
| Field | `credentials[].weight` | `member_shares` |
| Owner | the **model** row | the **group** row |
| Contract | `int ≥ 1` | `int 0…1e9`, where `0` = parked |
| Meaning | how many entries this ref is worth | how this group's entry is split |

**The only bridge is the flatten seam** (`credential_group.go:589-648`). Temptation sites and the rule that blocks each:
- `ValidateCredentialRefs` (`pkg/models/credential_group.go:104-160`) — add a **sibling** validator; never extend it. Share errors say *share*, never *weight*.
- `validateCredentialGroupPayload` (`server.go:3450`) — sibling, not reuse.
- FE — `MultiCredentialEditor`/`ModelForm` (weight ≥ 1) vs `CredentialGroupMemberPicker` (share ≥ 0). **Never share a component or an input**, never copy the string.
- Names — never alias `weight` to `member_shares`.

### 2.6 HOT PATH + ONE SHARED HELPER (twins safe by construction)

**Live, no restart — confirmed hop by hop.** `UpdateCredentialGroup` (`:286`) → `applyCredentialGroupToCache` (`:323`) → `fanOutCredentialGroupLocked` (`:922-937`, `scanModels` `:923` → group-ref filter `:930` → `FlattenCredentialRefs` `:933` → `engine.OnModelChanged` `:934` → `applyRefsLocked` `engine.go:382` → `newWeightedSelector` `:425`), plus an async belt-and-braces republish (`:935` → `store.go:906-932` re-read → `OnModelChanged` `:930`, idempotent). Boot uses the same seam (`store.go:852`). Only quota-cooldown and the binding TTLs are boot-captured (`cmd/main.go:180-191`).

> **⚠️ Operator nuance that must ship in the UI:** `OnModelChanged` **preserves bindings** for surviving credentials (E-2, `engine.go:350-355`, `:383-393`). A share change therefore **does not re-bind sticky conversations** — bound conversations pick up the new distribution only at binding expiry (30 m absolute, v198), on cooling, or on removal. **Unbound conversations see it immediately.** Do not tell the operator "instant"; say "new conversations immediately, pinned conversations within 30 minutes."

**Twins → one helper.** Put the pure walk in **`pkg/models`** (a leaf both packages already import — no cycle: `modelscache` → `store/database` → `models`; `store/database` never imports `modelscache` in production code):

```go
// pkg/models/credflatten.go
func FlattenModelCredentials(
    model          *ModelConfig,
    resolveGroup   func(groupID string) (*CredentialGroupConfig, bool),
    memberProvider func(credentialID string) (provider string, known bool),
) []CredentialRef
```
The helper owns: keep-first dedup, fail-closed skips, **participant scoping (`S_i > 0`)**, `Σ` over participants, effective assignment, and Δ2's whole-group legacy fallback. Both the store seam (`credential_group.go:589-648`) and the cache twin (`models.go:1568-1623`) call it; the decorator's public method (`:879-881`) already delegates to the store.

**Disclosed divergence:** the two twins' provider lookups already differ on the *undecryptable credential* edge (the store keeps the DB-snapshot provider; the cache skips on `!decryptOK`, `:1604-1607`). Byte-exact parity is therefore not achievable by de-duplication alone — the parity test must **pin that known divergence** or normalise the lookup in-test. Fallback if the refactor is declined: parity-test-only golden vectors (acceptable, but leaves the drift window open on every future edit; the helper is ~60 lines and strictly better).

**Inherited hazard (not new):** the fan-out runs `scanModels` — an unbounded DB read — **inside the `m.mu` write span** (`:915-918`, `:923`) on the admin group-write path. Pre-existing; do not fix here, do not make it worse.

---

## 3. Implementation outline — files to touch

**Go — domain**
- `pkg/models/config.go:446-451` — add `EffectiveWeight float64 \`json:"-"\``; `Weight` **stays `int`**.
- `pkg/models/credential_group.go:14-21` — `MemberShares map[string]int \`json:"member_shares,omitempty"\``; add sibling `ValidateCredentialGroupShares` (§2.2 strings).
- `pkg/models/credflatten.go` — **NEW** shared helper (§2.6).

**Go — store**
- `pkg/store/database/credential_group.go` — row struct `:63-70`, SELECTs `:115/:125/:148/:153`, INSERT `:262-264`, UPDATE `:307-309`, parse/marshal twins, **`credentialGroupSnapshotsEqual` `:881-906`**, flatten `:589-648` → delegate to the helper.
- `pkg/store/database/migrations/postgres/037_add_credential_group_member_shares.{up,down}.sql` — **NEW**
- `pkg/store/database/migrations/sqlite/037_add_credential_group_member_shares.{up,down}.sql` — **NEW**
- `pkg/store/database/migrate.go:122` — registry append.

**Go — cache**
- `pkg/modelscache/models.go:1568-1623` — delegate to the helper.
- `pkg/modelscache/copy.go:115-123` — deep-copy the shares map.

**Go — selection**
- `pkg/credentiallb/selector.go:16-65` — `floatMode` field + float prefix path; int path untouched.
- `pkg/credentiallb/binding.go:117-149` — **both** the pick (`:123`) and the **cooldown walk** (`:126-148`) on the same effective basis; float twin of the `:118` guard.
- `pkg/credentiallb/testhooks.go:208` — rebuild in lockstep with the constructor.

**Go — API**
- `pkg/ui/server.go` — DTO `:115-121`, request `:127-134`, `newCredentialGroupDTO` `:3420-3436`, POST `:3514`, PUT `:3598-3622` (read-modify-write + re-read echo), `validateCredentialGroupPayload` `:3450` (sibling validator), status mapping `:3357-3377`.

**FE** (`pkg/ui/frontend/src/`)
- `types.ts:37-49` — `member_shares?: Record<string, number>` (optional, not `| null`; absence = legacy).
- `CredentialGroupForm.tsx:25-30` (props), `:43-47` (state), `:94-99` (payload + omission rule), `:156-161` (picker mount).
- `CredentialGroupMemberPicker.tsx:18-26` (props), after `:122` (share input), `:139-151` (remove must drop the share key).
- `MultiCredentialEditor.tsx` — after `:218-236` (effective-distribution line), `:222-235` (**missing testid**), `:175-183` (optional testid).

**Docs / operator-facing**
- This file (architecture record).
- In-app operator note (§5) — group form mode note + model form distribution line + the "within 30 minutes" wording.
- PR body must state: the mixed-version compat rule, the mode-flip traffic change, and that `null` ≡ omitted.

---

## 4. Test specification

| # | Test | Assertion | Tolerance |
|---|---|---|---|
| **a** | Two-layer distribution | model = group ref (W=50) + direct cred (W=50); group = 60/40 → direct `0.500`, member-A `0.300`, member-B `0.200` | **±1.0 pp** over 200 000 seeded draws (σ ≈ 0.112 pp ⇒ ≈9σ) |
| **b** | Legacy bit-identical | no shares ⇒ int path taken (`floatMode == false`) **and** the exact pick sequence for a fixed seed is unchanged from `3a71ae3` | exact |
| **c** | Fractional-safe scaling proof | property test over `W_ref ∈ [1,50]`, shares integers summing arbitrarily, ≤16 members: every participant's effective `> 0` and `Σ effective == W_ref` | `±1e-9` on the sum; strict `> 0` per member |
| **d** | All-shares-zero refused | `POST`/`PUT` with `{"a":0,"b":0}` → 400 + the exact string; nothing written | exact |
| **e** | Parked member | `S_i = 0` ⇒ member absent from the flattened list, **no emitted `Weight ≤ 0`**, `[WARN]` logged, `Σ` unaffected | exact |
| **f** | Old client preserves | `PUT` without `member_shares` ⇒ stored shares unchanged; response carries the **stored** values (not the request) | exact |
| **g** | Migration | forward applies on **PG and SQLite**; image-only rollback with the column retained reads identical; manual down SQL executes on PG; `schema_migrations` shows 037 on both | exact |
| **h** | Hot reload | share change → selector rebuilt with no restart (fan-out asserted); **and** the cooldown walk honours shares after one member cools | exact |
| **i** | **Δ1 regression** | shares 60/40, member A cooling ⇒ survivors split **40/60 renormalised**, not 50/50 | ±1.0 pp |
| **j** | Twin parity | store flatten == cache flatten (with the undecryptable-member divergence pinned explicitly) | exact |
| **k** | Exact cover | one missing share ⇒ 400 + the exact string; one extra/unknown key ⇒ 400 | exact |
| **l** | No-leak | a flattened ref marshalled to JSON contains no `effective_weight` key | exact |

---

## 5. Frontend detail

**Group form — per-member share inputs.** State is `Record<string, number>` **keyed by credential id**, never a row-index-parallel array (the picker reorders by index at `:100-122`/`:139-151`, so an index-parallel array silently desyncs). **Absence (key deleted) = no share; a typed `0` = a real configured value** — these are different and conflating them is the highest-severity FE risk (§7). Input mirrors the precedent `GroupMemberEditor.tsx:152-160`, changed to the ruled integer contract: `type="number" min={0} step={1}`, `aria-label={\`Member ${index + 1} share\`}`, `data-testid={\`credential-group-member-share-input-${index}\`}`.

**Submit rule (client mirror of §2.2):** restrict to filled members; if **any** input is filled, **every** filled member must have a value (else inline error naming the member) and `Σ > 0` (else `Set at least one share above 0, or clear all shares`); serialize `member_shares` **only when non-empty**, values integer, `0` sent as `0`, unconfigured members omitted. Empty map ⇒ key omitted ⇒ the payload is exactly `{id,name,provider,members}` — the legacy path.

**Mode-flip note** (rendered iff any share is set), `data-testid="credential-group-shares-mode-note"`: *"Shares active: this group's total share becomes the model ref weight (was ref × N). A member set to 0 is parked."*

**Model form — effective distribution.** Display-only inside `MultiCredentialEditor`, **no new fetch, no new prop**: shares already arrive via the existing `availableGroups?: CredentialGroup[]` prop (`:6,22,27`) fed from `ModelForm.tsx:172` ← `getCredentialGroups()` (`:186`, fetched once per mount `:178-196`) ← `useApi.ts:1117`. Render on the group-ref row, after the weight input (`:218-236`), `data-testid={\`credential-row-group-distribution-${index}\`}`:

> `50 × shares ⇒ cred-a 30% [60/100] · cred-b 20% [40/100] · cred-c 0% (parked) [0/100] — group total = ref weight`

Computed inline per row from `(row.weight, availableGroups)` — a pure function, no hooks in the map callback, no per-row state or fetch. If the group has no shares, render **nothing** (byte-identical UI). **Do not** put shares on `CredentialRef` and do not send them from the model form — the group form is the single editor, or every other referencing model desyncs. Staleness across tabs is the same class the provider badge already has; acceptable.

**The `data-testid` gap.** `MultiCredentialEditor.tsx:222-235` — the weight `<input>` has **no `data-testid` and no `aria-label`** (contrast the precedent at `GroupMemberEditor.tsx:152-160`, which has both). Add `data-testid={\`credential-weight-input-${index}\`}` + `aria-label={\`Credential ${index + 1} weight\`}`; optionally `credential-select-${index}` on `:175`. Without it, any regression test must select by DOM position, which breaks the moment another input lands in the row.

**Pinned tests — update deliberately, never weaken.**

| Test | Today | Action |
|---|---|---|
| `useApiCredentialGroups.test.ts:212-223` (H5) | `expect(Object.keys(body).sort()).toEqual(['id','members','name','provider'])` at `:221` | **Keep verbatim** — it becomes the backward-compat pin. Retitle to *"…(member_shares omitted when unset)"*; **add** a sibling asserting the 5-key payload when shares are set. |
| `CredentialGroupForm.test.tsx:197-226` (C8) | exact deep-equality on the 4-key payload `:220-225` | **Keep verbatim.** **Add C9** (fill 60/40 → 5-key payload) and **C9b** (type a share then clear it → exact 4-key payload; pins absence-not-zero). Never "fix" C8 with `objectContaining`. |
| `CredentialGroupsTab.test.tsx:126-155` (B3), `:157-181` (B4) | exact `toEqual` on create/update payloads `:149-154`, `:175-180` | **Keep verbatim** (both pass unchanged — the mock groups carry no shares). **Add B3b** (drive a share → 5-key payload) and **B4b** (`mockGroups[0]` with shares, rename only → PUT **round-trips** them untouched). |

**Failure mode to warn the developer:** if state is seeded with zeros or an empty map, B3/B4/C8 break by *gaining* a key. The correct fix is the form-level omission rule — never loosening those assertions.

**tsc gate.** From `pkg/ui/frontend`: `npx tsc --noEmit` (equivalently the frozen verifier `src/utils/__tests__/tsc-baseline.test.ts`). Pass condition: output equals `tsc-baseline.txt` **per-file** — 18 errors across exactly 9 files (SettingsPage 5, ModelsTab 6, EventLog 1, CredentialsTab 1, **ModelForm 1**, MCPServersTab 1, ModelUsageChart 1, UsageChart 1, helpers 1). **New and edited files — including new test files — must contribute 0 errors** (TS6133 counts). `ModelForm.tsx` already holds exactly 1 frozen error: the edit must not make it 2, and must not incidentally make it 0 either (a count *drop* also breaks the verifier — re-freeze deliberately with a note).

**Test inventory.** **60** test files at base `3a71ae3` — the blueprint's 59 is the v211 figure; the v211→v213 delta is `ModelForm.fallbackChain.test.tsx` (the only added `A` test file). **Discrepancy resolved.** The 598 *case* count is not verifiable statically (568 `it(`/`test(` call sites; `it.each` expands at run time) — confirm at the gate run.

---

## 6. Operator note (ship this, verbatim or near)

> **What internal shares do.** Each credential group can split its own traffic. Give every member a share number and the group divides its traffic in that proportion — members 60 and 40 get 60% and 40% of the group's traffic.
>
> **What they do not do.** They do not change how much the group is worth on a model — the group is still worth exactly the weight written on the model's group row. And they are not percentages of the whole model; they split only that group's slice.
>
> **Setting shares changes the group's total.** Before shares, a group of 3 members counted as 3× its weight. Once you set shares, it counts as **1×** its weight and is split internally. That is the point of the feature — but it is a real traffic change, so set shares deliberately. Clearing all shares restores the old behaviour exactly.
>
> **A share of 0 parks a member** — it stays configured but receives no traffic. All members at 0 is refused.
>
> **No restart needed.** New conversations use the new split immediately. Conversations already pinned to a credential move over only when their pin expires (within 30 minutes), when a credential cools down, or when it is removed.

---

## 7. Risks to hand the developer

1. 🔴 **Incomplete dual-path coverage — the cooldown walk** (`binding.go:126-148`). The one weight consumer a naive implementation forgets. Silent, lands exactly during failover, and the sticky layer then extends the distortion across the 30 m binding window. **Selector and walk must share one effective basis.**
2. 🔴 **A computed-zero effective resurrected at full `W_ref`** by a naive `> 0 else Weight` fallback (Δ2). Flatten must never emit zero from a shares-configured group.
3. 🔴 **`credentialGroupSnapshotsEqual` (`:881-906`) missing the field** ⇒ the ≤60 s reconcile silently reverts operator shares.
4. 🔴 **Partial/absent-cover ambiguity.** Exact cover is required for a reason: any scheme where "some shares set" is legal makes the mode flip silent.
5. 🔴 **FE state seeded with zeros / index-parallel arrays** ⇒ a routine rename silently flips a legacy group to shares mode and drops every unconfigured member to zero. Absence-keyed `Record<string, id>` state, submit-time omission, exact-equality pins kept.
6. 🟡 **Missing `member_shares_json` in any one of the eight store/DTO sites** (§2.3 table) is a silent drop.
7. 🟡 **Twin divergence on the undecryptable-member edge** — real, pre-existing; pin it in the parity test rather than pretending it is gone.
8. 🟡 **`n == 1` fast path** (`engine.go:248-253`): shares are a no-op when the model resolves to exactly one credential — one direct cred, or anything that flattens to one. It also **bypasses cooldown** (pre-existing: availability beats cooldown at `n == 1`). The FE must say weights matter only at ≥2 resolved credentials.
9. 🟡 **`pkg/modelscache/copy.go` shallow copy** of the new map = shared mutation + stale cache.
10. 🟢 **No upper bound exists on `CredentialRef.Weight` today** (`selector.go` int prefix sum can overflow at extreme direct-ref weights). The shares ceiling bounds only shares. Flag, do not fix here.
11. 🟢 **Admin-path `scanModels` under `m.mu`** — pre-existing surviving hazard; inherited, not introduced.

---

## 8. Not verified — questions, not findings

- **No build, no test run by anyone.** System Go is 1.22.x/offline; `go.mod` requires 1.26. All arithmetic, tolerances and the σ figures are reasoned, not executed. The developer owns the first real run.
- **RNG-stream bit-identity** is asserted from API semantics (the `Intn` path is byte-untouched), not empirically reproduced.
- **No live data census** — group counts, ref counts, member counts unknown on both hosts. Deploy impact is zero by design (NULL = legacy), so this is sizing only.
- **Bundled `modernc.org/sqlite` version** not confirmed — moot on every required path (no down-runner), relevant only to a voluntary manual down.
- **`credentialConfigSnapshotForIDs` (`store.go:1076`)** not line-read; the undecryptable-member divergence is inferred from the cache `decryptOK` gate vs the precomputed provider map.
- **The 598-case test count** cannot be reconciled without running vitest.
- **`binding.go:117-149`'s exact pick call site** was read by the runtime analyst and cited with lines; confirm against the file before editing (line numbers drift).
- **`pkg/providers/responses*` was not read by design** — a live fix lane owns those files.

---

**Decisions pending: none.** The Emperor's ruling resolves Q1 and moots Q2. Everything above is implementable as written.
