<script lang="ts">
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { stateTitle } from '#lib/format.js';
  import { listExposures } from './activityApi';
  import { agentKeys } from './agentKeys';
  import ListPager from './ListPager.svelte';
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
  <label class="form-field">
    API key UUID (optional) <input
      bind:value={key}
      pattern={'[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}'}
    />
  </label><button class="button button-secondary" type="submit">Filter</button>
</form>
<QueryView
  query={exposure}
  loading="Loading exposure…"
  updating={exposure.isFetching}
  emptyWhen={!exposure.isPlaceholderData && !exposure.data?.items.length}
>
  {#snippet empty()}
    <EmptyState title="No execution debit records" />
  {/snippet}
  <ScrollTable label="Provisional exposure" busy={exposure.isFetching}>
    <table class="data-table">
      <thead>
        <tr>
          <th scope="col">Dispatch / API key</th><th scope="col">State</th><th
            scope="col"
          >
            Currency
          </th><th scope="col">Provisional cost / charge</th><th scope="col">
            Observed cost / charge
          </th><th scope="col">Bound violation</th>
        </tr>
      </thead><tbody>
        {#each exposure.data?.items ?? [] as value (value.id)}<tr>
            <td>
              <code>{value.id}</code><br /><code>{value.api_key_id}</code>
            </td><td>{stateTitle(value.state)}</td><td>{value.currency}</td><td>
              {value.remaining_cost} / {value.remaining_charge}
            </td><td>{value.observed_cost} / {value.observed_charge}</td><td>
              {value.bound_violation ? 'Yes, investigate' : 'No'}
            </td>
          </tr>{/each}
      </tbody>
    </table>
  </ScrollTable>
</QueryView>
<ListPager {pagination} query={exposure} label="Provisional exposure pages" />
