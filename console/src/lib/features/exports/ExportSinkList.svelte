<script lang="ts">
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import ExportSinkHistory from './ExportSinkHistory.svelte';
  import MeteringDeliveryLookup from './MeteringDeliveryLookup.svelte';
  import type { ExportSink } from './api';
  import {
    lagSeconds,
    sinkFormatLabel,
    sinkSettingsSummary,
    sinkStreamLabels,
    sinkTypeLabels,
    streamState,
    streamStatuses
  } from './presentation';

  let {
    canCreate,
    onCreate,
    list,
    canMutate,
    busy,
    gapSinkId = $bindable(),
    datasetSinkId = $bindable(),
    onEdit,
    onToggle,
    onGaps,
    onDatasets,
    onRemove
  }: {
    canCreate: boolean;
    onCreate: () => void;
    list: {
      data?: ExportSink[];
      error: unknown;
      isError: boolean;
      isFetching: boolean;
      isPending: boolean;
      refetch: () => Promise<unknown>;
    };
    canMutate: (projectId: string | null | undefined) => boolean;
    busy: boolean;
    gapSinkId: string;
    datasetSinkId: string;
    onEdit: (sink: ExportSink) => void;
    onToggle: (sink: ExportSink) => void;
    onGaps: (sink: ExportSink) => void;
    onDatasets: (sink: ExportSink) => void;
    onRemove: (sink: ExportSink) => void;
  } = $props();
  let deliverySinkId = $state('');
  function toggleDelivery(sink: ExportSink) {
    deliverySinkId =
      deliverySinkId === sink.export_sink_id ? '' : sink.export_sink_id;
  }
  const streamTones: Record<string, string> = {
    failing: 'danger',
    pending: 'warning',
    idle: 'success'
  };
  const streamName = (stream = '') => sinkStreamLabels[stream] ?? stream;
</script>

{#if canCreate}<div class="toolbar">
    <p class="section-help">
      Send logs, traces and metrics to an OpenTelemetry collector or another
      endpoint.
    </p>
    <div class="page-actions">
      <button class="button button-primary" type="button" onclick={onCreate}>
        New sink
      </button>
    </div>
  </div>{/if}
<QueryView
  query={list}
  loading="Loading sinks…"
  updating={list.isFetching}
  errorTitle="Sinks are unavailable."
  keepOnRefreshError
  emptyWhen={!list.data?.length}
>
  {#snippet empty()}
    <EmptyState title="No telemetry sinks yet">
      Add a sink to send logs and traces to your own collector.
    </EmptyState>
  {/snippet}
  <ScrollTable label="Export sinks" busy={list.isFetching}>
    <table class="data-table">
      <thead>
        <tr>
          <th scope="col">Name</th><th scope="col">Type</th><th scope="col">
            Project
          </th><th scope="col">Streams</th><th scope="col">Delivery</th><th
            scope="col"
          >
            Enabled
          </th><th scope="col"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each list.data ?? [] as sink (sink.export_sink_id)}
          <tr>
            <td>
              <strong>{sink.name}</strong><small class="mono">
                {sink.destination}
              </small>{#if sinkSettingsSummary(sink)}<small>
                  {sinkSettingsSummary(sink)}
                </small>{/if}
            </td><td>
              {sinkTypeLabels[sink.type] ?? sink.type} · {sinkFormatLabel(sink)}
            </td><td>
              {sink.project_id ? 'Project' : 'Installation-wide'}
            </td><td>{sink.streams.map(streamName).join(', ')}</td><td>
              {#each streamStatuses(sink) as st (st.stream)}
                {@const errorCodes = st.pending_error_codes ?? []}
                {@const state = streamState(st)}
                <div class="stream-status">
                  {streamName(st.stream)}
                  <span class="badge {streamTones[state] ?? ''}">
                    {stateTitle(state)}
                  </span>
                  <small>
                    {st.pending ?? 0} pending, {st.delivered_total ?? 0} delivered,
                    {st.failures_total ?? 0} failed, {st.gaps_total ?? 0} gaps
                  </small>{#if errorCodes.length}<small>
                      Errors: {errorCodes.join(', ')}
                    </small>{/if}{#if (st.pending ?? 0) > 0}<small>
                      {st.oldest_pending_at &&
                      Number.isFinite(Date.parse(st.oldest_pending_at))
                        ? `Lag about ${Math.round(lagSeconds(st))}s`
                        : 'Lag unknown'}
                    </small>{/if}{#if st.last_success_at}<small>
                      Last success {formatDate(st.last_success_at)}
                    </small>{/if}{#if st.last_attempt_at}<small>
                      Last attempt {formatDate(st.last_attempt_at)}
                    </small>{/if}
                </div>
              {/each}
            </td><td>{sink.enabled ? 'Yes' : 'No'}</td><td>
              <div class="page-actions">
                <button
                  class="button button-quiet button-sm"
                  type="button"
                  aria-expanded={gapSinkId === sink.export_sink_id}
                  onclick={() => onGaps(sink)}
                >
                  Gaps
                </button>
                {#if sink.format === 'cloudevents'}
                  <button
                    class="button button-quiet button-sm"
                    type="button"
                    aria-expanded={deliverySinkId === sink.export_sink_id}
                    onclick={() => toggleDelivery(sink)}
                  >
                    Delivery lookup
                  </button>
                {/if}
                {#if sink.format === 'csv_gzip'}
                  <button
                    class="button button-quiet button-sm"
                    type="button"
                    aria-expanded={datasetSinkId === sink.export_sink_id}
                    onclick={() => onDatasets(sink)}
                  >
                    Datasets
                  </button>
                {/if}
                {#if canMutate(sink.project_id)}
                  <button
                    class="button button-quiet button-sm"
                    type="button"
                    disabled={busy}
                    onclick={() => onEdit(sink)}
                  >
                    Edit
                  </button>
                  <button
                    class="button button-quiet button-sm"
                    type="button"
                    disabled={busy}
                    onclick={() => onToggle(sink)}
                  >
                    {sink.enabled ? 'Disable' : 'Enable'}
                  </button>
                  <button
                    class="button button-quiet button-sm"
                    type="button"
                    disabled={busy}
                    onclick={() => onRemove(sink)}
                  >
                    Delete
                  </button>
                {/if}
              </div>
            </td>
          </tr>
          {#if gapSinkId === sink.export_sink_id}
            <tr class="gap-row">
              <td colspan="7">
                <ExportSinkHistory sinkId={sink.export_sink_id} kind="gaps" />
              </td>
            </tr>
          {/if}
          {#if deliverySinkId === sink.export_sink_id}
            <tr class="gap-row">
              <td colspan="7">
                <MeteringDeliveryLookup sinkId={sink.export_sink_id} />
              </td>
            </tr>
          {/if}
          {#if datasetSinkId === sink.export_sink_id}
            <tr class="gap-row">
              <td colspan="7">
                <ExportSinkHistory
                  sinkId={sink.export_sink_id}
                  kind="datasets"
                />
              </td>
            </tr>
          {/if}
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</QueryView>

<style>
  td small {
    display: block;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .stream-status {
    font-size: var(--text-caption);
  }

  .stream-status + .stream-status {
    margin-top: 0.5rem;
  }
</style>
