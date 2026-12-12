<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { stateTitle } from '#lib/format.js';
  import { listExposures } from './activityApi.js';
  import { agentKeys } from '#lib/features/agents/agentKeys.js';
  import ListPager from '#lib/features/agents/ListPager.svelte';

  let key = $state('');
  let filter = $state('');
  const pagination = $state(emptyCursorHistory());
  const exposure = createQuery(() => ({
    queryKey: agentKeys.exposures(filter, pagination.cursor),
    queryFn: ({ signal }) => listExposures(filter, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
</script>

<PageTitle title="Provisional exposure" />
<form
  class="filter-bar"
  onsubmit={(event) => {
    event.preventDefault();
    filter = key.trim();
    resetCursor(pagination);
  }}
>
  <InputField label="API key UUID (optional)" pattern={'[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}'} bind:value={key} />
  <Button type="submit">Filter</Button>
</form>
<QueryTable
  query={exposure}
  rows={exposure.data?.items}
  key={(value) => value.id}
  label="Provisional exposure"
  loading="Loading exposure…"
  emptyTitle="No execution debit records"
  columns={[
    'Dispatch / API key',
    'State',
    'Currency',
    'Provisional cost / charge',
    'Observed cost / charge',
    'Bound violation'
  ]}
>
  {#snippet row(value)}
    <td>
      <code>{value.id}</code><br /><code>{value.api_key_id}</code>
    </td>
    <td>{stateTitle(value.state)}</td>
    <td>{value.currency}</td>
    <td>{value.remaining_cost} / {value.remaining_charge}</td>
    <td>{value.observed_cost} / {value.observed_charge}</td>
    <td>{value.bound_violation ? 'Yes, investigate' : 'No'}</td>
  {/snippet}
</QueryTable>
<ListPager {pagination} query={exposure} label="Provisional exposure pages" />
