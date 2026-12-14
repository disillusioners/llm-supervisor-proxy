import { useState } from 'preact/hooks';
import type { Model } from '../../types';
import { normalizeApiType } from '../../utils/apiType';
import { buildKindIndex, splitGroupsByLane } from './groupLane';

interface FallbackChainEditorProps {
  value: string[];
  onChange: (next: string[]) => void;
  models: Model[];
}

function acceptedModelIds(models: Model[]): string[] {
  const safeModels = Array.isArray(models) ? models : [];
  const kindIndex = buildKindIndex({ models: safeModels });
  const groupRows = safeModels.filter((m) => m.kind === 'group');
  const split = splitGroupsByLane(groupRows, kindIndex);
  const acceptedGroupIds = new Set([...split.chat, ...split.unknown].map((m) => m.id));
  return safeModels
    .filter((m) => {
      const kind = m.kind ?? '';
      if (kind === 'group') return acceptedGroupIds.has(m.id);
      return kind === '' || kind === 'chat';
    })
    .map((m) => m.id);
}

export function FallbackChainEditor({ value, onChange, models }: FallbackChainEditorProps) {
  const [selected, setSelected] = useState<string>('');

  const safeModels = Array.isArray(models) ? models : [];
  const acceptedIds = acceptedModelIds(safeModels);
  const modelById = new Map(safeModels.map((m) => [m.id, m]));
  const isKnownRow = (id: string) => safeModels.some((m) => m.id === id);

  const availableToAdd = acceptedIds.filter((id) => !value.includes(id));

  const handleAdd = () => {
    if (!selected) return;
    if (value.includes(selected)) {
      setSelected('');
      return;
    }
    onChange([...value, selected]);
    setSelected('');
  };

  const handleRemove = (index: number) => {
    onChange(value.filter((_, i) => i !== index));
  };

  const handleMove = (index: number, delta: number) => {
    const target = index + delta;
    if (target < 0 || target >= value.length) return;
    const next = [...value];
    const moved = next.splice(index, 1)[0];
    next.splice(target, 0, moved);
    onChange(next);
  };

  return (
    <div data-testid="fallback-chain" class="space-y-2">
      <div data-testid="fallback-chain-editor">
        {value.length === 0 ? (
          <p class="text-gray-500 text-xs mb-2" data-testid="fallback-chain-empty">
            No fallbacks
          </p>
        ) : (
          <ul class="space-y-1 mb-2">
            {value.map((id, index) => {
              const known = isKnownRow(id);
              const model = modelById.get(id);
              const label = model ? `${model.id}${model.name && model.name !== model.id ? ` (${model.name})` : ''}` : id;
              return (
                <li
                  key={`${id}-${index}`}
                  class="flex items-center gap-2 bg-gray-900/40 border border-gray-700 rounded-md p-2"
                  data-testid={`fallback-chain-row-${index}`}
                >
                  <span class="flex-1 text-sm text-white truncate">
                    {label}
                  </span>
                  {/* Dual-wire (P4, wi-2ff031d4): the LANDED row's own wire —
                      a fallback hop runs on whichever row it lands on, so the
                      hop's wire is THAT row's api_type. Shown only where
                      api_type applies (kind chat / absent): image-gen /
                      decision / group rows reject any non-empty api_type
                      (ValidateAPIType kind guard), so a badge there would be
                      a lie — a group hop's wire comes from its member rows. */}
                  {model && (model.kind === undefined || model.kind === 'chat') && (
                    <span
                      class="text-xs font-mono bg-gray-800 text-gray-300 border border-gray-600 px-1.5 py-0.5 rounded"
                      data-testid="chain-picker-wire-badge"
                      title="upstream wire of this row — applies on every leg"
                      aria-label="upstream wire of this row — applies on every leg"
                    >
                      {normalizeApiType(model.api_type)}
                    </span>
                  )}
                  {!known && (
                    <span
                      class="text-xs text-yellow-400"
                      data-testid={`fallback-chain-unknown-${index}`}
                    >
                      unknown model
                    </span>
                  )}
                  <button
                    type="button"
                    onClick={() => handleMove(index, -1)}
                    disabled={index === 0}
                    aria-label={`Move fallback ${index + 1} up`}
                    data-testid={`fallback-chain-up-${index}`}
                    class="text-gray-400 hover:text-blue-400 transition-colors p-1 rounded disabled:opacity-30"
                  >
                    ↑
                  </button>
                  <button
                    type="button"
                    onClick={() => handleMove(index, 1)}
                    disabled={index === value.length - 1}
                    aria-label={`Move fallback ${index + 1} down`}
                    data-testid={`fallback-chain-down-${index}`}
                    class="text-gray-400 hover:text-blue-400 transition-colors p-1 rounded disabled:opacity-30"
                  >
                    ↓
                  </button>
                  <button
                    type="button"
                    onClick={() => handleRemove(index)}
                    aria-label={`Remove fallback ${index + 1}`}
                    data-testid={`fallback-chain-remove-${index}`}
                    class="text-gray-400 hover:text-red-400 transition-colors p-1 rounded"
                  >
                    ✕
                  </button>
                </li>
              );
            })}
          </ul>
        )}

        {safeModels.length > 0 && (
        <div class="flex items-center gap-2">
          <select
            value={selected}
            onChange={(e) => setSelected((e.target as HTMLSelectElement).value)}
            data-testid="fallback-chain-select"
            class="flex-1 px-2 py-1.5 bg-gray-700 border border-gray-600 rounded-md text-white text-sm focus:outline-none focus:ring-2 focus:ring-blue-500 focus:border-transparent"
          >
            <option value="">Select a model</option>
            {availableToAdd.map((id) => {
              const m = modelById.get(id);
              return (
                <option key={id} value={id}>
                  {m ? `${m.id}${m.name && m.name !== m.id ? ` - ${m.name}` : ''}` : id}
                </option>
              );
            })}
          </select>
          <button
            type="button"
            onClick={handleAdd}
            disabled={!selected}
            data-testid="fallback-chain-add"
            class="text-xs text-blue-400 hover:text-blue-300 transition-colors disabled:opacity-40"
          >
            + Add
          </button>
        </div>
        )}
      </div>
    </div>
  );
}
