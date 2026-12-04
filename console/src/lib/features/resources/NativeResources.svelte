<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { routeQueries } from '#lib/domain/routes/queries.js';
  import { formatInteger, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import NativeResourceFields from './NativeResourceFields.svelte';
  import {
    ResourceRequestError,
    extractResourceJsonId,
    isGatewayResourceId
  } from './lifecycle';
  import {
    listNativeEndpoints,
    nativeResourceFingerprint,
    prepareNativeResourceRequest,
    runNativeResourceRequest,
    type NativeEndpoint,
    type NativeResourceResult
  } from './nativeLifecycle';
  import { resourceKeys } from './resourceKeys';

  const contracts = createQuery(() => ({
    queryKey: resourceKeys.contracts(),
    queryFn: ({ signal }) => listNativeEndpoints(signal)
  }));
  const routes = createQuery(routeQueries.all);
  const action = useMutation();
  let operation = $state('');
  let endpointKey = $state('');
  let apiKey = $state('');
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
  let controller: AbortController | undefined;

  const apiKeyMissing = $derived(!apiKey.trim());

  function clearDownload() {
    if (downloadUrl) URL.revokeObjectURL(downloadUrl);
    downloadUrl = downloadName = '';
    downloadBytes = 0;
  }

  usePrincipalLifetime(() => {
    controller?.abort();
    controller = undefined;
    clearDownload();
    apiKey = route = id = result = '';
    parents = ['', ''];
    body = query = '{}';
    files = [];
    filePickerKey += 1;
  });

  const operations = $derived([
    ...new Set((contracts.data ?? []).map((item) => item.operation))
  ]);
  const available = $derived(
    (contracts.data ?? []).filter((item) => item.operation === operation)
  );
  const endpoint = $derived(
    available.find((item) => key(item) === endpointKey)
  );
  const eligibleRoutes = $derived(
    (routes.data ?? []).filter(
      (item) =>
        (item.state === 'active' || endpoint?.action === 'list') &&
        item.latest_revision.operations.includes(operation)
    )
  );
  const writesBody = $derived(
    endpoint?.method === 'POST' || endpoint?.method === 'PATCH'
  );
  const requiresMultipart = $derived(
    endpoint?.operation === 'skill' && endpoint.action === 'create'
  );
  const supportsMultipart = $derived(
    requiresMultipart ||
      (endpoint?.kind === 'container_file' && endpoint.action === 'create')
  );
  const multipart = $derived(
    requiresMultipart || (supportsMultipart && upload)
  );
  const requiresRoute = $derived(
    endpoint?.action === 'create' && endpoint.ancestors.length === 0
  );

  const key = (item: NativeEndpoint) => `${item.method} ${item.pattern}`;

  $effect(() => {
    if (!operations.includes(operation)) operation = operations[0] ?? '';
    if (!available.some((item) => key(item) === endpointKey))
      endpointKey = available[0] ? key(available[0]) : '';
  });
  $effect(() => {
    if (route && !eligibleRoutes.some((item) => item.slug === route))
      route = '';
  });

  function selectEndpoint() {
    files = [];
    filePickerKey += 1;
    upload = false;
    body = query = '{}';
    result = '';
    action.dismiss();
    clearDownload();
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
      apiKey,
      route,
      id,
      parents: [...parents],
      body,
      query,
      multipart,
      files: [...files]
    });
    if (!action.check(prepared)) return;
    const owner = new AbortController();
    controller = owner;
    result = '';
    clearDownload();
    const accept = (response: NativeResourceResult) => {
      captureId(response.resourceId, selected.kind);
      if (response.download) {
        downloadUrl = URL.createObjectURL(response.download);
        downloadName = `${requestedId}.bin`;
        downloadBytes = response.download.size;
        notify('File content is ready to download.');
        return;
      }
      result = response.text;
      notify(
        response.text
          ? 'Resource operation completed.'
          : 'Resource operation completed without a response body.'
      );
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
        return errorMessage(
          cause,
          'The resource operation could not be completed.'
        );
      }
    };
    if (selected.method === 'GET') {
      await action.run(
        () =>
          runNativeResourceRequest(prepared.value, { signal: owner.signal }),
        accept,
        feedback
      );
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
          (_input, submissionKey) =>
            runNativeResourceRequest(prepared.value, {
              submissionKey,
              signal: owner.signal
            }),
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
    <p class="section-help">
      Create, inspect and manage retained resources using an inference API key.
      The key, request content and results stay in this page until you leave.
    </p>
  </div>
  <QueryView
    query={contracts}
    loading="Loading supported resource actions…"
    failure={errorMessage(
      contracts.error,
      'Resource contracts could not be loaded.'
    )}
    emptyWhen={!contracts.data?.length}
  >
    {#snippet empty()}
      <EmptyState title="No resource actions">
        The server has not published selectable resource lifecycle actions.
      </EmptyState>
    {/snippet}
    <form onsubmit={run}>
      <fieldset disabled={action.busy}>
        <div class="resource-fields">
          <FormField label="Resource family" error={undefined}>
            {#snippet control(attributes)}
              <select
                {...attributes}
                bind:value={operation}
                onchange={selectEndpoint}
              >
                {#each operations as value (value)}<option {value}>
                    {stateTitle(value)}
                  </option>{/each}
              </select>
            {/snippet}
          </FormField>
          <FormField label="Action" error={undefined}>
            {#snippet control(attributes)}
              <select
                {...attributes}
                bind:value={endpointKey}
                onchange={selectEndpoint}
              >
                {#each available as item (key(item))}<option value={key(item)}>
                    {stateTitle(item.action)} · {item.kind.replaceAll('_', ' ')} ({item.surface})
                  </option>{/each}
              </select>
            {/snippet}
          </FormField>
          <FormField label="Inference API key" error={undefined}>
            {#snippet control(attributes)}
              <input
                {...attributes}
                type="password"
                autocomplete="off"
                bind:value={apiKey}
                required
              />
            {/snippet}
          </FormField>
        </div>
        {#if endpoint}
          <NativeResourceFields
            {endpoint}
            {eligibleRoutes}
            routesPending={routes.isPending}
            routesError={routes.isError
              ? errorMessage(routes.error, 'Published routes are unavailable.')
              : null}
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
          <p class="inline-status" role="status">
            Waiting for the resource operation…
          </p>
          <button
            class="button button-quiet button-sm"
            type="button"
            onclick={() => controller?.abort()}
          >
            Stop waiting
          </button>
        </div>{/if}
    </form>
  </QueryView>
  {#if action.error}<Callout tone="danger">{action.error}</Callout>{/if}
  {#if downloadUrl}<a
      class="button button-secondary"
      href={downloadUrl}
      download={downloadName}
    >
      Download file ({formatInteger(downloadBytes)} bytes)
    </a>{/if}
  {#if result}
    <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard focus enables scrolling the complete result.) -->
    <pre
      class="code-block"
      aria-label="Native resource result"
      tabindex="0">{result}</pre>
  {/if}
</section>

<style>
  form,
  fieldset {
    display: grid;
    gap: var(--space);
  }

  fieldset {
    min-width: 0;
    margin: 0;
    padding: 0;
    border: 0;
  }

  .resource-fields {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 15rem), 1fr));
    gap: var(--space);
  }
</style>
