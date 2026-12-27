<script
  lang="ts"
  generics="Job extends { id: string; created_at: string; updated_at: string }, State extends CursorHistory & { route: string; jobState: string; apiKeyId: string; providerId: string }"
>
  import type { Snippet } from 'svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { apiKeyOptions, providerOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import type { ItemLabel } from '#lib/listing/filterStatus.js';
  import { filterOptions } from '#lib/listing/filters.js';
  import type { CursorHistory } from '#lib/listing/pagination.js';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';

  type Column =
    | string
    | {
        label: string;
        num?: boolean;
        hidden?: boolean;
        class?: string;
        sort?: 'ascending' | 'descending' | 'none' | 'other';
        header?: Snippet;
      };

  let {
    listState = $bindable(),
    states,
    filtersLabel,
    problem,
    blocked,
    query,
    onApply,
    onClear,
    resultsLabel,
    loading,
    columns,
    caption,
    emptyTitle,
    emptyText,
    filtering,
    itemLabel,
    failureMessage,
    pagesLabel,
    detailHref,
    viewLabel,
    afterStateFilters,
    trailingFilters,
    row: rowCells
  }: {
    listState: State;
    states: readonly string[];
    filtersLabel: string;
    problem: string | null;
    blocked: boolean;
    query: CreateQueryResult<CursorPage<Job>>;
    onApply: (event: SubmitEvent) => void;
    onClear: () => void;
    resultsLabel: string;
    loading: string;
    columns: readonly Column[];
    caption: string;
    emptyTitle: string;
    emptyText: string;
    filtering: boolean;
    itemLabel: ItemLabel;
    failureMessage: string;
    pagesLabel: string;
    detailHref: (job: Job) => string;
    viewLabel: (job: Job) => string;
    afterStateFilters?: Snippet;
    trailingFilters?: Snippet;
    row: Snippet<[Job, number]>;
  } = $props();

  const items = $derived(query.data?.items ?? []);
  const empty = $derived(!query.isPlaceholderData && items.length === 0 && listState.history.length === 0);
  const stateOptions = $derived(filterOptions(states, listState.jobState, stateTitle));
  const tableColumns = $derived<readonly Column[]>([
    ...columns,
    'Created',
    'Updated',
    { label: 'Actions', hidden: true }
  ]);
</script>

<form class="card filter-bar filters" aria-label={filtersLabel} onsubmit={onApply}>
  <FormField label="Route">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={routeSlugOptions} emptyLabel="All routes" bind:value={listState.route} />
    {/snippet}
  </FormField>
  <SelectField label="State" placeholder="All states" options={stateOptions} bind:value={listState.jobState} />
  {#if afterStateFilters}{@render afterStateFilters()}{/if}
  <FormField label="API key">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={apiKeyOptions} emptyLabel="All keys" bind:value={listState.apiKeyId} />
    {/snippet}
  </FormField>
  <FormField label="Provider">
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={providerOptions}
        emptyLabel="All providers"
        bind:value={listState.providerId}
      />
    {/snippet}
  </FormField>
  {#if trailingFilters}{@render trailingFilters()}{/if}
  <FormActions submit="Apply filters" onCancel={onClear} cancelLabel="Clear" />
</form>

{#if problem}
  <div class="job-problem">
    <Callout tone="danger">{problem}</Callout>
  </div>
{/if}

{#if !blocked}
  <div class="job-results">
    <QueryTable
      {query}
      rows={items}
      key={(job) => job.id}
      label={resultsLabel}
      {loading}
      columns={tableColumns}
      {caption}
      {emptyTitle}
      {emptyText}
      emptyWhen={empty}
      {filtering}
      {itemLabel}
      failure={errorMessage(query.error, failureMessage)}
      busy={query.isPlaceholderData}
      pages={empty ? undefined : { state: listState, next: query.data?.nextCursor, label: pagesLabel }}
    >
      {#snippet row(job, index)}
        {@render rowCells(job, index)}
        <td>{formatDate(job.created_at)}</td>
        <td>{formatDate(job.updated_at)}</td>
        <td class="job-action">
          <a class="button button-secondary button-sm" href={detailHref(job)} aria-label={viewLabel(job)}>View</a>
        </td>
      {/snippet}
    </QueryTable>
  </div>
{/if}

<style>
  .job-problem {
    margin-top: 1rem;
  }
  .filters {
    padding: var(--pad-card);
  }
  .filters :global(.form-field) {
    flex: 1 1 11rem;
  }
  .job-results {
    margin-top: 1.5rem;
  }
  .job-results :global(.scroll-table) {
    margin-top: 0;
  }
  .job-results :global(td strong),
  .job-results :global(td small) {
    display: block;
  }
</style>
