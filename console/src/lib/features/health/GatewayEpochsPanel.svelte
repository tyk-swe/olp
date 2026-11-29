<script lang="ts">
  import { useAction } from '#lib/editing/action.svelte.js';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import {
    acknowledgeRequestMetadataGatewayEpoch,
    type Readiness,
    type RequestMetadataGatewayEpoch
  } from '#lib/features/health/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import {
    cursorPaginationProps,
    type CursorHistory
  } from '#lib/listing/pagination.js';
  import { type CursorPage } from '#lib/management/http.js';
  import { formatDate } from '#lib/format.js';

  let {
    epochs,
    pagination,
    readiness
  }: {
    epochs: CreateQueryResult<CursorPage<RequestMetadataGatewayEpoch>>;
    pagination: CursorHistory;
    readiness: CreateQueryResult<Readiness>;
  } = $props();

  const epochAction = useAction();
  const busyEpoch = $derived(epochAction.key);

  async function acknowledgeEpoch(processEpoch: string, gateway: string) {
    if (
      !(await confirmAction({
        title: `Acknowledge the unclean shutdown on ${gateway}?`,
        body: 'Use this once you’ve looked into it. The gap evidence stays on record.',
        confirmLabel: 'Acknowledge'
      }))
    )
      return;
    await epochAction.run(
      () => acknowledgeRequestMetadataGatewayEpoch(processEpoch),
      async () => {
        notify(
          `Epoch ${processEpoch} acknowledged. Historical completeness evidence remains retained.`
        );
        await Promise.all([epochs.refetch(), readiness.refetch()]);
      },
      {
        key: processEpoch,
        failure: (error) =>
          errorMessage(error, 'The epoch could not be acknowledged.')
      }
    );
  }
</script>

<section class="section" aria-labelledby="epochs-title">
  <div class="section-heading">
    <div>
      <h2 id="epochs-title">Unresolved gateway epochs</h2>
      <p class="section-help">
        An unclean shutdown keeps readiness degraded until an operator
        investigates and acknowledges it. Acknowledgement is audited and never
        deletes the retained loss or uncertainty evidence.
      </p>
    </div>
  </div>
  {#if epochAction.error}<div class="epoch-problem">
      <Callout tone="danger">{epochAction.error}</Callout>
    </div>{/if}
  <QueryView
    query={epochs}
    compact
    loading="Loading gateway epochs…"
    failure={errorMessage(epochs.error, 'Gateway epochs are unavailable.')}
    updating={epochs.isPlaceholderData}
    emptyWhen={epochs.data?.items.length === 0 &&
      pagination.history.length === 0}
  >
    {#snippet empty()}
      <EmptyState title="No unclean gateway epochs">
        Nothing is waiting for acknowledgement.
      </EmptyState>
    {/snippet}
    <ScrollTable
      label="Unresolved request metadata gateway epochs"
      busy={epochs.isPlaceholderData}
    >
      <table class="data-table">
        <caption class="sr-only">
          Unclean request metadata gateway process epochs awaiting operator
          acknowledgement
        </caption><thead>
          <tr>
            <th scope="col">Gateway</th><th scope="col">Lifecycle</th><th
              scope="col"
            >
              Writer
            </th><th scope="col">Accepted / persisted</th><th scope="col">
              Dropped / abandoned
            </th><th scope="col">Uncertain lower bound</th><th scope="col">
              Acknowledged
            </th><th scope="col"><span class="sr-only">Action</span></th>
          </tr>
        </thead><tbody>
          {#each epochs.data?.items ?? [] as epoch (epoch.process_epoch)}<tr>
              <td>
                <strong>{epoch.gateway_instance}</strong><code>
                  {epoch.process_epoch}
                </code>
              </td><td>
                Started {formatDate(epoch.started_at)}<small>
                  Detected {formatDate(
                    epoch.stale_detected_at ?? epoch.updated_at
                  )}
                </small><small>
                  {epoch.gracefully_closed_at
                    ? `Closed ${formatDate(epoch.gracefully_closed_at)}`
                    : 'Never closed gracefully'}
                </small>
              </td><td>
                <span class="badge {epoch.retrying ? 'warning' : ''}">
                  {epoch.retrying ? 'Retrying' : 'Not retrying'}
                </span><small>
                  {epoch.writer_closed ? 'Writer closed' : 'Writer open'}
                </small>
              </td><td>{epoch.accepted} / {epoch.persisted}</td><td>
                {epoch.dropped} / {epoch.abandoned}
              </td><td>{epoch.uncertain_event_lower_bound}</td><td>
                {epoch.acknowledged_at
                  ? formatDate(epoch.acknowledged_at)
                  : 'Not acknowledged'}{#if epoch.acknowledged_by}<small
                    class="mono"
                  >
                    {epoch.acknowledged_by}
                  </small>{/if}
              </td><td>
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  onclick={() =>
                    acknowledgeEpoch(
                      epoch.process_epoch,
                      epoch.gateway_instance
                    )}
                  disabled={Boolean(busyEpoch) || epochs.isPlaceholderData}
                  aria-busy={busyEpoch === epoch.process_epoch || undefined}
                >
                  {busyEpoch === epoch.process_epoch
                    ? 'Acknowledging…'
                    : 'Acknowledge epoch'}
                </button>
              </td>
            </tr>{/each}
        </tbody>
      </table>
    </ScrollTable>
    <CursorPagination
      {...cursorPaginationProps(
        pagination,
        epochs.isPlaceholderData ? null : epochs.data?.nextCursor
      )}
      label="Unresolved gateway epoch pages"
    />
  </QueryView>
</section>

<style>
  .epoch-problem {
    margin-bottom: 0.75rem;
  }
  .section-help {
    max-width: 48rem;
  }
  td small,
  td code {
    display: block;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    overflow-wrap: anywhere;
  }
</style>
