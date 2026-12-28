<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { SECTION_COPY, SECTIONS } from '#lib/copy/glossary.js';
  import { apiKeyLookup } from '#lib/domain/entityLookup.svelte.js';
  import { apiKeyOptions } from '#lib/domain/options.js';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { stateTitle } from '#lib/format.js';
  import { listExposures } from './activityApi.js';
  import { agentKeys } from '#lib/features/agents/queries.js';

  let key = $state('');
  let filter = $state('');
  const pagination = $state(emptyCursorHistory());
  const apiKeys = apiKeyLookup();
  const exposure = createQuery(() => ({
    queryKey: agentKeys.exposures(filter, pagination.cursor),
    queryFn: ({ signal }) => listExposures(filter, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
</script>

<form
  novalidate
  class="filter-bar"
  onsubmit={(event) => {
    event.preventDefault();
    filter = key.trim().toLowerCase();
    resetCursor(pagination);
  }}
>
  <FormField label="API key (optional)">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={apiKeyOptions} emptyLabel="All API keys" bind:value={key} />
    {/snippet}
  </FormField>
  <Button type="submit">Filter</Button>
</form>
<QueryTable
  query={exposure}
  rows={exposure.data?.items}
  key={(value) => value.id}
  label={SECTIONS.pendingAgentSpend}
  loading={SECTION_COPY.pendingAgentSpend.loading}
  filtering={Boolean(filter)}
  itemLabel={[SECTION_COPY.pendingAgentSpend.itemSingular, SECTION_COPY.pendingAgentSpend.itemPlural]}
  emptyTitle={SECTION_COPY.pendingAgentSpend.emptyTitle}
  emptyText={SECTION_COPY.pendingAgentSpend.emptyText}
  columns={[
    SECTION_COPY.pendingAgentSpend.runColumn,
    'State',
    'Currency',
    SECTION_COPY.pendingAgentSpend.estimatedSpendColumn,
    SECTION_COPY.pendingAgentSpend.settledSpendColumn,
    SECTION_COPY.pendingAgentSpend.limitExceededColumn
  ]}
  pages={{
    state: pagination,
    next: exposure.data?.nextCursor,
    label: SECTION_COPY.pendingAgentSpend.pagesLabel,
    refresh: true
  }}
>
  {#snippet row(value)}
    <td>
      <code>{value.id}</code><br /><EntityName id={value.api_key_id} lookup={apiKeys} />
    </td>
    <td>{stateTitle(value.state)}</td>
    <td>{value.currency}</td>
    <td>{value.remaining_cost} / {value.remaining_charge}</td>
    <td>{value.observed_cost} / {value.observed_charge}</td>
    <td>{value.bound_violation ? 'Yes, investigate' : 'No'}</td>
  {/snippet}
</QueryTable>
