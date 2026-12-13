import { useState } from 'preact/hooks';
import type { Credential, CredentialGroup } from '../../types';
import { useProviders } from '../../hooks/useApi';
import {
  CredentialGroupMemberPicker,
  MAX_GROUP_MEMBERS,
} from './CredentialGroupMemberPicker';

// credential-groups commission (2026-11-16) — the credential-group
// form. Mirrors CredentialForm (CredentialsTab): ID / Name / Provider
// plus the ordered member picker. There is NO base_url field — a group
// is a bundle of EXISTING credentials and each member carries its own
// base_url.
//
// The submit-time guards mirror the backend (defense in depth): ID and
// name are required, at least one member, no duplicate member, every
// member must exist, and every member must be a credential of the
// group's provider. The share guards mirror the server's exact-cover
// contract (all-or-nothing, integer 0..1e9, sum > 0): if ANY share is
// filled, EVERY filled member must have one, else the save is refused.
// Omitting member_shares from the payload PRESERVES stored shares — but
// omission is sent ONLY when the server holds no stored shares: blanking
// every input while stored shares exist sends `member_shares: {}` (the
// explicit clear, behind a visible pre-save note), and the clear
// affordance stays visible while stored shares exist (gated on SERVER
// state via initialData, never on the blankable local inputs).

interface CredentialGroupFormProps {
  mode: 'add' | 'edit';
  initialData?: CredentialGroup;
  /** Every known credential — used for the member picker + validation. */
  credentials: Credential[];
  onSave: (data: {
    id: string;
    name: string;
    provider: string;
    members: string[];
    // Optional on PURPOSE: the key is OMITTED (legacy 4-key payload
    // {id,name,provider,members}) when no share is filled AND the server
    // holds no stored shares (omission on the wire = PRESERVE stored
    // shares). The deliberate clear affordance AND a full blank-out while
    // stored shares exist send `member_shares: {}` (explicit clear).
    member_shares?: Record<string, number>;
  }) => Promise<void>;
  onCancel: () => void;
  saving: boolean;
}

const MAX_SHARE = 1_000_000_000;

