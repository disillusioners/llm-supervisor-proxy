# Credential-Group Internal Shares — Operator Note

> **Status:** implemented on `feature/credential-group-weight` (2026-12-13). Additive, dormant by default.
> **Where to find it:** dashboard → **Credential Groups** tab → edit a group → the **Share** input on each member row.
> **Who this is for:** operators. No engine internals.

---

## 1. What an internal share does

A credential group can split **its own slice of traffic** between its members.

Give every member a share number and the group divides its traffic in that
proportion. Members set to 60 and 40 get 60% and 40% of the group's traffic.

**Worked example — the canonical case.** A model has two credential entries:

| Model credential row | Weight |
|---|---|
| Credential group `pool` | 50 |
| Direct credential `cred-c` | 50 |

With **no** shares set, `pool` counts as 50 × 2 members = 100, so the model is
not 50/50 at all (more on that in §3).

Now set `pool`'s members to **cred-a = 60, cred-b = 40**:

- Model layer: `pool` (50) vs `cred-c` (50) ⇒ the group gets **50%** of the
  model's traffic, `cred-c` gets **50%**.
- Inside the group: 60/40 of that 50% ⇒ **cred-a 30%**, **cred-b 20%**.
- Result across the whole model: **cred-a 30% · cred-b 20% · cred-c 50%**.

```mermaid
---
title: "Two layers: a model's credential weights, then a group's internal split"
---
flowchart TD
    Model["Model request"]
    Group["Credential group pool — weight 50"]
    Direct["Direct credential cred-c — weight 50"]
    MemberA["Member cred-a — share 60"]
    MemberB["Member cred-b — share 40"]
    LeafA["cred-a 30%"]
    LeafB["cred-b 20%"]
    LeafC["cred-c 50%"]

    Model -->|"50%"| Group
    Model -->|"50%"| Direct
    Group -->|"60% of the 50%"| MemberA
    Group -->|"40% of the 50%"| MemberB
    MemberA -->|"30%"| LeafA
    MemberB -->|"20%"| LeafB
    Direct -->|"50%"| LeafC
```

The model form shows this same split as a read-only line on the group row, e.g.
`50 × shares ⇒ cred-a 30% [60/100] · cred-b 20% [40/100] — group total = ref weight`.

---

## 2. What internal shares do NOT do

- **They do not change the model-level weight contract.** The weight you type on
  a model's credential row means exactly what it always meant. Shares never
  alter it.
- **They do not weight the group against itself.** There is no group-level
  weight. Raising or lowering the group row's weight changes how the group
  compares to the *other* rows on the model; the internal split stays the same.
- **They are not percentages of the whole model.** 60/40 splits only that
  group's slice. A group sharing a model with a direct credential still splits
  only the group's own share.
- **They do not touch the model `kind: "group"` lanes.** That is a different,
  older feature (load-balancing a model ID across other *models*). Shares apply
  only to credential groups.

---

## 3. ⚠️ The mode flip — read this before you save

**Setting shares changes the group's total. This is a real traffic change.**

| | What the group is worth on the model |
|---|---|
| **No shares set** (today, unchanged) | weight × number of members |
| **Shares set** | weight × 1 — split internally |

So in the example above: before shares, `pool` (weight 50, 2 members) contributed
**100** against `cred-c`'s 50 — the group was taking ~67% of traffic. After
shares, it contributes **50** against 50 — an even split.

That is the point of the feature (a group becomes a knob you can dial against
its neighbours), but it moves traffic the moment you save. Set shares
deliberately.

**To undo it:** clear all shares (the form has a **Clear all shares** button,
and submitting `{}` always works). Clearing restores the old behaviour exactly.

The group form shows an amber **“Shares active: this group's total share becomes
the model ref weight”** note whenever any share is set, so the state is never
invisible.

---

## 4. The share rules

- **Share 0 = parked.** The member stays configured but receives no traffic.
  Parked members are listed in a WARN in the server log on save.
- **All shares 0 is refused** (400) — a group must send traffic somewhere.
- **Exact cover: all-or-nothing.** If you set any share, *every* member needs
  one. A partial list is refused (400). This is deliberate: "some shares set"
  would make the mode flip (§3) happen silently.
- **Whole numbers, 0 to 1,000,000,000.** Shares are relative, so only the ratio
  matters: 6/4, 60/40 and 600/400 all mean the same split.
- **A group with fewer than two unparked members** behaves like a single
  credential — see §8.

---

## 5. A skipped member does not renormalise the split

Members can be skipped at request time: a credential that cannot be decrypted,
a provider mismatch, or a duplicate already seen earlier in the model's list.

When that happens the remaining shares are **not** rescaled — the group simply
under-delivers its weight, and a WARN is logged. **The WARN is the signal.**

Worked example: `pool` at weight 50 beside `cred-c` at weight 50, members
cred-a 60 / cred-b 40. If **cred-b is skipped**, the model's live basis is
cred-a 30 + cred-c 50 = 80, so the effective traffic becomes
**cred-a 37.5% / cred-c 62.5%** — not the 30/20/50 you configured, and not a
rescaled 37.5/62.5 *inside* the group either. The UI keeps showing the
configured 60/40.

The same is true if a member is de-duplicated because the model also lists that
credential directly.

---

## 6. Saving, clearing, and old clients

| What you send | What happens |
|---|---|
| No `member_shares` key, or `null` | **Preserves** stored shares — an old client can never erase them |
| `{}` (empty object) | **Clears** shares, back to legacy weighting |
| A populated map | Replaces the shares (exact cover required) |

**Editing a shares-enabled group's membership without resending the full share
map is refused (400).** If you add or remove a member (or rename a group from a
client that does not know about shares) while shares are stored, the stored map
no longer covers the members, so the save is refused with an exact-cover error.
That is intentional — fail-closed rather than silently dropping a member to
zero. Fix: resend the complete share map, or clear shares with `{}` first.

**If shares were edited out-of-band** (direct SQL, a restore) and the group now
refuses your edits with an exact-cover 400, clear with `{}` first, then set
fresh shares. A malformed or non-covering stored map degrades to legacy
weighting with a WARN and the group keeps serving.

---

## 7. No restart needed

A share change applies **live**:

- **New conversations** use the new split immediately.
- **Conversations already pinned** to a credential move over when their pin
  expires (**within 30 minutes**), when that credential cools down, or when it
  is removed (e.g. parked at share 0).

---

## 8. The one-credential case

If a model resolves to a **single** credential, that credential serves directly
and the weight/shares machinery is inert — a pre-existing behaviour (it also
bypasses cooldown). A shares group with only **one unparked member** collapses
to that single credential, so its share number has no effect.

Weights and shares only matter when a model resolves to **two or more**
credentials.

---

## 9. Quick reference

| Question | Answer |
|---|---|
| Does setting shares move traffic? | Yes — the group's total becomes its weight instead of weight × members (§3) |
| Can I undo it? | Yes — clear all shares (`{}`); behaviour returns exactly to legacy |
| What does share 0 do? | Parks the member: configured, no traffic |
| Can I set shares for some members only? | No — exact cover, all-or-nothing |
| Can shares total anything? | Any integer ratio with total > 0; each share 0…1e9 |
| Restart required? | No — live; pinned conversations move within 30 minutes |
| Does a legacy group change? | No — a group with no shares behaves exactly as before |
| Where do I see the effective split? | The model form shows a read-only distribution line on the group row |
