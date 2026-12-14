import { useState, useEffect, useRef } from 'preact/hooks';
import type { Model, InternalProvider, CredentialRef, ApiType } from '../../types';
import { escapeHtml } from '../../utils/helpers';
import { normalizeApiType } from '../../utils/apiType';
import { ModelForm } from './ModelForm';

interface ModelsTabProps {
  models: Model[];
  onAddModel: (model: Omit<Model, 'id'> & { id: string }) => Promise<void>;
  onUpdateModel: (id: string, updates: Partial<Model>) => Promise<void>;
  onDeleteModel: (id: string) => Promise<void>;
  onToggleModel: (model: Model) => Promise<void>;
  // Copy action (copy-model commission): clones a chat model under a NEW
  // id via POST /fe/api/models/{id}/copy. The BE owns the clone
  // semantics — the copy is DORMANT (enabled=false) — so the FE only
  // has to call it and report the outcome. Required (not optional) so
  // the Copy row action can never silently go missing.
  onCopyModel: (sourceId: string, newId: string) => Promise<void>;
  status: { type: 'success' | 'error'; message: string } | null;
  setStatus: (status: { type: 'success' | 'error'; message: string } | null) => void;
  onNavigateToCredentials?: () => void;
  // One-click wrap (load-balance-groups / Am30): opens the Group tab's
  // add-form pre-filled for the chat model (single member + shadow
  // claim). Optional so existing call sites/tests stay unchanged.
  onWrapAsGroup?: (model: Model) => void;
}

