<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { untrack } from 'svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { guardUnsavedChanges, hasChanges } from '#lib/editing/unsavedChanges.js';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import { registerFormDialogGuard } from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { createServer, previewOpenAPISpec, saveServer, type MCPServer } from './serverApi.js';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import MCPServerAuthorizationFields from './MCPServerAuthorizationFields.svelte';
  import MCPServerPricingFields from './MCPServerPricingFields.svelte';
  import {
    operationKey,
    pricingTools,
    serverDraft,
    serverFields,
    transportLabels,
    validateServer,
    type ServerField
  } from './serverDraft.js';
  const MAX_OPENAPI_TOOLS = 128;
  const specSourceItems = [
    { value: 'url', label: 'Spec URL' },
    { value: 'file', label: 'Upload file' }
  ] as const;
  let {
    current,
    projects,
    onsaved,
    reload
  }: {
    current: MCPServer | null;
    projects: { id: string; name: string }[];
    reload?: () => void;
    onsaved: (server: MCPServer) => Promise<void>;
  } = $props();
  const initial = untrack(() => current);
  let baseline = $state.raw(initial);
  let draft = $state(serverDraft(initial));
  let fetchingSpec = $state(false);
  let fetchError = $state<string | null>(null);
  let previewEpoch = 0;
  function resetPreview() {
    previewEpoch++;
    fetchingSpec = false;
    fetchError = null;
    draft.discoveredTools = [];
    draft.selectedTools = [];
  }
  const client = useQueryClient();
  const action = useMutation<ServerField>(() => client.invalidateQueries({ queryKey: agentKeys.servers() }));

  async function runSpecPreview(body: { spec?: string; spec_url?: string }) {
    resetPreview();
    const epoch = previewEpoch;
    fetchingSpec = true;
    try {
      const result = await previewOpenAPISpec({
        ...body,
        base_url: draft.baseURL.trim() || undefined,
        credential: draft.credential || undefined
      });
      if (epoch !== previewEpoch) return;
      draft.baseURL = result.base_url;
      draft.discoveredTools = result.operations;
      draft.selectedTools = result.operations.map(operationKey);
    } catch (error) {
      if (epoch === previewEpoch)
        fetchError = error instanceof Error ? error.message : 'Unable to parse the OpenAPI specification.';
    } finally {
      if (epoch === previewEpoch) fetchingSpec = false;
    }
  }

  async function fetchSpec() {
    const specURL = draft.specURL.trim();
    if (!URL.canParse(specURL)) {
      fetchError = 'Enter a full URL before fetching the OpenAPI specification.';
      return;
    }
    await runSpecPreview({ spec_url: specURL });
  }

  async function handleFileChange(event: Event & { currentTarget: HTMLInputElement }) {
    const file = event.currentTarget.files?.[0];
    if (!file) return;
    resetPreview();
    const epoch = previewEpoch;
    draft.specContent = '';
    draft.specFileName = '';
    if (file.size > 4 * 1024 * 1024) {
      fetchError = 'Choose a specification no larger than 4 MiB.';
      return;
    }
    fetchingSpec = true;
    try {
      const text = await file.text();
      if (epoch !== previewEpoch) return;
      draft.specContent = text;
      draft.specFileName = file.name;
      await runSpecPreview({ spec: text });
    } catch {
      if (epoch === previewEpoch) {
        fetchError = 'Unable to read the specification file.';
        fetchingSpec = false;
      }
    }
  }

  function toggleOperation(key: string, checked: boolean) {
    if (checked) {
      if (!draft.selectedTools.includes(key)) {
        draft.selectedTools = [...draft.selectedTools, key];
      }
      return;
    }
    draft.selectedTools = draft.selectedTools.filter((item) => item !== key);
  }

  async function save(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    if (action.busy || fetchingSpec) return;
    const form = event.currentTarget;
    const checked = validateServer($state.snapshot(draft), baseline);
    if (!action.check(checked)) return focusFormError(form);
    if (draft.transport === 'openapi' && !draft.discoveredTools.length) {
      fetchError = 'Preview the specification before saving to review the operations.';
      return;
    }
    const accepted = await action.submit(
      { current: baseline, ...checked.value },
      (input, requestId) =>
        input.current ? saveServer(input.current, input.update, requestId) : createServer(input.create, requestId),
      async (server) => {
        baseline = server;
        draft = serverDraft(server);
        fetchError = null;
        await onsaved(server);
      },
      { serverFields }
    );
    if (!accepted) await focusFormError(form);
  }
  export function isDirty() {
    return hasChanges(serverDraft(baseline), $state.snapshot(draft));
  }
  registerFormDialogGuard({ dirty: isDirty, busy: () => action.busy });
  guardUnsavedChanges(isDirty);
</script>

