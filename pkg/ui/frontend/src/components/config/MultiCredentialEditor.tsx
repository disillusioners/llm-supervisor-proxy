import type { Credential, CredentialRef, CredentialGroup } from '../../types';

interface MultiCredentialEditorProps {
  credentials: CredentialRef[];
  availableCredentials: Credential[];
  availableGroups?: CredentialGroup[];
  loading: boolean;
  onChange(next: CredentialRef[]): void;
  onNavigateToCredentials?: () => void;
}

const MAX_CREDENTIALS = 16;

// Display-only share-percentage formatter for the distribution readout.
// INVARIANT: a member with a NON-ZERO share must NEVER render as `0%`.
// The percent is the member's RAW slice of the group split (s/Σ), NOT
// the effective weight slice (weight × s/Σ) — the effective slice
// rounds to a false `0%` at small ref weights (W_ref=1, 60/40 ⇒ `1%`/
// `0%`) while the selector's float path routes proportionally. One-
// decimal display precision; a positive share below it (e.g. S_i=1,
// Σ=1e9) renders the floor form `<0.1%` instead of rounding to zero.
// Parked members (s=0) keep `0%` — the caller appends `(parked)`.
const formatSharePct = (s: number, total: number): string => {
  if (s === 0) return '0%';
  const rounded = Math.round((s / total) * 1000) / 10;
  if (rounded === 0) return '<0.1%';
  return `${rounded}%`;
};

/**
 * Editor for a model's weighted, ordered list of same-provider credentials
 * (Phase 4: multi-credential load balancing). The first row is the primary
 * credential. All entries must share a provider.
 */
