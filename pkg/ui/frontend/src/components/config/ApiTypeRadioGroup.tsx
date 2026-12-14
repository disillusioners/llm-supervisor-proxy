import type { ApiType } from '../../types';

/**
 * Protocol selector for a model's upstream wire (`api_type`) — a MODEL-LEVEL
 * property: the wire applies to this row on EVERY leg — the primary upstream
 * and the secondary model share it (the secondary leg inherits the row's
 * api_type; a fallback hop uses the LANDED row's own api_type).
 * Default: 'chat_completions'.
 *
 * Test-id scheme (fixed): the group container is `${testIdPrefix}-group`; each
 * option is `api-type-<value>` with snake_case `_` → `-` (e.g.
 * `api-type-chat-completions`, `api-type-responses`). The option ids are
 * intentionally prefix-independent — a future mount that needs distinct option
 * ids must derive them from `testIdPrefix` instead of duplicating the literals.
 */
export interface ApiTypeRadioGroupProps {
  name: string;
  value: ApiType;
  legend: string;
  options: { value: ApiType; label: string; helper: string }[];
  onChange: (value: ApiType) => void;
  testIdPrefix: string;
}

// Render a helper string that may contain **bold** spans (e.g. "**Default**").
function renderHelper(text: string) {
  const parts = text.split(/(\*\*[^*]+\*\*)/g);
  return parts.map((part, i) => {
    const m = part.match(/^\*\*(.+)\*\*$/);
    if (m) {
      return <strong key={i}>{m[1]}</strong>;
    }
    return <span key={i}>{part}</span>;
  });
}

export function ApiTypeRadioGroup({
  name,
  value,
  legend,
  options,
  onChange,
  testIdPrefix,
}: ApiTypeRadioGroupProps) {
  const groupId = `${testIdPrefix}-group`;
  return (
    <fieldset class="bg-gray-800/50 rounded-md p-4 space-y-3 border border-gray-600/50" data-testid={groupId}>
      <legend class="block text-sm font-medium text-gray-300 mb-1">{legend}</legend>
      {options.map((opt) => {
        const optionTestId = `api-type-${opt.value.replace(/_/g, '-')}`;
        const helperId = `${optionTestId}-helper`;
        return (
          <div key={opt.value}>
            <label class="block">
              <input
                type="radio"
                name={name}
                value={opt.value}
                checked={value === opt.value}
                onChange={() => onChange(opt.value)}
                data-testid={optionTestId}
                aria-describedby={helperId}
                class="mr-2 w-4 h-4 border-gray-600 bg-gray-700 focus:ring-2 focus:ring-purple-500 focus:ring-offset-gray-800"
              />
              <span class="text-sm text-gray-300">{opt.label}</span>
            </label>
            <p id={helperId} class="text-xs text-gray-400 mt-1">{renderHelper(opt.helper)}</p>
          </div>
        );
      })}
    </fieldset>
  );
}
