<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { routeQueries } from '#lib/domain/routes/api.js';
  import { formatInteger, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import NativeResourceFields from './NativeResourceFields.svelte';
  import { ResourceRequestError, extractResourceJsonId, isGatewayResourceId } from './lifecycle';
  import {
    listNativeEndpoints,
    nativeResourceFingerprint,
    prepareNativeResourceRequest,
    runNativeResourceRequest,
    type NativeEndpoint,
    type NativeResourceResult
  } from './nativeLifecycle';
  import { resourceKeys } from './api';

  import { changeResourceSelection } from './requestSelection.js';
  import ResourceCredential from './ResourceCredential.svelte';
  import { registerFormDialogGuard } from '#lib/components/FormDialog.svelte';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { useResourceSessionKey } from './sessionKey.svelte.js';

  const contracts = createQuery(() => ({
    queryKey: resourceKeys.contracts(),
    queryFn: ({ signal }) => listNativeEndpoints(signal)
  }));
  const routes = createQuery(routeQueries.all);
  let { onChanged = () => {} }: { onChanged?: () => void } = $props();
  const action = useMutation();
  let operation = $state('');
  let endpointKey = $state('');
  let route = $state('');
  let id = $state('');
  let parents = $state<string[]>(['', '']);
  let body = $state('{}');
  let query = $state('{}');
  let upload = $state(false);
  let files = $state<File[]>([]);
  let filePickerKey = $state(0);
  let result = $state('');
  let downloadUrl = $state('');
  let downloadName = $state('');
  let downloadBytes = $state(0);
  const emptyRequest = JSON.stringify(['{}', '{}', []]);
  let savedRequest = $state(emptyRequest);
  const requestDraft = $derived(
    JSON.stringify([body, query, files.map((file) => [file.name, file.size, file.lastModified])])
  );
  const dirty = $derived(requestDraft !== savedRequest);
  let controller: AbortController | undefined;
  registerFormDialogGuard({ dirty: () => dirty, busy: () => action.busy });
  guardUnsavedChanges(() => dirty || action.busy);

  function clearDownload() {
    if (downloadUrl) URL.revokeObjectURL(downloadUrl);
    downloadUrl = downloadName = '';
    downloadBytes = 0;
  }

  const sessionKey = useResourceSessionKey(() => {
    controller?.abort();
    controller = undefined;
    clearDownload();
    route = id = result = '';
    savedRequest = emptyRequest;
    parents = ['', ''];
    body = query = '{}';
    files = [];
    filePickerKey += 1;
  });

  const apiKeyMissing = $derived(!sessionKey.value.trim());

  const operations = $derived([...new Set((contracts.data ?? []).map((item) => item.operation))]);
  const available = $derived((contracts.data ?? []).filter((item) => item.operation === operation));
  const endpoint = $derived(available.find((item) => key(item) === endpointKey));
  const eligibleRoutes = $derived(
    (routes.data ?? []).filter(
      (item) =>
        (item.state === 'active' || endpoint?.action === 'list') && item.latest_revision.operations.includes(operation)
    )
  );
  const writesBody = $derived(endpoint?.method === 'POST' || endpoint?.method === 'PATCH');
  const requiresMultipart = $derived(endpoint?.operation === 'skill' && endpoint.action === 'create');
  const supportsMultipart = $derived(
    requiresMultipart || (endpoint?.kind === 'container_file' && endpoint.action === 'create')
  );
  const multipart = $derived(requiresMultipart || (supportsMultipart && upload));
  const requiresRoute = $derived(endpoint?.action === 'create' && endpoint.ancestors.length === 0);

  const key = (item: NativeEndpoint) => `${item.method} ${item.pattern}`;

  $effect(() => {
    if (!operations.includes(operation))
      operation = contracts.data?.find((item) => item.action === 'list')?.operation ?? operations[0] ?? '';
    if (!available.some((item) => key(item) === endpointKey)) {
      const preferred = available.find((item) => item.action === 'list') ?? available[0];
      endpointKey = preferred ? key(preferred) : '';
    }
  });
  $effect(() => {
    if (route && !eligibleRoutes.some((item) => item.slug === route)) route = '';
  });

  function clearResponse() {
    result = '';
    action.dismiss();
    clearDownload();
  }

  function selectEndpoint() {
    savedRequest = emptyRequest;
    files = [];
    filePickerKey += 1;
    upload = false;
    body = query = '{}';
    clearResponse();
  }

  function captureId(value: string | null | undefined, kind: string) {
    if (value && isGatewayResourceId(kind, value)) id = value;
  }

  async function run(event: SubmitEvent) {
    event.preventDefault();
    if (action.busy || !endpoint) return;
    const selected = endpoint;
    const requestedId = id.trim();
    const prepared = prepareNativeResourceRequest({
      endpoint: selected,
      apiKey: sessionKey.value,
      route: requiresRoute || selected.action === 'list' ? route : '',
      id,
      parents: [...parents],
      body,
      query,
      multipart,
      files: [...files]
    });
    if (!action.check(prepared)) return;
    if (selected.action === 'delete' || selected.action === 'cancel') {
      const verb = stateTitle(selected.action);
      if (
        !(await confirmAction({
          title: `${verb} ${requestedId}?`,
          body: `This asks the provider to ${selected.action} the resource.`,
          confirmLabel: `${verb} resource`,
          danger: true
        }))
      )
        return;
    }
    const owner = new AbortController();
    controller = owner;
    result = '';
    clearDownload();
    const accept = (response: NativeResourceResult) => {
      savedRequest = requestDraft;
      if (selected.method !== 'GET') onChanged();
      captureId(response.resourceId, selected.kind);
      if (response.download) {
        downloadUrl = URL.createObjectURL(response.download);
        downloadName = `${requestedId}.bin`;
        downloadBytes = response.download.size;
        notify('File content is ready to download.');
        return;
      }
      result = response.text;
      notify(response.text ? 'Resource operation completed.' : 'Resource operation completed without a response body.');
      const bodyId = extractResourceJsonId(response.text, selected.kind);
      if (bodyId) id = bodyId;
    };
    const feedback = {
      key: 'run',
      failure: (cause: unknown) => {
        if (owner.signal.aborted) return '';
        if (cause instanceof ResourceRequestError) {
          if (cause.definitiveMutationRejection) action.reset();
          captureId(cause.resourceId, selected.kind);
        }
        return errorMessage(cause, 'The resource operation could not be completed.');
      }
    };
    if (selected.method === 'GET') {
      await action.run(() => runNativeResourceRequest(prepared.value, { signal: owner.signal }), accept, feedback);
    } else {
      let fingerprint: string | undefined;
      const hashed = await action.run(
        async () => {
          fingerprint = await nativeResourceFingerprint(prepared.value);
          owner.signal.throwIfAborted();
        },
        undefined,
        feedback
      );
      if (hashed && fingerprint !== undefined) {
        await action.submit(
          [fingerprint, prepared.value.apiKey],
          (_input, submissionKey) => runNativeResourceRequest(prepared.value, { submissionKey, signal: owner.signal }),
          accept,
          feedback
        );
      }
    }
    if (controller === owner) controller = undefined;
  }
</script>

<section class="card stack-card" aria-labelledby="native-resources-title">
  <div>
    <h2 id="native-resources-title">Native resources</h2>
  </div>
  <QueryView
    query={contracts}
    loading="Loading supported resource actions…"
    failure={errorMessage(contracts.error, 'Resource contracts could not be loaded.')}
    emptyWhen={!contracts.data?.length}
  >
    {#snippet empty()}
      <EmptyState title="No resource actions">
        Connect a provider that supports native resource operations to run actions here.
      </EmptyState>
    {/snippet}
    <form class="stack" onsubmit={run}>
      <fieldset class="stack" disabled={action.busy}>
        <div class="resource-fields">
          <SelectField
            label="Resource family"
            options={operations.map((value) => ({ value, label: stateTitle(value) }))}
            value={operation}
            data-resource-selector
            onchange={(event) =>
              void changeResourceSelection(event.currentTarget, operation, dirty, (next) => {
                operation = next;
                selectEndpoint();
              })}
          />
          <SelectField
            label="Action"
            options={available.map((item) => ({
              value: key(item),
              label: `${stateTitle(item.action)} · ${item.kind.replaceAll('_', ' ')} (${item.surface})`
            }))}
            value={endpointKey}
            data-resource-selector
            onchange={(event) =>
              void changeResourceSelection(event.currentTarget, endpointKey, dirty, (next) => {
                endpointKey = next;
                selectEndpoint();
              })}
          />
          <ResourceCredential busy={action.busy} onChange={clearResponse} />
        </div>
        {#if endpoint}
          <NativeResourceFields
            {endpoint}
            {eligibleRoutes}
            routesPending={routes.isPending}
            routesError={routes.isError ? errorMessage(routes.error, 'Published routes are unavailable.') : null}
            onReloadRoutes={() => routes.refetch()}
            {requiresRoute}
            {writesBody}
            {supportsMultipart}
            {requiresMultipart}
            {multipart}
            {apiKeyMissing}
            {filePickerKey}
            bind:route
            bind:parents
            bind:id
            bind:query
            bind:body
            bind:upload
            bind:files
          />
        {/if}
      </fieldset>
      {#if action.busy}<div class="form-actions">
          <p class="inline-status" role="status">Waiting for the resource operation…</p>
          <Button variant="quiet" small onclick={() => controller?.abort()}>Stop waiting</Button>
        </div>{/if}
    </form>
  </QueryView>
  <FormErrorSummary message={action.error} />
  {#if downloadUrl}<a class="button button-secondary" href={downloadUrl} download={downloadName}>
      Download file ({formatInteger(downloadBytes)} bytes)
    </a>{/if}
  {#if result}
    <CodeBlock label="Native resource result">{result}</CodeBlock>
  {/if}
</section>

<style>
  .resource-fields {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 15rem), 1fr));
    gap: var(--space);
  }
</style>
