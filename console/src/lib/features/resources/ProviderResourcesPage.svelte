<script lang="ts">
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import AgentResources from './AgentResources.svelte';
  import NativeResources from './NativeResources.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Menu from '#lib/components/Menu.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { apiKeyOptions, providerOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { formatDate, stateLabel, stateTitle } from '#lib/format.js';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { PROVIDER_RESOURCE_KINDS } from '#lib/management/enums.js';
  import { errorMessage } from '#lib/management/http.js';
  import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import ResourceDrawer, { type ResourceDrawerMode } from './ResourceDrawer.svelte';
  import { listProviderResources, resourceKeys, type ProviderResourceFilters } from './api';
  import { useSectionHeaderActions } from './sectionHeader';

  type ResourceKind = NonNullable<ProviderResourceFilters['kind']>;
  // Provider states are open-ended. Offer common values without excluding
  // native states or unresolved batch submissions.
  const stateSuggestions = [
    'active',
    'created',
    'ready',
    'processed',
    'queued',
    'validating',
    'in_progress',
    'running',
    'finalizing',
    'completed',
    'succeeded',
    'failed',
    'cancelling',
    'cancelled',
    'expired',
    'deleted',
    'submitting',
    'submission_unknown',
    'conflict',
    'uncertain',
    'not_accepted',
    'dispatching',
    'outcome_unknown'
  ];

  let providerRequest = $state<'agents' | 'native' | null>(null);
  let drawer = $state<{ resourceId: string | null; mode: ResourceDrawerMode } | null>(null);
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

  const selected = $derived(
    drawer?.resourceId ? (resources.data?.items.find((item) => item.id === drawer?.resourceId) ?? null) : null
  );
  const drawerOpen = $derived(drawer !== null && (drawer.mode === 'create' || selected !== null));
  const empty = $derived(resources.data?.items.length === 0 && paging.history.length === 0);

  function openCreate() {
    drawer = { resourceId: null, mode: 'create' };
  }

  function openRow(id: string, mode: Exclude<ResourceDrawerMode, 'create'>) {
    drawer = { resourceId: id, mode };
  }

  function closeDrawer() {
    drawer = null;
  }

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

  function clear() {
    kind = '';
    route = '';
    resourceState = '';
    apiKeyId = '';
    providerId = '';
    applied = { limit: DEFAULT_PAGE_SIZE };
    resetCursor(paging);
  }

  const inSectionLayout = useSectionHeaderActions(headerActions);
</script>

{#snippet headerActions()}
  <Button busy={resources.isFetching} onclick={() => resources.refetch()}>Refresh</Button>
  <Button variant="primary" onclick={openCreate}>Create resource</Button>
  <Menu label="More provider resource actions">
    <button type="button" onclick={() => (providerRequest = 'agents')}>List and manage agents</button>
    <button type="button" onclick={() => (providerRequest = 'native')}>List and manage native resources</button>
  </Menu>
{/snippet}

{#if !inSectionLayout}
  <PageTitle title="Provider resources" />
  <PageHeader title="Provider resources" actions={headerActions} />
{/if}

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
  <InputField label="State" list="resource-states" placeholder="All states" bind:value={resourceState} />
  <datalist id="resource-states">
    {#each stateSuggestions as value (value)}
      <option {value}>{stateTitle(value)}</option>
    {/each}
  </datalist>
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
    <Button type="submit">Apply filters</Button>
    <Button variant="quiet" onclick={clear}>Clear</Button>
  </div>
</form>

<QueryTable
  query={resources}
  rows={resources.data?.items}
  key={(item) => item.id}
  label="Provider resource results"
  loading="Loading provider resources…"
  columns={['ID', 'Kind', 'Route', 'Provider', 'API key', 'State', 'Expires', 'Updated', 'Actions']}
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
  {#snippet emptyAction()}
    <Button variant="primary" onclick={openCreate}>Create resource</Button>
  {/snippet}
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
      {#if item.retained_settlement}
        <small>
          Settlement {stateLabel(item.retained_settlement.state)}{item.retained_settlement.missing_evidence
            ? ' · usage evidence pending'
            : ''}
        </small>
      {/if}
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
    <td data-label="Actions">
      <Menu label={`Actions for ${item.id}`}>
        <button type="button" disabled={resources.isPlaceholderData} onclick={() => openRow(item.id, 'inspect')}>
          Inspect<span class="sr-only"> {item.id}</span>
        </button>
        <button type="button" disabled={resources.isPlaceholderData} onclick={() => openRow(item.id, 'action')}>
          Run action<span class="sr-only"> for {item.id}</span>
        </button>
        {#if item.retained_settlement}
          <button type="button" disabled={resources.isPlaceholderData} onclick={() => openRow(item.id, 'settlement')}>
            Settlement controls<span class="sr-only"> for {item.id}</span>
          </button>
        {/if}
        <hr />
        <button
          type="button"
          class="danger"
          disabled={resources.isPlaceholderData}
          onclick={() => openRow(item.id, 'delete')}
        >
          Delete<span class="sr-only"> {item.id}</span>
        </button>
      </Menu>
    </td>
  {/snippet}
</QueryTable>

{#if providerRequest}
  <FormDialog
    title="Provider API requests"
    placement="side"
    size="wide"
    busy={false}
    dirty={false}
    description="List resources available to your inference key or work with an ID outside the inventory."
    onClose={() => (providerRequest = null)}
  >
    {#if providerRequest === 'agents'}
      <AgentResources onChanged={() => void resources.refetch()} />
    {:else}
      <NativeResources onChanged={() => void resources.refetch()} />
    {/if}
  </FormDialog>
{:else if drawerOpen && drawer}
  {#key `${drawer.mode}:${drawer.resourceId ?? 'create'}`}
    <ResourceDrawer
      resource={selected}
      initialMode={drawer.mode}
      stale={resources.isPlaceholderData}
      onChanged={() => {
        void resources.refetch();
      }}
      onClose={closeDrawer}
    />
  {/key}
{/if}

<style>
  td code {
    overflow-wrap: anywhere;
    font-size: var(--text-caption);
  }
</style>
