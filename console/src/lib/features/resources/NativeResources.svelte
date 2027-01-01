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
  import { routeQueries } from '#lib/domain/routes/api.js';
  import { stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import NativeDownloadLink from './NativeDownloadLink.svelte';
  import NativeResourceFields from './NativeResourceFields.svelte';
  import { extractResourceJsonId, isGatewayResourceId } from './lifecycle';
  import { useNativeResourceExecutor } from './nativeExecution.svelte.js';
  import { listNativeEndpoints, nativeEndpointCapabilities, nativeEndpointKey } from './nativeLifecycle';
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
  const nativeExecutor = useNativeResourceExecutor();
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
  const emptyRequest = JSON.stringify(['{}', '{}', []]);
  let savedRequest = $state(emptyRequest);
  const requestDraft = $derived(
    JSON.stringify([body, query, files.map((file) => [file.name, file.size, file.lastModified])])
  );
  const dirty = $derived(requestDraft !== savedRequest);
  registerFormDialogGuard({ dirty: () => dirty, busy: () => nativeExecutor.busy });
  guardUnsavedChanges(() => dirty || nativeExecutor.busy);

  const sessionKey = useResourceSessionKey(() => {
    nativeExecutor.abort();
    nativeExecutor.clearDownload();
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
  const endpoint = $derived(available.find((item) => nativeEndpointKey(item) === endpointKey));
  const eligibleRoutes = $derived(
    (routes.data ?? []).filter(
      (item) =>
        (item.state === 'active' || endpoint?.action === 'list') && item.latest_revision.operations.includes(operation)
    )
  );
  const capabilities = $derived(nativeEndpointCapabilities(endpoint, upload));

  $effect(() => {
    if (!operations.includes(operation))
      operation = contracts.data?.find((item) => item.action === 'list')?.operation ?? operations[0] ?? '';
    if (!available.some((item) => nativeEndpointKey(item) === endpointKey)) {
      const preferred = available.find((item) => item.action === 'list') ?? available[0];
      endpointKey = preferred ? nativeEndpointKey(preferred) : '';
    }
  });
  $effect(() => {
    if (route && !eligibleRoutes.some((item) => item.slug === route)) route = '';
  });

  function clearResponse() {
    result = '';
    nativeExecutor.dismiss();
    nativeExecutor.clearDownload();
  }

  function selectEndpoint() {
    savedRequest = emptyRequest;
    id = '';
    parents = ['', ''];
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
    if (nativeExecutor.busy || !endpoint) return;
    const selected = endpoint;
    const requestedId = id.trim();
    await nativeExecutor.execute(
      {
        endpoint: selected,
        apiKey: sessionKey.value,
        route: capabilities.requiresRoute || selected.action === 'list' ? route : '',
        id,
        parents: [...parents],
        body,
        query,
        multipart: capabilities.multipart,
        files: [...files]
      },
      {
        key: 'run',
        confirm:
          selected.action === 'delete' || selected.action === 'cancel'
            ? () => {
                const verb = stateTitle(selected.action);
                return confirmAction({
                  title: `${verb} ${requestedId}?`,
                  body: `This asks the provider to ${selected.action} the resource.`,
                  confirmLabel: `${verb} resource`,
                  danger: true
                });
              }
            : undefined,
        onStart: () => {
          result = '';
        },
        onResponse: (response) => {
          savedRequest = requestDraft;
          if (selected.method !== 'GET') onChanged();
          captureId(response.resourceId, selected.kind);
          if (response.download) return;
          result = response.text;
          notify(
            response.text ? 'Resource operation completed.' : 'Resource operation completed without a response body.'
          );
          const bodyId = extractResourceJsonId(response.text, selected.kind);
          if (bodyId) id = bodyId;
        },
        onError: (cause) => {
          captureId(cause.resourceId, selected.kind);
        }
      }
    );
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
      <fieldset class="stack" disabled={nativeExecutor.busy}>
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
              value: nativeEndpointKey(item),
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
          <ResourceCredential busy={nativeExecutor.busy} onChange={clearResponse} />
        </div>
        {#if endpoint}
          <NativeResourceFields
            {endpoint}
            {eligibleRoutes}
            routesPending={routes.isPending}
            routesError={routes.isError ? errorMessage(routes.error, 'Published routes are unavailable.') : null}
            onReloadRoutes={() => routes.refetch()}
            requiresRoute={capabilities.requiresRoute}
            writesBody={capabilities.writesBody}
            supportsMultipart={capabilities.supportsMultipart}
            requiresMultipart={capabilities.requiresMultipart}
            multipart={capabilities.multipart}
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
      {#if nativeExecutor.busy}<div class="form-actions">
          <p class="inline-status" role="status">Waiting for the resource operation…</p>
          <Button variant="quiet" small onclick={() => nativeExecutor.abort()}>Stop waiting</Button>
        </div>{/if}
    </form>
  </QueryView>
  <FormErrorSummary message={nativeExecutor.error} />
  <NativeDownloadLink download={nativeExecutor.download} />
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
