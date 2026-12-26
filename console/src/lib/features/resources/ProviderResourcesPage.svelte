<script lang="ts">
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { apiKeyOptions, providerOptions, routeSlugOptions } from '#lib/domain/options.js';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate, stateLabel, stateTitle } from '#lib/format.js';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { PROVIDER_RESOURCE_KINDS } from '#lib/management/enums.js';
  import { errorMessage } from '#lib/management/http.js';
  import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import AgentResources from './AgentResources.svelte';
  import NativeResources from './NativeResources.svelte';
  import RetainedResourceControls from './RetainedResourceControls.svelte';
  import RetrievalBindings from './RetrievalBindings.svelte';
  import { listProviderResources, type ProviderResourceFilters } from './api';
  import { resourceKeys } from './api';

  type ResourceKind = NonNullable<ProviderResourceFilters['kind']>;

  let selectedId = $state<string | null>(null);
  let kind = $state<ResourceKind | ''>('');
  let route = $state('');
  let resourceState = $state('');
  let apiKeyId = $state('');
  let providerId = $state('');

  let applied = $state<Omit<ProviderResourceFilters, 'cursor'>>({ limit: DEFAULT_PAGE_SIZE });
  const paging = $state(emptyCursorHistory());

  const resources = createQuery(() => ({
    queryKey: resourceKeys.page(applied, paging.cursor),
    queryFn: ({ signal }) => listProviderResources({ ...applied, cursor: paging.cursor }, signal),
    placeholderData: keepPreviousData
  }));
  const selected = $derived(resources.data?.items.find((item) => item.id === selectedId) ?? null);
  const empty = $derived(resources.data?.items.length === 0 && paging.history.length === 0);

  function apply(event: SubmitEvent) {
    event.preventDefault();
    applied = {
      limit: DEFAULT_PAGE_SIZE,
      kind: kind || undefined,
      route: route.trim() || undefined,
      state: resourceState.trim() || undefined,
      api_key_id: apiKeyId.trim() || undefined,
      provider_id: providerId.trim() || undefined
    };
    resetCursor(paging);
  }

  function reveal(node: HTMLElement) {
    node.scrollIntoView({ block: 'nearest' });
    node.focus({ preventScroll: true });
  }

  function clear() {
    kind = '';
    route = '';
    resourceState = '';
    apiKeyId = '';
    providerId = '';
    applied = { limit: DEFAULT_PAGE_SIZE };
    resetCursor(paging);
  }
</script>

<PageTitle title="Provider resources" />

<PageHeader title="Provider resources">
  {#snippet actions()}
    <Button busy={resources.isFetching} onclick={() => resources.refetch()}>Refresh</Button>
  {/snippet}
</PageHeader>
<AgentResources />
<NativeResources />
<RetrievalBindings />
<form class="filter-bar" aria-label="Provider resource filters" onsubmit={apply}>
  <SelectField
    label="Kind"
    placeholder="All kinds"
    options={PROVIDER_RESOURCE_KINDS.map((value) => ({ value, label: stateTitle(value) }))}
    bind:value={kind}
  />
  <FormField label="Route">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={routeSlugOptions} emptyLabel="All routes" bind:value={route} />
    {/snippet}
  </FormField>
  <InputField label="State" placeholder="All states" bind:value={resourceState} />
  <FormField label="API key">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={apiKeyOptions} emptyLabel="All keys" bind:value={apiKeyId} />
    {/snippet}
  </FormField>
  <FormField label="Provider">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={providerOptions} emptyLabel="All providers" bind:value={providerId} />
    {/snippet}
  </FormField>
  <div class="form-actions">
    <Button type="submit">Apply filters</Button><Button variant="quiet" onclick={clear}>Clear</Button>
  </div>
</form>
{#if selected}{#key selected.id}<div tabindex="-1" use:reveal>
      <RetainedResourceControls
        resource={selected}
        stale={resources.isPlaceholderData}
        changed={() => {
          void resources.refetch();
        }}
      />
    </div>{/key}{/if}
<QueryTable
  query={resources}
  rows={resources.data?.items}
  key={(item) => item.id}
  label="Provider resource results"
  loading="Loading provider resources…"
  columns={['ID', 'Kind', 'Route', 'Provider', 'API key', 'State', 'Expires', 'Updated']}
  caption="Provider resource mappings"
  emptyTitle="No provider resources found"
  emptyText="Adjust the filters above or create provider resources through a supported route to see them here."
  emptyWhen={empty}
  filtering={Boolean(applied.kind || applied.route || applied.state || applied.api_key_id || applied.provider_id)}
  itemLabel={['provider resource', 'provider resources']}
  failure={errorMessage(resources.error, 'Provider resources are unavailable.')}
  busy={resources.isPlaceholderData}
  pages={empty ? undefined : { state: paging, next: resources.data?.nextCursor, label: 'Provider resource pages' }}
>
  {#snippet row(item)}
    <td data-label="ID"><code>{item.id}</code></td>
    <td data-label="Kind">{stateTitle(item.kind)}</td>
    <td data-label="Route">{item.route}</td>
    <td data-label="Provider">
      {item.provider_name}<small>{item.upstream_model}</small>
    </td>
    <td data-label="API key">
      {item.api_key_name}<small class="mono">{item.api_key_id}</small>
    </td>
    <td data-label="State">
      <StatusBadge label={stateTitle(item.state)} />
      {#if item.retained_settlement}<small>
          Settlement {stateLabel(item.retained_settlement.state)}{item.retained_settlement.missing_evidence
            ? ' · usage evidence pending'
            : ''}
        </small><Button
          small
          disabled={resources.isPlaceholderData}
          srContext={`for ${item.id}`}
          onclick={() => {
            selectedId = item.id;
          }}
        >
          Settlement controls
        </Button>{/if}
      {#if item.settlement}
        <small>
          Settlement {stateLabel(item.settlement.state)} ·
          {item.settlement.settled_results}/{item.settlement.expected_results ?? '—'} settled · {item.settlement
            .uncertain_results} uncertain
        </small>
      {/if}
    </td>
    <td data-label="Expires">{item.expires_at ? formatDate(item.expires_at) : '—'}</td>
    <td data-label="Updated">{formatDate(item.updated_at)}</td>
  {/snippet}
</QueryTable>

<style>
  td code {
    overflow-wrap: anywhere;
    font-size: var(--text-caption);
  }
</style>