export function MultiCredentialEditor({
  credentials,
  availableCredentials,
  availableGroups = [],
  loading,
  onChange,
  onNavigateToCredentials,
}: MultiCredentialEditorProps) {
  const groupIds = new Set(availableGroups.map((g) => g.id));

  const handleCredentialChange = (index: number, value: string) => {
    const isGroup = groupIds.has(value);
    const next = credentials.map((row, i) =>
      i === index
        ? {
            ...row,
            credential_id: isGroup ? '' : value,
            group_id: isGroup ? value : undefined,
            // Default weight to 1 when the user picks a credential on a fresh row.
            weight: row.weight && row.weight > 0 ? row.weight : 1,
          }
        : row,
    );
    onChange(next);
  };

  const handleWeightChange = (index: number, raw: string) => {
    // Allow empty in-flight; clamp on blur / submit. Keep the row's
    // existing credential_id so the user can correct the number.
    const parsed = parseInt(raw, 10);
    const weight = Number.isFinite(parsed) ? parsed : 0;
    const next = credentials.map((row, i) =>
      i === index ? { ...row, weight } : row,
    );
    onChange(next);
  };

  const handleAdd = () => {
    if (credentials.length >= MAX_CREDENTIALS) return;
    onChange([
      ...credentials,
      { credential_id: '', weight: 1, position: credentials.length },
    ]);
  };

  const handleRemove = (index: number) => {
    if (credentials.length <= 1) return;
    const next = credentials.filter((_, i) => i !== index);
    onChange(next);
  };

  // Row 0 defines the required provider for all other rows.
  const primaryRef = credentials[0];
  const primaryGroup = primaryRef?.group_id
    ? availableGroups.find((g) => g.id === primaryRef.group_id)
    : undefined;
  const primaryCred = !primaryRef?.group_id
    ? availableCredentials.find((c) => c.id === primaryRef?.credential_id)
    : undefined;
  const primaryProvider = primaryGroup?.provider ?? primaryCred?.provider;

  const isOptionDisabled = (
    rowIndex: number,
    credId: string,
    credProvider: string,
  ): { disabled: boolean; title?: string } => {
    // Already selected on another row → disabled (duplicate prevention).
    const usedElsewhere = credentials.some(
      (row, i) => i !== rowIndex && row.credential_id === credId,
    );
    if (usedElsewhere) {
      return { disabled: true, title: 'Already selected in another row' };
    }
    // After row 0 is set, mixed-provider rows are not allowed.
    if (
      rowIndex > 0 &&
      primaryProvider &&
      credProvider &&
      credProvider.toLowerCase() !== primaryProvider.toLowerCase()
    ) {
      return {
        disabled: true,
        title: 'All credentials must share the same provider',
      };
    }
    return { disabled: false };
  };

  const isGroupOptionDisabled = (
    rowIndex: number,
    group: CredentialGroup,
  ): { disabled: boolean; title?: string } => {
    const usedElsewhere = credentials.some(
      (row, i) => i !== rowIndex && row.group_id === group.id,
    );
    if (usedElsewhere) {
      return { disabled: true, title: 'Already selected in another row' };
    }
    if (
      rowIndex > 0 &&
      primaryProvider &&
      group.provider &&
      group.provider.toLowerCase() !== primaryProvider.toLowerCase()
    ) {
      return {
        disabled: true,
        title: 'All credentials must share the same provider',
      };
    }
    return { disabled: false };
  };

  return (
    <div>
      <div class="flex items-center justify-between mb-1">
        <label class="block text-sm font-medium text-gray-300">Credentials</label>
        {onNavigateToCredentials && (
          <button
            type="button"
            onClick={onNavigateToCredentials}
            class="text-xs text-blue-400 hover:text-blue-300 transition-colors"
          >
            Manage Credentials
          </button>
        )}
      </div>
      <p class="text-xs text-gray-400 mb-2">
        Add up to {MAX_CREDENTIALS} same-provider credentials. Higher weight = more requests routed to that credential. The first row is the primary credential.
      </p>

      {loading ? (
        <div class="w-full px-3 py-2 bg-gray-700 border border-gray-600 rounded-md text-gray-400 text-sm">
          Loading credentials...
        </div>
      ) : (
        <div class="space-y-2">
          {credentials.map((row, index) => {
            // Effective internal-split readout (display-only). Computed
            // inline from (row.weight, availableGroups) — no new fetch,
            // no new prop, no hooks. Renders NOTHING when the group has
            // no shares (byte-identical UI for legacy groups).
            const refGroup = row.group_id
              ? availableGroups.find((g) => g.id === row.group_id)
              : undefined;
            const shareEntries = refGroup?.member_shares
              ? Object.entries(refGroup.member_shares)
              : [];
            const shareTotal = shareEntries.reduce(
              (sum, [, s]) => sum + (Number.isFinite(s) ? s : 0),
              0,
            );
            const weight = Number.isFinite(row.weight) ? row.weight : 0;
            return (
              <div key={index}>
                <div
                  class="flex items-center gap-2 bg-gray-900/40 border border-gray-700 rounded-md p-2"
                >
              <div class="flex-1">
                <div class="flex items-center gap-2 mb-0.5">
                  <label class="block text-[10px] uppercase tracking-wide text-gray-500">
                    {index === 0 ? 'Primary' : `Credential ${index + 1}`}
                  </label>
                  {(row.credential_id || row.group_id) &&
                    groupIds.has((row.credential_id || row.group_id) as string) && (
                      <span
                        data-testid="credential-group-ref-badge"
                        class="text-[10px] px-1.5 py-0.5 rounded bg-indigo-900/50 text-indigo-300 border border-indigo-700"
                      >
                        🗂️ Credential group
                      </span>
                    )}
                </div>
                <select
                  value={row.credential_id || row.group_id || ''}
                  onChange={(e) =>
                    handleCredentialChange(
                      index,
                      (e.target as HTMLSelectElement).value,
                    )
                  }
                  data-testid={`credential-select-${index}`}
                  class="w-full px-2 py-1.5 bg-gray-700 border border-gray-600 rounded-md text-white text-sm focus:outline-none focus:ring-2 focus:ring-blue-500 focus:border-transparent"
                >
                  <option value="">Select a credential</option>
                  {availableCredentials.map((cred) => {
                    const state = isOptionDisabled(
                      index,
                      cred.id,
                      cred.provider,
                    );
                    return (
                      <option
                        key={cred.id}
                        value={cred.id}
                        disabled={state.disabled}
                        title={state.title}
                      >
                        {cred.id} ({cred.provider || 'unknown'})
                      </option>
                    );
                  })}
                  {availableGroups.map((group) => {
                    const state = isGroupOptionDisabled(index, group);
                    return (
                      <option
                        key={`group-${group.id}`}
                        value={group.id}
                        disabled={state.disabled}
                        title={state.title}
                      >
                        🗂️ {group.name} ({group.provider})
                      </option>
                    );
                  })}
                </select>
              </div>
              <div class="w-20">
                <label class="block text-[10px] uppercase tracking-wide text-gray-500 mb-0.5">
                  Weight
                </label>
                <input
                  type="number"
                  min={1}
                  step={1}
                  aria-label={`Credential ${index + 1} weight`}
                  data-testid={`credential-weight-input-${index}`}
                  value={Number.isFinite(row.weight) ? row.weight : ''}
                  onInput={(e) =>
                    handleWeightChange(
                      index,
                      (e.target as HTMLInputElement).value,
                    )
                  }
                  class="w-full px-2 py-1.5 bg-gray-700 border border-gray-600 rounded-md text-white text-sm focus:outline-none focus:ring-2 focus:ring-blue-500 focus:border-transparent"
                  placeholder="1"
                />
              </div>
              <button
                type="button"
                onClick={() => handleRemove(index)}
                disabled={credentials.length <= 1}
                class="self-start mt-5 px-2 py-1.5 text-gray-400 hover:text-red-400 disabled:text-gray-600 disabled:cursor-not-allowed transition-colors"
                title={
                  credentials.length <= 1
                    ? 'At least one credential row is required'
                    : 'Remove credential'
                }
                aria-label="Remove credential"
              >
                <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M6 18L18 6M6 6l12 12" />
                </svg>
              </button>
                </div>
                {refGroup && shareEntries.length > 0 && shareTotal > 0 && (
                  <p
                    data-testid={`credential-row-group-distribution-${index}`}
                    class="text-[10px] text-gray-400 mt-1"
                  >
                    {`${weight} × shares ⇒ ${shareEntries
                      .map(([id, s]) => {
                        const pct = formatSharePct(s, shareTotal);
                        return `${id} ${pct}${
                          s === 0 ? ' (parked)' : ''
                        } [${s}/${shareTotal}]`;
                      })
                      .join(' · ')} — group total = ref weight`}
                  </p>
                )}
              </div>
            );
          })}

          {(() => {
            const overlapHints: { credId: string; groupName: string }[] = [];
            const seen = new Set<string>();
            credentials.forEach((row, rowIndex) => {
              if (!row.credential_id) return;
              credentials.forEach((otherRow, otherIndex) => {
                if (otherIndex === rowIndex) return;
                if (!otherRow.group_id) return;
                const g = availableGroups.find(
                  (gr) => gr.id === otherRow.group_id,
                );
                if (g && g.members.includes(row.credential_id)) {
                  const key = row.credential_id + '|' + g.name;
                  if (seen.has(key)) return;
                  seen.add(key);
                  overlapHints.push({
                    credId: row.credential_id,
                    groupName: g.name,
                  });
                }
              });
            });
            if (overlapHints.length === 0) return null;
            return overlapHints.map((h, i) => (
              <p
                key={i}
                class="text-xs text-yellow-400 mt-1"
                data-testid="credential-group-member-overlap-warn"
              >
                Credential {h.credId} is already included via credential group {h.groupName}
              </p>
            ));
          })()}

          <button
            type="button"
            onClick={handleAdd}
            disabled={credentials.length >= MAX_CREDENTIALS}
            class="text-xs text-blue-400 hover:text-blue-300 disabled:text-gray-600 disabled:cursor-not-allowed transition-colors"
          >
            + Add credential
          </button>
        </div>
      )}

      {availableCredentials.length === 0 && !loading && (
        <p class="text-xs text-gray-400 mt-2">
          No credentials found.
          {onNavigateToCredentials && (
            <button
              type="button"
              onClick={onNavigateToCredentials}
              class="text-blue-400 hover:text-blue-300 ml-1"
            >
              Add a credential
            </button>
          )}
        </p>
      )}
    </div>
  );
}
