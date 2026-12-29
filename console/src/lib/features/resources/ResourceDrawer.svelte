<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import KeyValueField from '#lib/components/KeyValueField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { routeQueries, selectActiveRoutes } from '#lib/domain/routes/api.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { parseJsonObject } from '#lib/editing/json.js';
  import { formatDate, formatInteger, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import ResourceResponseSummary from './ResourceResponseSummary.svelte';
  import RetainedResourceControls from './RetainedResourceControls.svelte';
  import { resourceKeys, type ProviderResource } from './api';
  import {
    agentSubmissionFingerprint,
    prepareAgentRequest,
    ResourceRequestError,
    runAgentRequest,
    type AgentAction
  } from './lifecycle';
  import {
    listNativeEndpoints,
    nativeResourceFingerprint,
    prepareNativeResourceRequest,
    runNativeResourceRequest,
    type NativeEndpoint,
    type NativeResourceResult
  } from './nativeLifecycle';
  import { useResourceSessionKey } from './sessionKey.svelte.js';

  export type ResourceDrawerMode = 'create' | 'inspect' | 'action' | 'settlement' | 'delete';

  let {
    resource = null,
    initialMode = 'inspect',
    stale = false,
    onChanged,
    onClose
  }: {
    resource?: ProviderResource | null;
    initialMode?: ResourceDrawerMode;
    stale?: boolean;
    onChanged: () => void;
    onClose: () => void;
  } = $props();

  const endpointKeyOf = (item: NativeEndpoint) => `${item.method} ${item.pattern}`;
  const defaultAgentDefinition = '{\n  "description": "My agent",\n  "system_instruction": "Give concise answers."\n}';

  let mode = $state<ResourceDrawerMode>(untrack(() => initialMode));
  let drawerEl = $state<HTMLElement>();
  let changed = $state(false);
  let settlementBusy = $state(false);
  let controller: AbortController | undefined;

  const agentMutation = useMutation<'definition'>();
  const nativeMutation = useMutation();

  // Create mode state
  let createFamily = $state('agent_resource');
  let createEndpointKey = $state('');
  let route = $state('');
  let agentDescription = $state('My agent');
  let agentInstruction = $state('Give concise answers.');
  let agentDefinition = $state(defaultAgentDefinition);
  let lastSyncedAgentJson = defaultAgentDefinition;

  // Shared native / row action state
  let rowEndpointKey = $state('');
  const parents = $state<string[]>(['', '']);
  let body = $state('{}');
  let query = $state('{}');
  let upload = $state(false);
  let files = $state<File[]>([]);
  let filePickerKey = $state(0);

  // Result state
  let resultText = $state('');
  let resultNotice = $state('');
  let downloadUrl = $state('');
  let downloadName = $state('');
  let downloadBytes = $state(0);

  function clearDownload() {
    if (downloadUrl) URL.revokeObjectURL(downloadUrl);
    downloadUrl = downloadName = '';
    downloadBytes = 0;
  }

  function clearOutput() {
    resultText = '';
    resultNotice = '';
    clearDownload();
    agentMutation.dismiss();
    nativeMutation.dismiss();
  }

  const sessionKey = useResourceSessionKey(() => {
    controller?.abort();
    controller = undefined;
    clearOutput();
  });

  const contracts = createQuery(() => ({
    queryKey: resourceKeys.contracts(),
    queryFn: ({ signal }) => listNativeEndpoints(signal)
  }));
  const routes = createQuery(() => ({ ...routeQueries.all(), enabled: mode === 'create' }));
  const activeRoutes = $derived(selectActiveRoutes(routes.data ?? []));

  const isCreate = $derived(!resource || mode === 'create');
  const isAgentRow = $derived(resource?.kind === 'agent_resource');

  // Native endpoints scoped to the selected row's kind
  const rowEndpoints = $derived(
    resource
      ? (contracts.data ?? []).filter((item) => item.kind === resource.kind && item.pattern.includes('{id}'))
      : []
  );
  const rowInspectEndpoint = $derived(rowEndpoints.find((item) => item.action === 'get') ?? null);
  const rowDeleteEndpoint = $derived(rowEndpoints.find((item) => item.action === 'delete') ?? null);
  const rowActionEndpoint = $derived(rowEndpoints.find((item) => endpointKeyOf(item) === rowEndpointKey) ?? null);

  // Create-mode endpoints
  const createEndpoints = $derived((contracts.data ?? []).filter((item) => item.action === 'create'));
  const createNativeOperations = $derived([...new Set(createEndpoints.map((item) => item.operation))]);
  const createFamilyEndpoints = $derived(createEndpoints.filter((item) => item.operation === createFamily));
  const createNativeEndpoint = $derived(
    createFamilyEndpoints.find((item) => endpointKeyOf(item) === createEndpointKey) ?? null
  );

  // Eligible routes for create mode
  const eligibleAgentRoutes = $derived(
    activeRoutes.filter((item) => item.latest_revision.operations.includes('agent_resource'))
  );
  const eligibleNativeRoutes = $derived(
    activeRoutes.filter((item) => item.latest_revision.operations.includes(createFamily))
  );

  // Active native endpoint for either create or row action
  const activeNativeEndpoint = $derived.by(() => {
    if (mode === 'create' && createFamily !== 'agent_resource') return createNativeEndpoint;
    if (mode === 'action') return rowActionEndpoint;
    if (mode === 'inspect') return rowInspectEndpoint;
    if (mode === 'delete') return rowDeleteEndpoint;
    return null;
  });

  const writesBody = $derived(activeNativeEndpoint?.method === 'POST' || activeNativeEndpoint?.method === 'PATCH');
  const requiresMultipart = $derived(
    activeNativeEndpoint?.operation === 'skill' && activeNativeEndpoint.action === 'create'
  );
  const supportsMultipart = $derived(
    requiresMultipart || (activeNativeEndpoint?.kind === 'container_file' && activeNativeEndpoint.action === 'create')
  );
  const multipart = $derived(requiresMultipart || (supportsMultipart && upload));
  const requiresRoute = $derived(
    activeNativeEndpoint?.action === 'create' && activeNativeEndpoint.ancestors.length === 0
  );

  const busy = $derived(agentMutation.busy || nativeMutation.busy || settlementBusy);
  guardUnsavedChanges(() => busy || changed);
  const apiKeyMissing = $derived(!sessionKey.value.trim());

  const canInspectRow = $derived(Boolean(resource && (isAgentRow || rowInspectEndpoint)));
  const canDeleteRow = $derived(Boolean(resource && (isAgentRow || rowDeleteEndpoint)));
  const canRunRowAction = $derived(Boolean(resource && rowEndpoints.length > 0));
  const canSettleRow = $derived(Boolean(resource?.retained_settlement));

  const rowModeItems = $derived.by(() => {
    if (!resource) return [];
    const items: { value: ResourceDrawerMode; label: string }[] = [{ value: 'inspect', label: 'Inspect' }];
    if (canRunRowAction) items.push({ value: 'action', label: 'Run action' });
    if (canSettleRow) items.push({ value: 'settlement', label: 'Settlement' });
    if (canDeleteRow) items.push({ value: 'delete', label: 'Delete' });
    return items;
  });

  // Keep selections valid when contracts/routes load
  $effect(() => {
    if (createFamily !== 'agent_resource' && !createNativeOperations.includes(createFamily)) {
      createFamily = 'agent_resource';
    }
    if (!createFamilyEndpoints.some((item) => endpointKeyOf(item) === createEndpointKey)) {
      createEndpointKey = createFamilyEndpoints[0] ? endpointKeyOf(createFamilyEndpoints[0]) : '';
    }
  });

  $effect(() => {
    if (!rowEndpoints.some((item) => endpointKeyOf(item) === rowEndpointKey)) {
      rowEndpointKey = rowEndpoints[0] ? endpointKeyOf(rowEndpoints[0]) : '';
    }
  });

  $effect(() => {
    if (mode !== 'create') return;
    const allowed = createFamily === 'agent_resource' ? eligibleAgentRoutes : eligibleNativeRoutes;
    if (route && !allowed.some((item) => item.slug === route)) route = '';
  });

  // Bidirectional sync for structured managed agent fields <-> JSON
  const parsedAgentDef = $derived(parseJsonObject(agentDefinition));
  const invalidAgentJson = $derived(Boolean(agentDefinition.trim()) && parsedAgentDef === null);

  $effect(() => {
    if (agentDefinition !== lastSyncedAgentJson) {
      lastSyncedAgentJson = agentDefinition;
      const parsed = parseJsonObject(agentDefinition);
      if (parsed) {
        agentDescription = typeof parsed.description === 'string' ? parsed.description : '';
        agentInstruction = typeof parsed.system_instruction === 'string' ? parsed.system_instruction : '';
      }
    }
  });

  function updateAgentField(key: 'description' | 'system_instruction', next: string) {
    if (key === 'description') agentDescription = next;
    else agentInstruction = next;
    const base = parseJsonObject(agentDefinition) ?? {};
    const merged: Record<string, unknown> = { ...base };
    if (next.trim()) merged[key] = next;
    else delete merged[key];
    const serialized = JSON.stringify(merged, null, 2);
    lastSyncedAgentJson = serialized;
    agentDefinition = serialized;
  }

  function switchMode(next: string) {
    mode = next as ResourceDrawerMode;
    clearOutput();
    body = '{}';
    query = '{}';
    upload = false;
    files = [];
    filePickerKey += 1;
  }

  function selectNativeFormOption() {
    body = '{}';
    query = '{}';
    upload = false;
    files = [];
    filePickerKey += 1;
    clearOutput();
  }

  async function runAgent(action: AgentAction) {
    if (busy || stale) return;
    const targetRoute = isCreate ? route : (resource?.route ?? '');
    const targetId = isCreate ? '' : (resource?.id ?? '');
    const fingerprint = action === 'create' ? agentSubmissionFingerprint(targetRoute, agentDefinition) : null;
    if (fingerprint && !agentMutation.check(fingerprint)) return focusFormError(drawerEl);
    const prepared = prepareAgentRequest({
      action,
      apiKey: sessionKey.value,
      route: targetRoute,
      id: targetId,
      body: agentDefinition
    });
    if (!agentMutation.check(prepared)) return;

    const owner = new AbortController();
    controller = owner;
    resultText = '';
    resultNotice = '';
    clearDownload();

    const accept = (response: Awaited<ReturnType<typeof runAgentRequest>>) => {
      changed = false;
      resultText = response.text;
      resultNotice = response.text ? '' : action === 'delete' ? 'Resource deleted.' : 'Operation completed.';
      if (action === 'create') {
        notify('Managed agent created.');
        onChanged();
      } else if (action === 'delete') {
        notify('Managed agent deleted.');
        onChanged();
      }
    };
    const feedback = {
      key: action,
      failure: (cause: unknown) => {
        if (owner.signal.aborted) return '';
        return errorMessage(cause, 'The resource request could not be completed.');
      }
    };
    if (fingerprint) {
      await agentMutation.submit(
        [fingerprint.value, sessionKey.value.trim()],
        (_intent, submissionKey) => runAgentRequest(prepared.value, { submissionKey, signal: owner.signal }),
        accept,
        feedback
      );
    } else {
      await agentMutation.run(() => runAgentRequest(prepared.value, { signal: owner.signal }), accept, feedback);
    }
    if (controller === owner) controller = undefined;
  }

  async function executeNative(selected: NativeEndpoint, requestedId: string, requestedRoute: string) {
    if (busy || stale) return;
    const prepared = prepareNativeResourceRequest({
      endpoint: selected,
      apiKey: sessionKey.value,
      route: requestedRoute,
      id: requestedId,
      parents: [...parents],
      body,
      query,
      multipart,
      files: [...files]
    });
    if (!nativeMutation.check(prepared)) return;

    const owner = new AbortController();
    controller = owner;
    resultText = '';
    resultNotice = '';
    clearDownload();

    const accept = (response: NativeResourceResult) => {
      if (response.download) {
        downloadUrl = URL.createObjectURL(response.download);
        downloadName = `${requestedId || selected.kind}.bin`;
        downloadBytes = response.download.size;
        notify('File content is ready to download.');
        return;
      }
      changed = false;
      resultText = response.text;
      resultNotice = response.text
        ? ''
        : selected.action === 'delete'
          ? 'Resource deleted.'
          : 'Resource operation completed without a response body.';
      if (selected.method !== 'GET') {
        notify(
          selected.action === 'create'
            ? 'Resource created.'
            : selected.action === 'delete'
              ? 'Resource deleted.'
              : 'Resource operation completed.'
        );
        onChanged();
      }
    };
    const feedback = {
      key: selected.action,
      failure: (cause: unknown) => {
        if (owner.signal.aborted) return '';
        if (cause instanceof ResourceRequestError && cause.definitiveMutationRejection) nativeMutation.reset();
        return errorMessage(cause, 'The resource operation could not be completed.');
      }
    };

    if (selected.method === 'GET') {
      await nativeMutation.run(
        () => runNativeResourceRequest(prepared.value, { signal: owner.signal }),
        accept,
        feedback
      );
    } else {
      let fingerprint: string | undefined;
      const hashed = await nativeMutation.run(
        async () => {
          fingerprint = await nativeResourceFingerprint(prepared.value);
          owner.signal.throwIfAborted();
        },
        undefined,
        feedback
      );
      if (hashed && fingerprint !== undefined) {
        await nativeMutation.submit(
          [fingerprint, prepared.value.apiKey],
          (_input, submissionKey) => runNativeResourceRequest(prepared.value, { submissionKey, signal: owner.signal }),
          accept,
          feedback
        );
      }
    }
    if (controller === owner) controller = undefined;
  }

  async function handleInspect() {
    if (!resource) return;
    if (isAgentRow) {
      await runAgent('get');
    } else if (rowInspectEndpoint) {
      await executeNative(rowInspectEndpoint, resource.id, resource.route);
    }
  }

  async function handleDelete() {
    if (!resource) return;
    const confirmed = await confirmAction({
      title: `Delete ${stateTitle(resource.kind).toLowerCase()} ${resource.id}?`,
      body: 'This asks the provider to delete the resource.',
      confirmLabel: 'Delete resource',
      danger: true
    });
    if (!confirmed) return;
    if (isAgentRow) {
      await runAgent('delete');
    } else if (rowDeleteEndpoint) {
      await executeNative(rowDeleteEndpoint, resource.id, resource.route);
    }
  }

  async function handleRowActionSubmit(event: SubmitEvent) {
    event.preventDefault();
    if (!resource || !rowActionEndpoint) return;
    if (rowActionEndpoint.action === 'delete' || rowActionEndpoint.action === 'cancel') {
      const verb = rowActionEndpoint.action === 'delete' ? 'Delete' : 'Cancel';
      const confirmed = await confirmAction({
        title: `${verb} ${resource.id}?`,
        body: `This sends a ${rowActionEndpoint.action} request to the provider.`,
        confirmLabel: `${verb} resource`,
        danger: true
      });
      if (!confirmed) return;
    }
    await executeNative(rowActionEndpoint, resource.id, resource.route);
  }

  async function handleCreateSubmit(event: SubmitEvent) {
    event.preventDefault();
    if (createFamily === 'agent_resource') {
      await runAgent('create');
    } else if (createNativeEndpoint) {
      await executeNative(createNativeEndpoint, '', route);
    }
  }

  const dialogTitle = $derived(isCreate ? 'Create resource' : (resource?.id ?? 'Resource'));
  const dialogDescription = $derived(
    isCreate
      ? 'Create a managed agent or native provider resource on a published route.'
      : resource
        ? `${stateTitle(resource.kind)} · ${resource.route}`
        : undefined
  );
  const errorBanner = $derived(agentMutation.error || nativeMutation.error);
  const showSessionCredential = $derived(mode !== 'settlement');
</script>

<FormDialog
  title={dialogTitle}
  description={dialogDescription}
  placement="side"
  dismissOnBackdrop={!busy}
  {busy}
  dirty={changed}
  {onClose}
>
  <div class="drawer-body stack" bind:this={drawerEl}>
    {#if mode !== 'settlement' && !isAgentRow && mode !== 'action'}
      <QueryError query={contracts} title="Resource actions could not be loaded" />
    {/if}
    {#if showSessionCredential}
      <div class="credential-strip">
        <div class="credential-header">
          <span class="credential-caption">
            {#if sessionKey.value.trim()}
              <span class="saved-tag">Saved for session</span>
            {:else}
              Kept in memory for this session only
            {/if}
          </span>
          {#if sessionKey.value}
            <Button
              variant="quiet"
              small
              busy={false}
              disabled={busy}
              onclick={() => {
                sessionKey.clear();
              }}
            >
              Clear
            </Button>
          {/if}
        </div>
        <InputField
          label="Inference API key"
          type="password"
          autocomplete="off"
          placeholder="olp_…"
          bind:value={sessionKey.value}
          disabled={busy}
        />
      </div>
    {/if}

    {#if !isCreate && resource}
      {#if rowModeItems.length > 1}
        <SegmentedRadioGroup
          label="Resource action"
          name="resource-drawer-mode"
          value={mode}
          items={rowModeItems}
          hideLabel
          disabled={busy}
          onChange={switchMode}
        />
      {/if}

      {#if mode !== 'settlement'}
        <dl class="detail-list metadata-card">
          <dt>Status</dt>
          <dd><StatusBadge label={stateTitle(resource.state)} /></dd>
          <dt>Model</dt>
          <dd><code class="mono">{resource.upstream_model}</code></dd>
          <dt>Provider</dt>
          <dd>{resource.provider_name}</dd>
          <dt>Created</dt>
          <dd>{formatDate(resource.created_at)}</dd>
          <dt>Expires</dt>
          <dd>{resource.expires_at ? formatDate(resource.expires_at) : 'Never'}</dd>
        </dl>
      {/if}

      {#if mode === 'inspect'}
        {#if canInspectRow}
          {#if rowInspectEndpoint?.ancestors.length}
            <div class="stack">
              {#each rowInspectEndpoint.ancestors as ancestorKind, index (index)}
                <InputField
                  label={`${ancestorKind.replaceAll('_', ' ')} parent ID`}
                  class="mono"
                  bind:value={parents[index]}
                  placeholder={`${ancestorKind}_…`}
                  disabled={busy}
                  required
                />
              {/each}
            </div>
          {/if}
          <div class="form-actions">
            <Button
              variant="primary"
              busy={agentMutation.key === 'get' || nativeMutation.key === 'get'}
              disabled={busy || apiKeyMissing}
              onclick={handleInspect}
            >
              Inspect resource
            </Button>
            {#if busy}
              <Button variant="quiet" onclick={() => controller?.abort()}>Stop waiting</Button>
            {/if}
          </div>
        {:else}
          <p class="section-help">
            Live provider inspection is not available for {stateTitle(resource.kind)} resources.
          </p>
        {/if}
      {:else if mode === 'action'}
        <QueryView
          query={contracts}
          loading="Loading supported resource actions…"
          failure={errorMessage(contracts.error, 'Resource contracts could not be loaded.')}
          compact
          emptyWhen={rowEndpoints.length === 0}
        >
          {#snippet empty()}
            <p class="section-help">No native lifecycle actions are registered for {stateTitle(resource.kind)}.</p>
          {/snippet}
          <form class="stack" oninput={() => (changed = true)} onsubmit={handleRowActionSubmit}>
            <fieldset class="stack" disabled={busy}>
              <SelectField
                label="Action"
                options={rowEndpoints.map((item) => ({
                  value: endpointKeyOf(item),
                  label: `${stateTitle(item.action)} (${item.method} · ${item.surface})`
                }))}
                bind:value={rowEndpointKey}
                onchange={selectNativeFormOption}
              />
              {#if rowActionEndpoint}
                <code class="endpoint">{rowActionEndpoint.method} {rowActionEndpoint.pattern}</code>
                {#each rowActionEndpoint.ancestors as ancestorKind, index (index)}
                  <InputField
                    label={`${ancestorKind.replaceAll('_', ' ')} parent ID`}
                    class="mono"
                    bind:value={parents[index]}
                    placeholder={`${ancestorKind}_…`}
                    required
                  />
                {/each}
                <KeyValueField
                  label="Query parameters"
                  jsonLabel="Query parameters (JSON)"
                  showJson={false}
                  keyPlaceholder="limit"
                  valuePlaceholder="20"
                  bind:value={query}
                />
                {#if writesBody}
                  <KeyValueField
                    label="Parameters"
                    jsonLabel="Request body (JSON)"
                    showJson={false}
                    keyPlaceholder="key"
                    valuePlaceholder="value"
                    bind:value={body}
                  />
                  <Advanced label="Edit as JSON" defer={false}>
                    <JsonField
                      label="Request body (native JSON)"
                      rootType="object"
                      hint="Use native provider fields and gateway resource IDs."
                      template={'{}'}
                      bind:value={body}
                      rows={6}
                    />
                  </Advanced>
                {/if}
              {/if}
            </fieldset>
            <div class="form-actions">
              <Button
                variant={rowActionEndpoint?.action === 'delete' || rowActionEndpoint?.action === 'cancel'
                  ? 'danger'
                  : 'primary'}
                type="submit"
                busy={nativeMutation.busy}
                disabled={busy || apiKeyMissing || !rowActionEndpoint}
              >
                {rowActionEndpoint?.action === 'content'
                  ? 'Fetch file content'
                  : `${stateTitle(rowActionEndpoint?.action ?? 'run')} resource`}
              </Button>
              {#if busy}
                <Button variant="quiet" onclick={() => controller?.abort()}>Stop waiting</Button>
              {/if}
            </div>
          </form>
        </QueryView>
      {:else if mode === 'settlement'}
        <RetainedResourceControls bind:working={settlementBusy} {resource} {stale} changed={onChanged} />
      {:else if mode === 'delete'}
        {#if canDeleteRow}
          <Callout tone="warning">
            Deleting <code>{resource.id}</code> asks the upstream provider to remove this resource on route
            <code>{resource.route}</code>.
          </Callout>
          {#if rowDeleteEndpoint?.ancestors.length}
            <div class="stack">
              {#each rowDeleteEndpoint.ancestors as ancestorKind, index (index)}
                <InputField
                  label={`${ancestorKind.replaceAll('_', ' ')} parent ID`}
                  class="mono"
                  bind:value={parents[index]}
                  placeholder={`${ancestorKind}_…`}
                  disabled={busy}
                  required
                />
              {/each}
            </div>
          {/if}
          <div class="form-actions">
            <Button
              variant="danger"
              busy={agentMutation.key === 'delete' || nativeMutation.key === 'delete'}
              disabled={busy || apiKeyMissing}
              onclick={handleDelete}
            >
              Delete resource
            </Button>
            {#if busy}
              <Button variant="quiet" onclick={() => controller?.abort()}>Stop waiting</Button>
            {/if}
          </div>
        {:else}
          <p class="section-help">Deletion is not supported for {stateTitle(resource.kind)} resources.</p>
        {/if}
      {/if}
    {:else}
      <form class="stack" oninput={() => (changed = true)} onsubmit={handleCreateSubmit}>
        <fieldset class="stack" disabled={busy}>
          <SelectField
            label="Resource family"
            options={[
              { value: 'agent_resource', label: 'Managed agent' },
              ...createNativeOperations.map((value) => ({ value, label: stateTitle(value) }))
            ]}
            bind:value={createFamily}
            onchange={selectNativeFormOption}
          />

          {#if createFamily === 'agent_resource'}
            <QueryView
              query={routes}
              loading="Loading published routes…"
              failure={errorMessage(routes.error, 'Routes could not be loaded.')}
              compact
              emptyWhen={eligibleAgentRoutes.length === 0}
            >
              {#snippet empty()}
                <p class="section-help">Publish a strict Gemini managed-agent route to enable creation.</p>
              {/snippet}
              <SelectField
                label="Published route"
                placeholder="Choose a route"
                options={eligibleAgentRoutes.map((item) => ({ value: item.slug, label: item.slug }))}
                bind:value={route}
                required
              />
            </QueryView>

            {#if invalidAgentJson}
              <p class="section-help">Fix the JSON in Edit as JSON to resume editing structured fields here.</p>
            {:else}
              <InputField
                label="Description"
                placeholder="My agent"
                value={agentDescription}
                oninput={(event) => updateAgentField('description', event.currentTarget.value)}
              />
              <TextareaField
                label="System instruction"
                rows={4}
                placeholder="Give concise answers."
                value={agentInstruction}
                oninput={(event) => updateAgentField('system_instruction', event.currentTarget.value)}
              />
            {/if}

            <Advanced label="Edit as JSON" open={Boolean(agentMutation.fieldErrors.definition)} defer={false}>
              <JsonField
                label="Agent definition (JSON)"
                rootType="object"
                error={agentMutation.fieldErrors.definition}
                template={defaultAgentDefinition}
                rows={6}
                bind:value={agentDefinition}
              />
            </Advanced>
          {:else if createNativeEndpoint}
            {#if createFamilyEndpoints.length > 1}
              <SelectField
                label="Endpoint"
                options={createFamilyEndpoints.map((item) => ({
                  value: endpointKeyOf(item),
                  label: `${item.kind.replaceAll('_', ' ')} (${item.surface})`
                }))}
                bind:value={createEndpointKey}
                onchange={selectNativeFormOption}
              />
            {/if}
            <code class="endpoint">{createNativeEndpoint.method} {createNativeEndpoint.pattern}</code>
            {#if requiresRoute}
              <SelectField
                label="Published route"
                placeholder="Choose a route"
                options={eligibleNativeRoutes.map((item) => ({ value: item.slug, label: item.slug }))}
                required
                disabled={routes.isPending}
                bind:value={route}
              />
            {/if}
            {#each createNativeEndpoint.ancestors as ancestorKind, index (index)}
              <InputField
                label={`${ancestorKind.replaceAll('_', ' ')} parent ID`}
                class="mono"
                bind:value={parents[index]}
                placeholder={`${ancestorKind}_…`}
                required
              />
            {/each}
            {#if supportsMultipart && !requiresMultipart}
              <CheckField
                label="Upload a file instead of referencing an existing file"
                bind:checked={upload}
                onchange={(event) => {
                  if (createNativeEndpoint.kind === 'container_file' && event.currentTarget.checked) {
                    body = '{}';
                  }
                }}
              />
            {/if}
            {#if multipart}
              {#if createNativeEndpoint.kind !== 'container_file'}
                <KeyValueField
                  label="Multipart text fields"
                  jsonLabel="Multipart text fields (JSON)"
                  showJson={false}
                  keyPlaceholder="display_title"
                  valuePlaceholder="Enter value"
                  bind:value={body}
                />
              {/if}
              {#key filePickerKey}
                <FormField label={requiresMultipart ? 'Skill files' : 'Container file'} hint="4 MiB total." required>
                  {#snippet control(attributes)}
                    <input
                      {...attributes}
                      type="file"
                      multiple={requiresMultipart}
                      onchange={(event) => {
                        files = Array.from(event.currentTarget.files ?? []);
                      }}
                    />
                  {/snippet}
                </FormField>
              {/key}
            {:else}
              <KeyValueField
                label="Parameters"
                jsonLabel="Request body (JSON)"
                showJson={false}
                keyPlaceholder={createNativeEndpoint.kind === 'container_file' ? 'file_id' : 'key'}
                valuePlaceholder="value"
                bind:value={body}
              />
              <Advanced label="Edit as JSON" defer={false}>
                <JsonField
                  label="Request body (native JSON)"
                  rootType="object"
                  hint="Use native provider fields and gateway resource IDs."
                  template={createNativeEndpoint.kind === 'container_file' ? '{\n  "file_id": ""\n}' : '{}'}
                  bind:value={body}
                  rows={6}
                />
              </Advanced>
            {/if}
            {#if createNativeEndpoint.metered}
              <p class="section-help">May incur provider charges or storage.</p>
            {/if}
          {/if}
        </fieldset>

        <div class="form-actions">
          <Button
            variant="primary"
            type="submit"
            busy={agentMutation.key === 'create' || nativeMutation.key === 'create'}
            disabled={busy ||
              apiKeyMissing ||
              (createFamily === 'agent_resource'
                ? !eligibleAgentRoutes.some((item) => item.slug === route)
                : !createNativeEndpoint || (requiresRoute && !route) || (multipart && !files.length))}
          >
            {createFamily === 'agent_resource' ? 'Create agent' : 'Create resource'}
          </Button>
          {#if busy}
            <Button variant="quiet" onclick={() => controller?.abort()}>Stop waiting</Button>
          {/if}
        </div>
      </form>
    {/if}

    {#if busy}
      <p class="inline-status" role="status">Waiting for the resource operation…</p>
    {/if}
    <FormErrorSummary message={errorBanner} />
    {#if downloadUrl}
      <a class="button button-secondary" href={downloadUrl} download={downloadName}>
        Download file ({formatInteger(downloadBytes)} bytes)
      </a>
    {/if}
    {#if mode !== 'settlement'}
      <ResourceResponseSummary text={resultText} emptyMessage={resultNotice} />
    {/if}
  </div>
</FormDialog>

<style>
  .drawer-body {
    display: grid;
    gap: var(--space);
  }

  .credential-strip {
    display: grid;
    gap: var(--space-tight);
    padding: var(--space);
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
  }

  .credential-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    font-size: var(--text-caption);
  }

  .credential-caption {
    color: var(--foreground-muted);
  }

  .saved-tag {
    color: var(--success);
    font-weight: 500;
  }

  .metadata-card {
    padding: var(--space-tight) var(--space);
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-raised);
  }

  .endpoint {
    overflow-wrap: anywhere;
    font-size: var(--text-caption);
  }
</style>
