<script lang="ts">
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { formatCost, formatDate, stateLabel } from '#lib/format.js';
  import { listExportSinkFocusDatasets, listExportSinkGaps } from './api';
  import { observabilityKeys } from './api';
  import { focusDatasetStatus, sinkStreamLabels } from './presentation';
  let { sinkId, kind }: { sinkId: string; kind: 'gaps' | 'datasets' } = $props();
  const gapQuery = createQuery(() => ({
    queryKey: observabilityKeys.gaps(sinkId),
    queryFn: ({ signal }) => listExportSinkGaps(sinkId, signal),
    enabled: kind === 'gaps'
  }));
  let datasetCursors = $state<string[]>([]);
  const datasetCursor = $derived(datasetCursors.at(-1));
  const focusDatasets = createQuery(() => ({
    queryKey: observabilityKeys.focusDatasets(sinkId, datasetCursor),
    queryFn: ({ signal }) => listExportSinkFocusDatasets(sinkId, datasetCursor, signal),
    placeholderData: keepPreviousData,
    enabled: kind === 'datasets'
  }));
</script>

{#if kind === 'gaps'}
  <QueryView
    query={gapQuery}
    loading="Loading gaps…"
    errorTitle="Gap records are unavailable."
    compact
    emptyWhen={!gapQuery.data?.length}
  >
    {#snippet empty()}
      <EmptyState title="No export gaps recorded">
        Delivery gaps appear here if telemetry records are dropped or delayed during export.
      </EmptyState>
    {/snippet}
    <ul>
      {#each gapQuery.data ?? [] as gap (gap.id)}<li>
          {sinkStreamLabels[gap.stream] ?? gap.stream}: {gap.record_count}
          records from {formatDate(gap.first_occurred_at)} to {formatDate(gap.last_occurred_at)}, {stateLabel(
            gap.reason
          )}
        </li>{/each}
    </ul>
  </QueryView>
{:else}
  <QueryTable
    query={focusDatasets}
    rows={focusDatasets.data?.items}
    key={(dataset) => dataset.charge_date}
    label="Focus datasets"
    loading="Loading datasets…"
    errorTitle="Focus datasets are unavailable."
    retryLabel="Retry datasets"
    compact
    emptyWhen={!focusDatasets.isPlaceholderData && !focusDatasets.data?.items.length}
    emptyTitle="No datasets delivered yet"
    emptyText="Delivered FOCUS billing datasets for this sink will appear here once generated."
    columns={['Charge date', 'Revision', 'Delivered', 'Rows', 'Billed cost', 'Commitments', 'Status']}
  >
    {#snippet row(dataset)}
      <td class="mono">{dataset.charge_date}</td>
      <td>{dataset.revision}</td>
      <td>{dataset.delivered_at ? formatDate(dataset.delivered_at) : 'Pending'}</td>
      <td>{dataset.row_count}</td>
      <td>{formatCost(dataset.billed_cost, null)}</td>
      <td>
        {#if dataset.commitment_totals}
          <div>Purchased: {dataset.commitment_totals.purchased_cost}</div>
          <div>Allocated: {dataset.commitment_totals.allocated_cost}</div>
          <div>Unused: {dataset.commitment_totals.unused_cost}</div>
          <div>
            {dataset.commitment_totals.provisional ? 'Provisional' : 'Closed'} · {dataset.commitment_totals.complete
              ? 'Complete'
              : 'Incomplete coverage'}
          </div>
        {:else}Unavailable{/if}
      </td>
      <td>{focusDatasetStatus(dataset)}</td>
    {/snippet}
  </QueryTable>
  <div class="form-actions" role="group" aria-label="Dataset pages">
    {#if datasetCursors.length > 0}
      <Button
        small
        busy={focusDatasets.isFetching}
        onclick={() => {
          datasetCursors = datasetCursors.slice(0, -1);
        }}
      >
        Newer datasets
      </Button>
    {/if}
    {#if focusDatasets.data?.nextCursor}
      <Button
        small
        busy={focusDatasets.isFetching}
        disabled={focusDatasets.isPlaceholderData}
        onclick={() => {
          const cursor = focusDatasets.data?.nextCursor;
          if (cursor) datasetCursors = [...datasetCursors, cursor];
        }}
      >
        Older datasets
      </Button>
    {/if}
  </div>
{/if}

<style>
  ul {
    display: grid;
    gap: 0.25rem;
    color: var(--foreground-muted);
  }

  .form-actions {
    margin-top: 0.75rem;
  }
</style>
