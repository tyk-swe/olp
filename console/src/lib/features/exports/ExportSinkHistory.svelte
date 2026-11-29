<script lang="ts">
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { formatCost, formatDate, stateLabel } from '#lib/format.js';
  import { listExportSinkFocusDatasets, listExportSinkGaps } from './api';
  import { observabilityKeys } from './observabilityKeys';
  import { focusDatasetStatus, sinkStreamLabels } from './presentation';
  let { sinkId, kind }: { sinkId: string; kind: 'gaps' | 'datasets' } =
    $props();
  const gapQuery = createQuery(() => ({
    queryKey: observabilityKeys.gaps(sinkId),
    queryFn: ({ signal }) => listExportSinkGaps(sinkId, signal),
    enabled: kind === 'gaps'
  }));
  let datasetCursors = $state<string[]>([]);
  const datasetCursor = $derived(datasetCursors.at(-1));
  const focusDatasets = createQuery(() => ({
    queryKey: observabilityKeys.focusDatasets(sinkId, datasetCursor),
    queryFn: ({ signal }) =>
      listExportSinkFocusDatasets(sinkId, datasetCursor, signal),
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
      <EmptyState title="No export gaps recorded" />
    {/snippet}
    <ul>
      {#each gapQuery.data ?? [] as gap (gap.id)}<li>
          {sinkStreamLabels[gap.stream] ?? gap.stream}: {gap.record_count}
          records from {formatDate(gap.first_occurred_at)} to {formatDate(
            gap.last_occurred_at
          )}, {stateLabel(gap.reason)}
        </li>{/each}
    </ul>
  </QueryView>
{:else}
  <QueryView
    query={focusDatasets}
    loading="Loading datasets…"
    updating={focusDatasets.isFetching}
    errorTitle="Focus datasets are unavailable."
    retryLabel="Retry datasets"
    compact
    emptyWhen={!focusDatasets.isPlaceholderData &&
      !focusDatasets.data?.items.length}
  >
    {#snippet empty()}
      <EmptyState title="No datasets delivered yet" />
    {/snippet}
    <ScrollTable label="Focus datasets" busy={focusDatasets.isFetching}>
      <table class="data-table">
        <thead>
          <tr>
            <th scope="col">Charge date</th><th scope="col">Revision</th><th
              scope="col"
            >
              Delivered
            </th><th scope="col">Rows</th><th scope="col">Billed cost</th><th
              scope="col"
            >
              Commitments
            </th><th scope="col">Status</th>
          </tr>
        </thead><tbody>
          {#each focusDatasets.data?.items ?? [] as dataset (dataset.charge_date)}
            <tr>
              <td class="mono">{dataset.charge_date}</td><td>
                {dataset.revision}
              </td><td>
                {dataset.delivered_at
                  ? formatDate(dataset.delivered_at)
                  : 'Pending'}
              </td><td>{dataset.row_count}</td><td>
                {formatCost(dataset.billed_cost, null)}
              </td><td>
                {#if dataset.commitment_totals}
                  <div>
                    Purchased: {dataset.commitment_totals.purchased_cost}
                  </div>
                  <div>
                    Allocated: {dataset.commitment_totals.allocated_cost}
                  </div>
                  <div>
                    Unused: {dataset.commitment_totals.unused_cost}
                  </div>
                  <div>
                    {dataset.commitment_totals.provisional
                      ? 'Provisional'
                      : 'Closed'} · {dataset.commitment_totals.complete
                      ? 'Complete'
                      : 'Incomplete coverage'}
                  </div>
                {:else}Unavailable{/if}
              </td><td>{focusDatasetStatus(dataset)}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
  </QueryView>
  <div class="form-actions" role="group" aria-label="Dataset pages">
    {#if datasetCursors.length > 0}
      <button
        class="button button-secondary button-sm"
        type="button"
        disabled={focusDatasets.isFetching}
        onclick={() => {
          datasetCursors = datasetCursors.slice(0, -1);
        }}
      >
        Newer datasets
      </button>
    {/if}
    {#if focusDatasets.data?.nextCursor}
      <button
        class="button button-secondary button-sm"
        type="button"
        disabled={focusDatasets.isFetching || focusDatasets.isPlaceholderData}
        onclick={() => {
          const cursor = focusDatasets.data?.nextCursor;
          if (cursor) datasetCursors = [...datasetCursors, cursor];
        }}
      >
        Older datasets
      </button>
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