<form class="form-card" novalidate onsubmit={save}>
  <FormRequiredLegend />
  <InputField label="Name" error={action.fieldErrors.name} required maxlength={100} bind:value={draft.name} />
  <SelectField
    label="Project"
    error={action.fieldErrors.project}
    required
    disabled={Boolean(current)}
    placeholder="Choose project"
    options={projects.map((item) => ({ value: item.id, label: item.name }))}
    bind:value={draft.project}
  />
  <SelectField
    label="Transport"
    error={action.fieldErrors.transport}
    disabled={Boolean(current)}
    full
    options={transportLabels}
    bind:value={draft.transport}
  />
  {#if draft.transport === 'stdio'}
    <InputField
      label="Approved executable"
      error={action.fieldErrors.executable}
      required
      disabled={Boolean(current)}
      bind:value={draft.executable}
    />
    <InputField
      label="Executable SHA256"
      error={action.fieldErrors.digest}
      required
      disabled={Boolean(current)}
      bind:value={draft.digest}
    />
  {:else if draft.transport === 'openapi'}
    <div class="openapi-section full">
      <div class="openapi-source-header">
        <span class="field-label">Spec source</span>
        <SegmentedRadioGroup
          label="Spec source"
          hideLabel
          name="openapi-spec-source"
          value={draft.specSource}
          items={specSourceItems}
          onChange={(value) => {
            draft.specSource = value === 'file' ? 'file' : 'url';
            resetPreview();
          }}
        />
      </div>
      {#if draft.specSource === 'url'}
        <div class="openapi-url-row">
          <div class="openapi-url-input">
            <InputField
              label="OpenAPI spec URL"
              error={action.fieldErrors.specURL}
              type="url"
              required={!current}
              placeholder="https://api.internal.example/openapi.yaml"
              oninput={resetPreview}
              bind:value={draft.specURL}
            />
          </div>
          <Button variant="secondary" busy={fetchingSpec} onclick={fetchSpec}>Fetch spec</Button>
        </div>
      {:else}
        <FormField
          label="OpenAPI spec file"
          error={action.fieldErrors.specContent}
          required={!current}
          hint={draft.specFileName
            ? `Loaded ${draft.specFileName}`
            : 'Supports OpenAPI 3.0, OpenAPI 3.1, and Swagger 2.0 (JSON or YAML).'}
        >
          {#snippet control(attrs)}
            <input
              {...attrs}
              type="file"
              accept=".json,.yaml,.yml,application/json,application/yaml,text/yaml"
              onchange={handleFileChange}
            />
          {/snippet}
        </FormField>
      {/if}
      <FormErrorSummary message={fetchError} />
      <InputField
        label="Base URL override"
        error={action.fieldErrors.baseURL}
        type="url"
        placeholder="https://api.internal.example/v2"
        hint="API credentials are sent only to this destination. Spec downloads are unauthenticated."
        disabled={fetchingSpec}
        bind:value={draft.baseURL}
      />
      {#if draft.discoveredTools.length > 0}
        <div class="discovered-tools">
          <div class="discovered-tools-header">
            <span class="discovered-tools-title">
              Discovered tools ({draft.discoveredTools.length} of {MAX_OPENAPI_TOOLS})
            </span>
            <span class="discovered-tools-count">{draft.selectedTools.length} selected</span>
          </div>
          <div class="discovered-tools-list">
            {#each draft.discoveredTools as operation (operationKey(operation))}
              {@const key = operationKey(operation)}
              <div class="discovered-tool-row">
                <CheckField
                  label={`${operation.method} ${operation.path} \u2192 ${operation.tool_name}`}
                  checked={draft.selectedTools.includes(key)}
                  onchange={(event) => toggleOperation(key, event.currentTarget.checked)}
                />
              </div>
            {/each}
          </div>
          <FieldError id="openapi-selected-tools-error" message={action.fieldErrors.selectedTools} />
        </div>
      {/if}
    </div>
  {:else}
    <InputField label="Endpoint" error={action.fieldErrors.endpoint} type="url" required bind:value={draft.endpoint} />
  {/if}
  <CheckField label="Enabled" bind:checked={draft.enabled} />
  {#if draft.transport !== 'stdio'}
    <InputField
      label="Bearer credential"
      error={action.fieldErrors.credential}
      type="password"
      autocomplete="new-password"
      bind:value={draft.credential}
      disabled={draft.removeCredential}
    />
    {#if baseline?.has_credential}<CheckField
        label="Remove stored bearer credential"
        bind:checked={draft.removeCredential}
      />{/if}
    <p class="inline-status">Leave secret fields blank to retain existing values</p>
  {/if}
  <MCPServerPricingFields
    bind:pricing={draft.pricing}
    tools={pricingTools(draft, baseline)}
    errors={action.fieldErrors}
  />
  {#if draft.transport !== 'stdio'}
    <MCPServerAuthorizationFields bind:draft errors={action.fieldErrors} />
  {/if}
  {#if reload && current?.etag !== baseline?.etag}
    <ConflictNotice notice="newer" onReload={reload} disabled={action.busy} />
  {/if}
  <FormErrorSummary message={action.error} />
  <FormActions sticky submit="Save and certify" busy={action.busy} disabled={fetchingSpec} />
</form>

<style>
  .openapi-section {
    grid-column: 1 / -1;
    display: flex;
    flex-direction: column;
    gap: var(--space);
  }
  .openapi-source-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
  }
  .openapi-url-row {
    display: flex;
    align-items: flex-end;
    gap: var(--space-tight);
  }
  .openapi-url-input {
    flex: 1 1 auto;
    min-width: 0;
  }
  .discovered-tools {
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
    overflow: hidden;
  }
  .discovered-tools-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    padding: 0.625rem 0.875rem;
    border-bottom: 1px solid var(--border);
    background: var(--surface-subtle);
  }
  .discovered-tools-title {
    font-size: var(--text-body-sm);
    font-weight: 500;
    color: var(--foreground);
  }
  .discovered-tools-count {
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }
  .discovered-tools-list {
    display: flex;
    flex-direction: column;
    max-height: 16rem;
    overflow-y: auto;
  }
  .discovered-tool-row {
    padding: 0.5rem 0.875rem;
    border-bottom: 1px solid var(--border-hairline);
    font-family: var(--font-mono);
    font-size: var(--text-control-sm);
  }
  .discovered-tool-row:last-child {
    border-bottom: none;
  }
</style>