export function CredentialGroupForm({
  mode,
  initialData,
  credentials,
  onSave,
  onCancel,
  saving,
}: CredentialGroupFormProps) {
  const [id, setId] = useState(initialData?.id || '');
  const [name, setName] = useState(initialData?.name || '');
  const [provider, setProvider] = useState(initialData?.provider || 'openai');
  const [members, setMembers] = useState<string[]>(initialData?.members ? [...initialData.members] : []);
  // Internal shares state — keyed by CREDENTIAL ID, never index-parallel
  // (the picker reorders by index; an index-parallel array silently
  // desyncs on a reorder). A key ABSENT = no share (empty input); a key
  // present with 0 = a real configured "parked" value. Seeded from the
  // stored group's shares; never seeded with zeros.
  const [shares, setShares] = useState<Record<string, number>>(
    initialData?.member_shares ?? {},
  );
  const [error, setError] = useState<string | null>(null);

  // SERVER state — the shares the group holds in the store RIGHT NOW
  // (seeded into the local `shares` state above). The clear affordance
  // must NEVER disappear while these exist: blanking an input deletes a
  // LOCAL key (handleShareChange), and a local-only gate hid the button
  // exactly when a full blank-out made the explicit clear most needed —
  // the save then omitted member_shares and the server PRESERVED the
  // stored map (silent no-op with a success banner, or a 400
  // exact-cover error with no visible remedy).
  const hasStoredShares =
    !!initialData?.member_shares &&
    Object.keys(initialData.member_shares).length > 0;

  // Provider vocabulary — the single source of truth (useProviders).
  const { providers } = useProviders();

  // Picker callback (keyed by credential id). An empty raw string
  // DELETES the key (absence, not a typed 0); anything else is stored
  // as a number and validated at submit — never silently coerced.
  const handleShareChange = (credentialId: string, raw: string) => {
    if (!credentialId) return;
    setShares((prev) => {
      const next = { ...prev };
      if (raw === '') {
        delete next[credentialId];
      } else {
        const parsed = Number(raw);
        // NaN is the DELIBERATE invalid sentinel: unparseable input must surface at submit-time validation, never coerce.
        next[credentialId] = Number.isFinite(parsed) ? parsed : NaN;
      }
      return next;
    });
  };

  // The base (legacy) submit guards, shared by the save and the
  // deliberate clear path. Returns null and sets the error on refusal.
  const validateBase = (): {
    id: string;
    name: string;
    provider: string;
    members: string[];
  } | null => {
    const trimmedId = id.trim();
    const trimmedName = name.trim();

    if (!trimmedId) {
      setError('Credential group ID is required');
      return null;
    }
    if (!trimmedName) {
      setError('Credential group name is required');
      return null;
    }
    // Unfilled rows ('') are dropped before validation.
    const filled = members.filter((m) => m !== '');
    if (filled.length === 0) {
      setError('Add at least one member credential');
      return null;
    }
    if (filled.length > MAX_GROUP_MEMBERS) {
      setError(`A credential group can hold at most ${MAX_GROUP_MEMBERS} members`);
      return null;
    }
    const seen = new Set<string>();
    for (const memberId of filled) {
      if (seen.has(memberId)) {
        setError(`Member ${memberId} is listed more than once`);
        return null;
      }
      seen.add(memberId);
      const cred = credentials.find((c) => c.id === memberId);
      if (!cred) {
        setError(`Member ${memberId} does not exist`);
        return null;
      }
      if (cred.provider.toLowerCase() !== provider.toLowerCase()) {
        setError(`Member ${memberId} is not a ${provider} credential`);
        return null;
      }
    }
    return { id: trimmedId, name: trimmedName, provider, members: filled };
  };

  // Client mirror of the server's exact-cover share contract
  // (ErrCredentialGroupSharesInvalid → 400). Only members of the CURRENT
  // list participate: stale keys (a removed or re-pointed row) are
  // dropped here, never sent. Sentinel convention mirrors validateBase:
  // null = REFUSED (the save must not proceed), undefined = NO share is
  // filled — the legacy path and the payload must omit the key entirely.
  const validateShares = (
    filled: string[],
  ): Record<string, number> | null | undefined => {
    const configured = filled.filter((memberId) =>
      Object.prototype.hasOwnProperty.call(shares, memberId),
    );
    if (configured.length === 0) {
      return undefined;
    }
    // Exact cover: every filled member must have a share.
    for (const memberId of filled) {
      if (!Object.prototype.hasOwnProperty.call(shares, memberId)) {
        setError(
          `Member ${memberId} is missing a share — save is refused unless every filled member has a share (shares must cover exactly the current members)`,
        );
        return null;
      }
    }
    const out: Record<string, number> = {};
    let sum = 0;
    for (const memberId of filled) {
      const share = shares[memberId];
      if (!Number.isInteger(share)) {
        setError(
          `credential group share for member "${memberId}" must be a whole number, ${
            Number.isFinite(share) ? `got ${share}` : 'got an invalid number'
          }`,
        );
        return null;
      }
      if (share < 0) {
        setError(
          `credential group share for member "${memberId}" must be >= 0, got ${share}`,
        );
        return null;
      }
      if (share > MAX_SHARE) {
        setError(
          `credential group share for member "${memberId}" must be <= ${MAX_SHARE}, got ${share}`,
        );
        return null;
      }
      out[memberId] = share;
      sum += share;
    }
    if (sum <= 0) {
      setError('Set at least one share above 0, or clear all shares');
      return null;
    }
    return out;
  };

  const handleSubmit = async (e: Event) => {
    e.preventDefault();
    const base = validateBase();
    if (!base) return;
    const memberShares = validateShares(base.members);
    if (memberShares === null) return; // share validation refused

    // Payload branch table:
    // - POPULATED: ≥1 share key among filled members, validated above
    //   (exact cover, integer 0..1e9, Σ > 0) → sent as-is.
    // - {} (explicit clear): the deliberate clear affordance fired
    //   (handleClearShares), OR every input blanked while the SERVER
    //   held stored shares — omission would PRESERVE them (silent no-op
    //   with a success banner; the Clear-all-shares button below always
    //   offers the {} clear, so the remedy is always visible).
    // - OMITTED: no share keys AND no stored server shares (create mode
    //   / legacy group) → the legacy 4-key payload {id,name,provider,members}.
    const allBlankOverStoredShares = memberShares === undefined && hasStoredShares;
    setError(null);
    try {
      await onSave({
        ...base,
        ...(memberShares !== undefined
          ? { member_shares: memberShares }
          : allBlankOverStoredShares
            ? { member_shares: {} }
            : {}),
      });
    } catch (e) {
      // The tab surfaces the failure in its status banner AND rethrows so
      // the form can react. Here the typed shares already match what the
      // operator sees (nothing optimistic to revert) — the error only
      // needs naming in-form.
      setError(e instanceof Error ? e.message : 'Failed to save credential group');
    }
  };

  // The deliberate CLEAR affordance: omission preserves stored shares,
  // so clearing a shares group needs the explicit `{}` payload. Shares
  // validation is skipped (nothing to validate); the base guards still
  // apply because this saves the group. The local clear commits ONLY
  // after the save succeeds — a failed save must leave the form showing
  // the shares the server still holds.
  const handleClearShares = async () => {
    const base = validateBase();
    if (!base) return;
    setError(null);
    try {
      await onSave({ ...base, member_shares: {} });
      // Commit after success: on a server refusal the stored shares
      // survive (omission = preserve), so clearing `shares` before the
      // save would show "no shares" while the server still holds the old
      // split — and a following plain save would omit the key and
      // silently preserve them.
      setShares({});
    } catch (e) {
      // The failure is unambiguous in-form: the pre-clear shares stay
      // displayed (they are what the server still stores).
      setError(e instanceof Error ? e.message : 'Failed to save credential group');
    }
  };

  return (
    <div class="bg-gray-800 rounded-lg border border-gray-700 p-6">
      <h3 class="text-lg font-semibold text-white mb-4">
        {mode === 'add' ? 'Add Credential Group' : 'Edit Credential Group'}
      </h3>
      <form onSubmit={handleSubmit} class="space-y-4">
        <div>
          <label class="block text-sm font-medium text-gray-300 mb-1">Credential group ID</label>
          <input
            type="text"
            value={id}
            onInput={(e) => setId((e.target as HTMLInputElement).value)}
            disabled={mode === 'edit'}
            required
            data-testid="credential-group-id-input"
            class={`w-full px-3 py-2 bg-gray-700 border border-gray-600 rounded-md text-white placeholder-gray-400 focus:outline-none focus:ring-2 focus:ring-blue-500 focus:border-transparent ${mode === 'edit' ? 'opacity-60 cursor-not-allowed' : ''}`}
            placeholder="e.g., openai-pool"
          />
          {mode === 'edit' && <p class="text-xs text-gray-500 mt-1">ID cannot be changed</p>}
        </div>

        <div>
          <label class="block text-sm font-medium text-gray-300 mb-1">Name</label>
          <input
            type="text"
            value={name}
            onInput={(e) => setName((e.target as HTMLInputElement).value)}
            required
            data-testid="credential-group-name-input"
            class="w-full px-3 py-2 bg-gray-700 border border-gray-600 rounded-md text-white placeholder-gray-400 focus:outline-none focus:ring-2 focus:ring-blue-500 focus:border-transparent"
            placeholder="e.g., OpenAI Pool"
          />
        </div>

        <div>
          <label class="block text-sm font-medium text-gray-300 mb-1">Provider</label>
          <select
            value={provider}
            onChange={(e) => setProvider((e.target as HTMLSelectElement).value)}
            required
            data-testid="credential-group-provider-select"
            class="w-full px-3 py-2 bg-gray-700 border border-gray-600 rounded-md text-white focus:outline-none focus:ring-2 focus:ring-blue-500 focus:border-transparent"
          >
            {providers.map((p) => (
              <option key={p.type} value={p.type}>
                {p.name}
              </option>
            ))}
          </select>
          <p class="text-xs text-gray-500 mt-1">
            Every member must be a credential of this provider.
          </p>
        </div>

        <CredentialGroupMemberPicker
          provider={provider}
          credentials={credentials}
          members={members}
          onChange={setMembers}
          shares={shares}
          onShareChange={handleShareChange}
        />

        {Object.keys(shares).length > 0 && (
          <p
            class="text-xs text-amber-300 bg-amber-900/20 border border-amber-800/60 rounded-md p-2"
            data-testid="credential-group-shares-mode-note"
          >
            Shares active: this group's total share becomes the model ref weight
            (was ref × N). A member set to 0 is parked.
          </p>
        )}

        {hasStoredShares && Object.keys(shares).length === 0 && (
          <p
            class="text-xs text-amber-300 bg-amber-900/20 border border-amber-800/60 rounded-md p-2"
            data-testid="credential-group-shares-clear-note"
          >
            All share inputs are blank: saving will send member_shares {'{}'} and CLEAR the stored shares (legacy ref × N weighting returns).
          </p>
        )}

        {(Object.keys(shares).length > 0 || hasStoredShares) && (
          <button
            type="button"
            onClick={handleClearShares}
            disabled={saving}
            data-testid="credential-group-shares-clear"
            class="text-xs text-gray-400 hover:text-red-300 transition-colors disabled:opacity-50"
          >
            Clear all shares (save with none — restores legacy ref × N)
          </button>
        )}

        <div class="text-xs text-gray-500 space-y-1">
          <p>
            Shares split this group's traffic between its members in proportion
            to each member's share; the group as a whole still counts as exactly
            the model ref weight. Shares are all-or-nothing: the save is refused
            unless every filled member has a share (exact cover), each share is
            a whole number 0..1000000000, and at least one share must be above 0
            — a share of 0 parks that member.
          </p>
          <p>
            Note: weights and shares matter only when a model resolves to &gt;=2
            credentials; a single resolved credential also bypasses cooldown —
            and a shares group with only ONE unparked member collapses to that
            single credential.
          </p>
          <p>
            A skipped/deduped member means the aggregate lands below the group's
            weight (the WARN is the signal).
          </p>
          <p>
            Shares can also be edited out-of-band (direct SQL); the
            Clear-all-shares button below always offers the {'{}'} clear, and
            the ≤60s reconcile heals out-of-band edits with a WARN.
          </p>
          <p>
            No restart: new conversations use the new split immediately; pinned
            conversations move within 30 minutes.
          </p>
        </div>

        {error && (
          <p class="text-red-400 text-sm" data-testid="credential-group-form-error">
            {error}
          </p>
        )}

        <div class="flex gap-3 pt-2">
          <button
            type="submit"
            disabled={saving}
            data-testid="credential-group-submit"
            class="flex-1 px-4 py-2.5 bg-blue-600 hover:bg-blue-500 text-white rounded-lg transition-colors font-medium disabled:opacity-50"
          >
            {saving ? 'Saving...' : mode === 'add' ? 'Add Credential Group' : 'Save Changes'}
          </button>
          <button
            type="button"
            onClick={onCancel}
            class="flex-1 px-4 py-2.5 bg-gray-700 hover:bg-gray-600 text-white rounded-lg transition-colors font-medium border border-gray-600"
          >
            Cancel
          </button>
        </div>
      </form>
    </div>
  );
}