export function ModelsTab({
  models,
  onAddModel,
  onUpdateModel,
  onDeleteModel,
  onToggleModel,
  onCopyModel,
  status,
  setStatus,
  onNavigateToCredentials,
  onWrapAsGroup,
}: ModelsTabProps) {
  const [showModelForm, setShowModelForm] = useState(false);
  const [modelFormMode, setModelFormMode] = useState<'add' | 'edit'>('add');
  const [modelToEdit, setModelToEdit] = useState<Model | undefined>(undefined);
  const [modelToDelete, setModelToDelete] = useState<Model | null>(null);
  const [deleting, setDeleting] = useState(false);
  // Copy dialog (copy-model commission). `copyError` carries BOTH the
  // inline validation message and the BE's {"error":"..."} text — the
  // dialog stays open on a BE failure with the typed id preserved.
  const [modelToCopy, setModelToCopy] = useState<Model | null>(null);
  const [copyNewId, setCopyNewId] = useState('');
  const [copyError, setCopyError] = useState<string | null>(null);
  const [copying, setCopying] = useState(false);
  const copyInputRef = useRef<HTMLInputElement | null>(null);
  const copyTriggerRef = useRef<HTMLButtonElement | null>(null);
  const copyWasOpen = useRef(false);
  // The in-flight flag is ALSO mirrored into a REF, and the REF is the
  // AUTHORITATIVE one for the close guard.
  //
  // WHY A REF: the user-initiated close paths (Esc, the backdrop, the
  // Cancel button) must be a NO-OP while a request is in flight, and the
  // SUCCESS path must still be able to close the dialog afterwards. The
  // `copying` STATE cannot serve both: Preact does not refresh the
  // closure of an already-running async function, so a state read
  // inside the success path can be a STALE value (the value from the
  // render in which the click happened) — which would either block the
  // success close (dialog stuck open) or fail to block a mid-flight
  // close. A ref is written SYNCHRONOUSLY and read SYNCHRONOUSLY, so
  // the guard always sees the CURRENT truth.
  //
  // The `copying` state keeps its usual job: it drives the Cancel
  // button's disabled attribute and the "Copying..." label.
  const copyingRef = useRef(false);

  const handleOpenAddModel = () => {
    setModelToEdit(undefined);
    setModelFormMode('add');
    setShowModelForm(true);
    setStatus(null);
  };

  const handleOpenEditModel = (model: Model) => {
    setModelToEdit(model);
    setModelFormMode('edit');
    setShowModelForm(true);
    setStatus(null);
  };

  const handleSaveModel = async (data: {
    id: string;
    name: string;
    fallback_chain: string[];
    truncate_params: string[];
    internal?: boolean;
    credentials?: CredentialRef[];
    internal_provider?: InternalProvider;
    internal_api_key?: string;
    internal_base_url?: string;
    internal_model?: string;
    secondary_upstream_model?: string;
    api_type?: ApiType;
    release_stream_chunk_deadline?: string;
  }) => {
    try {
      if (modelFormMode === 'add') {
        await onAddModel({
          id: data.id,
          name: data.name,
          enabled: true,
          fallback_chain: data.fallback_chain,
          truncate_params: data.truncate_params,
          // Every chat model is internal now (no external tick); the form
          // stamps internal unconditionally and the BE write-stamps too.
          internal: true,
          internal_provider: data.internal_provider,
          internal_api_key: data.internal_api_key,
          internal_base_url: data.internal_base_url,
          internal_model: data.internal_model,
          secondary_upstream_model: data.secondary_upstream_model || '',
          api_type: data.api_type,
          release_stream_chunk_deadline: data.release_stream_chunk_deadline,
          credentials: data.credentials,
        });
        setStatus({ type: 'success', message: 'Model added successfully' });
      } else {
        await onUpdateModel(data.id, {
          name: data.name,
          fallback_chain: data.fallback_chain,
          truncate_params: data.truncate_params,
          internal: true,
          credentials: data.credentials,
          internal_provider: data.internal_provider,
          internal_api_key: data.internal_api_key,
          internal_base_url: data.internal_base_url,
          internal_model: data.internal_model,
          secondary_upstream_model: data.secondary_upstream_model || '',
          api_type: data.api_type,
          release_stream_chunk_deadline: data.release_stream_chunk_deadline,
          peak_hour_enabled: data.peak_hour_enabled,
          peak_hour_start: data.peak_hour_start,
          peak_hour_end: data.peak_hour_end,
          peak_hour_timezone: data.peak_hour_timezone,
          peak_hour_model: data.peak_hour_model,
        });
        setStatus({ type: 'success', message: 'Model updated successfully' });
      }
      setShowModelForm(false);
      setModelToEdit(undefined);
    } catch (e) {
      setStatus({ type: 'error', message: e instanceof Error ? e.message : 'Failed to save model' });
    }
  };

  const handleConfirmDeleteModel = async () => {
    if (!modelToDelete) return;
    try {
      setStatus(null);
      setDeleting(true);
      await onDeleteModel(modelToDelete.id);
      setStatus({ type: 'success', message: 'Model deleted successfully' });
      setModelToDelete(null);
    } catch (e) {
      setStatus({ type: 'error', message: e instanceof Error ? e.message : 'Failed to delete model' });
    } finally {
      setDeleting(false);
    }
  };

  // Copy dialog handlers (copy-model commission).
  //
  // The dialog asks for the NEW id of the copy and hands the pair to
  // the BE route POST /fe/api/models/{sourceId}/copy. The BE owns the
  // clone semantics; the FE owns the operator-facing contract:
  // prefill, inline validation, error handling and the "created
  // DISABLED" warning.
  const handleOpenCopy = (model: Model) => {
    setModelToCopy(model);
    // Prefill: "<source-id>-copy" — the operator usually wants a
    // variant of the same model, so the default is the source id with
    // a -copy suffix (it always differs from the source, which the BE
    // requires).
    setCopyNewId(`${model.id}-copy`);
    setCopyError(null);
    // A freshly opened dialog is never in flight — reset the
    // authoritative flag so the guard starts from a known state.
    copyingRef.current = false;
    setCopying(false);
  };

  // THE CHOKE POINT — every USER-initiated close of the copy dialog
  // routes through here: the Esc handler, the backdrop click and the
  // Cancel button.
  //
  // GUARDED: it is a NO-OP while a copy request is in flight. The
  // contract (FE and BE alike) requires the dialog to STAY OPEN on a
  // backend failure, with the BE's {"error":"..."} text shown inline
  // and the typed id preserved. A mid-flight close would write that
  // error into a CLOSED dialog — and the failure path raises NO toast
  // — so the failure would be silently swallowed: the operator sees the
  // dialog vanish with no confirmation and no error, and the copy never
  // happened.
  //
  // The guard reads `copyingRef` (a ref), which is written
  // synchronously when the request starts and when it settles, so this
  // check always sees the CURRENT truth — never a stale closure value.
  const handleCloseCopy = () => {
    // TRADE-OFF (accepted, review F2): there is NO request timeout or
    // AbortController here, so a HUNG request keeps this dialog busy —
    // and un-closeable — until it settles. Intentional: the outcome
    // must stay observable. Follow-up: a request timeout/abort, which is
    // a design decision beyond this commission's scope.
    if (copyingRef.current) return;
    setModelToCopy(null);
    setCopyNewId('');
    setCopyError(null);
    setCopying(false);
  };

  // PROGRAMMATIC close — used ONLY by the SUCCESS path, after the
  // request has settled.
  //
  // It clears the in-flight flag FIRST and then closes through the
  // shared helper, so the success close is never blocked by the guard
  // (the helper sees the flag already cleared). It must not simply
  // call the helper with the flag still set — that would refuse the
  // close and leave the dialog stuck open.
  const closeCopyAfterSuccess = () => {
    copyingRef.current = false;
    handleCloseCopy();
  };

  // Esc closes the copy dialog (precedent: RequestDetail.tsx:381-387).
  //
  // The close itself is GUARDED by handleCloseCopy, so Esc is a NO-OP
  // while a copy request is in flight — exactly like the backdrop click
  // and the Cancel button. The guard reads the in-flight flag through
  // a REF, so this handler always sees the CURRENT value; the listener
  // therefore does not need to be re-registered on every `copying`
  // transition. The cleanup removes the listener when the dialog
  // closes — no leak.
  useEffect(() => {
    if (!modelToCopy) return;
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') handleCloseCopy();
    };
    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, [modelToCopy]);

  // A11Y: initial focus lands on the new-id input; when the dialog
  // closes, focus is RESTORED to the Copy button that opened it.
  useEffect(() => {
    if (modelToCopy) {
      copyWasOpen.current = true;
      copyInputRef.current?.focus();
      return;
    }
    if (copyWasOpen.current) {
      copyWasOpen.current = false;
      copyTriggerRef.current?.focus();
    }
  }, [modelToCopy]);

  const handleConfirmCopy = async () => {
    if (!modelToCopy) return;
    // RE-ENTRANCY GUARD: a second submit dispatched in the same tick
    // (two clicks on Confirm) must NOT start a second request. The
    // in-flight flag is a BOOLEAN, not a counter, so two concurrent
    // requests would let the first settle clear it while the second is
    // still pending — re-opening the mid-flight-close window that
    // rounds 1 and 2 closed. One request per dialog.
    if (copyingRef.current) return;
    const newId = copyNewId;
    // Inline validation BEFORE submit. The rules mirror the BE's own
    // ValidateCopyID (pkg/models/copy.go) and the messages are the BE's
    // own wording, so the two can never disagree:
    //   * new_id is required
    //   * new_id must not contain "/" or whitespace
    if (newId.length === 0) {
      setCopyError('new_id is required');
      return;
    }
    if (newId.includes('/') || /\s/.test(newId)) {
      setCopyError('new_id must not contain "/" or whitespace');
      return;
    }
    // The in-flight flag is set on the REF synchronously, so EVERY close
    // attempt from this moment on (Esc, backdrop, Cancel) is refused —
    // even before the next render lands.
    copyingRef.current = true;
    setCopying(true);
    setCopyError(null);
    try {
      await onCopyModel(modelToCopy.id, newId);
      // Success: close the dialog and surface the house toast (the
      // container's toast API — setStatus is the tab's toast entry
      // point, exactly like the delete flow above).
      //
      // ACCURACY (council W6): the copy is DORMANT (enabled=false) — it
      // is not auto-selected and appears in no /v1/models listing, race
      // chain or pool; a client that names its id explicitly is still
      // served.
      setStatus({
        type: 'success',
        message: `Copied model "${modelToCopy.id}" to "${newId}". The copy is DISABLED: it is not in /v1/models and not in automatic selection — a client that names "${newId}" explicitly is still served. Enable it to add it to /v1/models and auto-selection.`,
      });
      // SUCCESS close — the request has settled, so the in-flight flag
      // is cleared first and the dialog closes (closeCopyAfterSuccess
      // clears the flag BEFORE delegating to the guarded helper, so the
      // guard does not block it).
      closeCopyAfterSuccess();
    } catch (e) {
      // BE failure: the dialog STAYS OPEN, the typed id is PRESERVED
      // and the BE's {"error":"..."} text is shown inline. No retry, no
      // field reset.
      setCopyError(e instanceof Error ? e.message : 'Failed to copy model');
      // The request is over: clear the in-flight flag so the operator
      // can now close the dialog (Esc / backdrop / Cancel) and retry.
      copyingRef.current = false;
      setCopying(false);
    }
  };

  return (
    <div class="space-y-4">
      {!showModelForm ? (
        <>
          <div class="flex justify-between items-center mb-2">
            <h3 class="text-white font-medium">Available Models</h3>
            <button
              onClick={handleOpenAddModel}
              class="bg-blue-600 hover:bg-blue-500 text-white text-sm font-medium py-1.5 px-3 rounded-md transition-colors flex items-center gap-1"
            >
              <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 6v6m0 0v6m0-6h6m-6 0H6" />
              </svg>
              Add Model
            </button>
          </div>

          {/* Models List */}
          <div class="space-y-2">
            {(() => {
              // C-16 (fe-spec §2.6 / T2.4.5) — chat-tab client-side filter.
              // The BE default GET /fe/api/models (no ?kind=) returns ALL
              // models per BE-D4; this one-line filter is the FE's
              // belt-and-suspenders so image-gen + decision rows never
              // appear in the chat Models tab. Degrades to a no-op when
              // kind is absent from the wire (R1 mitigation: undefined
              // !== 'image-gen').
              //
              // Decision Commission 2026-10-15: extended to also exclude
              // kind === 'decision' (P3.2 / plan §6.5). Same single-line
              // shape; the surrounding comment block names both filters.
              //
              // load-balance-groups 2026-10-16 (plan §6.4 arm 2 of 4 —
              // P3.7): extended to also exclude kind === 'group' so
              // virtual groups never appear in the chat tab (they get
              // their own Group Models tab). The chat hook fetches
              // UNFILTERED (bare /fe/api/models — the BE chat arm :781
              // is the server-side twin), so this client filter is
              // load-bearing, not decorative.
              //
              // Hoisted before the empty-state ternary so a config
              // containing only image-gen or only decision rows still
              // renders the "No models configured" empty state — otherwise
              // the ternary would see models.length > 0, skip the empty
              // branch, and render an invisible (filtered-to-empty) list.
              const chatModels = models.filter((model) => model.kind !== 'image-gen' && model.kind !== 'decision' && model.kind !== 'group');
              return chatModels.length === 0 ? (
                <div class="bg-gray-700/50 rounded-md p-6 border border-gray-700 border-dashed flex flex-col items-center justify-center">
                  <svg class="w-10 h-10 text-gray-500 mb-2" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                    <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 11H5m14 0a2 2 0 012 2v6a2 2 0 01-2 2H5a2 2 0 01-2-2v-6a2 2 0 012-2m14 0V9a2 2 0 00-2-2M5 11V9a2 2 0 002-2m0 0V5a2 2 0 012-2h6a2 2 0 012 2v2M7 7h10" />
                  </svg>
                  <p class="text-gray-400 text-sm">No models configured</p>
                </div>
              ) : (
                chatModels.map((model) => (
                <div
                  key={model.id}
                  class="flex items-center justify-between bg-gray-700/80 rounded-md p-3 border border-gray-600/50 hover:bg-gray-700 transition-colors"
                >
                  <div class="flex items-center gap-3 flex-1 min-w-0">
                    <button
                      onClick={() => onToggleModel(model)}
                      class={`w-10 h-6 rounded-full flex-shrink-0 relative transition-colors ${model.enabled ? 'bg-green-500' : 'bg-gray-500'
                        }`}
                      title={model.enabled ? 'Enabled' : 'Disabled'}
                    >
                      <span class={`absolute top-1 w-4 h-4 bg-white rounded-full transition-all ${model.enabled ? 'right-1' : 'left-1'
                        }`}></span>
                    </button>
                    <div class="flex-1 min-w-0">
                      <p class="text-gray-100 font-medium truncate flex items-center gap-2">
                        {escapeHtml(model.name)}
                        {/* remove-external-upstream P5/A4 (R3): badge
                            guards dropped — 032 converged the row
                            population, the chip is unconditional
                            (provider/internal_model stay
                            informative). */}
                        {(
                          <span class="inline-flex items-center gap-1 text-xs bg-purple-900/50 text-purple-300 border border-purple-700/50 px-1.5 py-0.5 rounded" title={`Internal upstream: ${model.internal_provider || 'unknown'}`}>
                            <svg class="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                              <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M13.828 10.172a4 4 0 00-5.656 0l-4 4a4 4 0 105.656 5.656l1.102-1.101m-.758-4.899a4 4 0 005.656 0l4-4a4 4 0 00-5.656-5.656l-1.1 1.1" />
                            </svg>
                            {model.internal_provider || 'internal'}
                          </span>
                        )}
                      </p>
                      <p class="text-gray-400 text-sm truncate font-mono bg-gray-800/50 px-1 py-0.5 rounded mt-1 inline-block">
                        {escapeHtml(model.id)}
                      </p>
                      {/* Internal model and secondary upstream model badges */}
                      <div class="mt-1 flex items-center gap-1.5 flex-wrap">
                        {/* Dual-wire (P4, wi-2ff031d4): per-row wire badge —
                            the row's OWN normalized wire. api_type applies to
                            this row on EVERY leg (primary upstream + secondary
                            model share it); a fallback hop uses the LANDED
                            row's wire, which is exactly what this badge shows.
                            Chat tab only: the kind filter above excludes
                            image-gen / decision / group rows — the only kinds
                            whose kind guard (ValidateAPIType) makes api_type
                            meaningless. */}
                        <span
                          class="inline-flex items-center px-2 py-0.5 rounded text-xs font-medium font-mono bg-gray-900/60 text-gray-300 border border-gray-600"
                          data-testid="model-row-wire-badge"
                          title="upstream wire of this row — applies on every leg"
                          aria-label="upstream wire of this row — applies on every leg"
                        >
                          {normalizeApiType(model.api_type)}
                        </span>
                        {model.internal_model && (
                          <span class="inline-flex items-center px-2 py-0.5 rounded text-xs font-medium 
                                       bg-blue-900/50 text-blue-300 border border-blue-700">
                            {model.internal_model}
                          </span>
                        )}
                        {model.secondary_upstream_model && (
                          <span class="inline-flex items-center px-2 py-0.5 rounded text-xs font-medium 
                                       bg-purple-900/50 text-purple-300 border border-purple-700">
                            ↻ {model.secondary_upstream_model}
                          </span>
                        )}
                      </div>
                      {(model.fallback_chain ?? []).length > 0 && (
                        <div class="mt-1 flex items-center gap-1.5 flex-wrap">
                          <span class="text-xs text-gray-500 font-medium">FALLBACKS:</span>
                          {(model.fallback_chain ?? []).map(fb => (
                            <span class="text-xs bg-gray-600 text-gray-200 px-1.5 py-0.5 rounded">
                              {escapeHtml(fb)}
                            </span>
                          ))}
                        </div>
                      )}
                      {(model.truncate_params ?? []).length > 0 && (
                        <div class="mt-1 flex items-center gap-1.5 flex-wrap">
                          <span class="text-xs text-gray-500 font-medium">STRIP PARAMS:</span>
                          {(model.truncate_params ?? []).map(p => (
                            <span class="text-xs bg-purple-900/50 text-purple-300 border border-purple-800/40 px-1.5 py-0.5 rounded font-mono">
                              {escapeHtml(p)}
                            </span>
                          ))}
                        </div>
                      )}
                      {/* STREAM DEADLINE: Hidden - feature not used anymore, can be re-enabled later
                      {model.release_stream_chunk_deadline && (
                        <div class="mt-1 flex items-center gap-1.5 flex-wrap">
                          <span class="text-xs text-gray-500 font-medium">STREAM DEADLINE:</span>
                          <span class="text-xs bg-blue-900/50 text-blue-300 border border-blue-800/40 px-1.5 py-0.5 rounded font-mono">
                            {escapeHtml(model.release_stream_chunk_deadline)}
                          </span>
                        </div>
                      )}
                      */}
                    </div>
                  </div>
                  <div class="flex items-center gap-1 flex-shrink-0 ml-4">
                    {/* One-click wrap (Am30 / plan §6.2): pre-fills a new
                        group form for this chat model (single member +
                        shadow claim). Form pre-fill convenience ONLY —
                        nothing is created until the operator submits. */}
                    {onWrapAsGroup && (
                      <button
                        onClick={() => onWrapAsGroup(model)}
                        class="text-gray-400 hover:text-purple-400 transition-colors p-1.5 rounded-md hover:bg-gray-600/50"
                        title={`Wrap ${model.name} as a group`}
                        aria-label={`Wrap ${model.name} as a group`}
                        data-testid="wrap-as-group-button"
                      >
                        <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                          <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M8 7h12m0 0l-4-4m4 4l-4 4m0 6H4m0 0l4 4m-4-4l4-4" />
                        </svg>
                      </button>
                    )}
                    <button
                      onClick={() => handleOpenEditModel(model)}
                      class="text-gray-400 hover:text-blue-400 transition-colors p-1.5 rounded-md hover:bg-gray-600/50"
                      title="Edit model"
                    >
                      <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                        <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M11 5H6a2 2 0 00-2 2v11a2 2 0 002 2h11a2 2 0 002-2v-5m-1.414-9.414a2 2 0 112.828 2.828L11.828 15H9v-2.828l8.586-8.586z" />
                      </svg>
                    </button>
                    {/* Copy (copy-model commission): clones this chat model
                        under a NEW id via POST /fe/api/models/{id}/copy.
                        The copy is created DISABLED — the dialog says so
                        before the operator submits. */}
                    <button
                      type="button"
                      onClick={(e) => {
                        // Remember the trigger so focus can be RESTORED
                        // to it when the dialog closes.
                        copyTriggerRef.current = e.currentTarget;
                        handleOpenCopy(model);
                      }}
                      class="text-gray-400 hover:text-blue-400 transition-colors p-1.5 rounded-md hover:bg-gray-600/50"
                      title={`Copy ${model.name}`}
                      aria-label={`Copy ${model.name}`}
                      data-testid="copy-model-button"
                    >
                      <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                        <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M8 16H6a2 2 0 01-2-2V6a2 2 0 012-2h8a2 2 0 012 2v2m-6 12h8a2 2 0 002-2v-8a2 2 0 00-2-2h-8a2 2 0 00-2 2v8a2 2 0 002 2z" />
                      </svg>
                    </button>
                    <button
                      onClick={() => setModelToDelete(model)}
                      class="text-gray-400 hover:text-red-400 transition-colors p-1.5 rounded-md hover:bg-gray-600/50"
                      title="Delete model"
                    >
                      <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                        <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6m1-10V4a1 1 0 00-1-1h-4a1 1 0 00-1 1v3M4 7h16" />
                      </svg>
                    </button>
                  </div>
                </div>
                ))
              );
            })()}
          </div>
        </>
      ) : (
        <ModelForm
          mode={modelFormMode}
          initialData={modelToEdit}
          onSave={handleSaveModel}
          onCancel={() => {
            setShowModelForm(false);
            setModelToEdit(undefined);
          }}
          onStatus={setStatus}
          onNavigateToCredentials={onNavigateToCredentials}
        />
      )}

      {/* Delete Confirmation Dialog */}
      {modelToDelete && (
        <div
          class="fixed inset-0 bg-black/60 backdrop-blur-sm flex items-center justify-center z-[60]"
          onClick={() => setModelToDelete(null)}
        >
          <div
            class="bg-gray-800 rounded-lg shadow-2xl max-w-sm w-full mx-4 border border-gray-700 p-6 flex flex-col items-center text-center"
            onClick={(e) => e.stopPropagation()}
          >
            <div class="w-12 h-12 bg-red-900/30 text-red-400 rounded-full flex items-center justify-center mb-4 border border-red-800/50">
              <svg class="w-6 h-6" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 9v2m0 4h.01m-6.938 4h13.856c1.54 0 2.502-1.667 1.732-3L13.732 4c-.77-1.333-2.694-1.333-3.464 0L3.34 16c-.77 1.333.192 3 1.732 3z" />
              </svg>
            </div>
            <h3 class="text-xl font-semibold text-white mb-2">Delete Model</h3>
            <p class="text-gray-300 mb-6">
              Are you sure you want to delete <span class="font-semibold text-white">"{modelToDelete.name}"</span>? This action cannot be undone.
            </p>
            <div class="flex gap-3 w-full">
              <button
                onClick={() => setModelToDelete(null)}
                class="flex-1 px-4 py-2.5 bg-gray-700 hover:bg-gray-600 text-white rounded-lg transition-colors font-medium border border-gray-600"
                disabled={deleting}
              >
                Cancel
              </button>
              <button
                onClick={handleConfirmDeleteModel}
                class="flex-1 px-4 py-2.5 bg-red-600 hover:bg-red-500 text-white rounded-lg transition-colors font-medium border border-red-500/50 shadow shadow-red-900/20"
                disabled={deleting}
              >
                {deleting ? 'Deleting...' : 'Delete'}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Copy Model Dialog — hand-rolled inline overlay (no modal
          library, no new npm dependency). Modelled on the file-local
          delete dialog above. */}
      {modelToCopy && (
        <div
          class="fixed inset-0 bg-black/60 backdrop-blur-sm flex items-center justify-center z-[60]"
          data-testid="copy-model-backdrop"
          onClick={handleCloseCopy}
        >
          <div
            class="bg-gray-800 rounded-lg shadow-2xl max-w-sm w-full mx-4 border border-gray-700 p-6"
            role="dialog"
            aria-modal="true"
            aria-labelledby="copy-model-dialog-title"
            data-testid="copy-model-dialog"
            onClick={(e) => e.stopPropagation()}
          >
            <h3 id="copy-model-dialog-title" class="text-xl font-semibold text-white mb-2">Copy Model</h3>
            <p class="text-gray-300 text-sm mb-4">
              Copy <span class="font-semibold text-white">{escapeHtml(modelToCopy.name)}</span> under a new id.
            </p>
            <label for="copy-model-new-id" class="block text-sm font-medium text-gray-300 mb-1">New model id</label>
            <input
              id="copy-model-new-id"
              ref={copyInputRef}
              type="text"
              value={copyNewId}
              onInput={(e) => {
                setCopyNewId(e.currentTarget.value);
                // Clear a stale validation/backend message as soon as
                // the operator edits the id.
                setCopyError(null);
              }}
              class="w-full px-3 py-2 bg-gray-700 border border-gray-600 rounded-md text-white placeholder-gray-500 focus:outline-none focus:ring-2 focus:ring-blue-500 focus:border-transparent transition-shadow"
              placeholder="my-model-copy"
              autocomplete="off"
              data-testid="copy-model-new-id-input"
            />
            {copyError && (
              <p role="alert" class="text-red-400 text-sm mt-2" data-testid="copy-model-error">{copyError}</p>
            )}
            {/* ACCURACY: the copy is DORMANT (enabled=false) — excluded
                from /v1/models and from race chains / groups. The proxy
                has NO enabled gate on the explicit-id path, so a client
                that names the new id explicitly can still reach it.
                Never claim it is unreachable. */}
            <p class="text-gray-400 text-xs mt-3" data-testid="copy-model-warning">
              The copy is created DISABLED: it is excluded from /v1/models and from race chains and groups, but a
              client that names its id explicitly can still reach it. Enable it to add it to /v1/models and to
              automatic selection.
            </p>
            <div class="flex gap-3 w-full mt-5">
              <button
                type="button"
                onClick={handleCloseCopy}
                class="flex-1 px-4 py-2.5 bg-gray-700 hover:bg-gray-600 text-white rounded-lg transition-colors font-medium border border-gray-600"
                disabled={copying}
                data-testid="copy-model-cancel"
              >
                Cancel
              </button>
              <button
                type="button"
                onClick={handleConfirmCopy}
                class="flex-1 px-4 py-2.5 bg-blue-600 hover:bg-blue-500 text-white rounded-lg transition-colors font-medium border border-blue-500/50 shadow shadow-blue-900/20"
                disabled={copying}
                data-testid="copy-model-confirm"
              >
                {copying ? 'Copying...' : 'Copy'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
