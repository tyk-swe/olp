<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { SECTION_COPY, SECTIONS } from '#lib/copy/glossary.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import type { ProjectMembership } from '#lib/domain/projects/api.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import ExportSinkDialog from './ExportSinkDialog.svelte';
  import ExportSinkHistory from './ExportSinkHistory.svelte';
  import MeteringDeliveryLookup from './MeteringDeliveryLookup.svelte';
  import { deleteExportSink, listExportSinks, updateExportSink, type ExportSink } from './api';
  import type { ExportSinkField } from './exportSinkDraft';
  import { observabilityKeys } from './api';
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
    canManageInstallation,
    canManageProjects,
    canMutate,
    memberships
  }: {
    canManageInstallation: boolean;
    canManageProjects: boolean;
    canMutate: (project: string | null | undefined) => boolean;
    memberships: ProjectMembership[];
  } = $props();

  const queryClient = useQueryClient();
  const rowAction = useAction();
  const saveAction = useMutation<ExportSinkField>(() =>
    queryClient.invalidateQueries({ queryKey: observabilityKeys.root })
  );
  const rowsBusy = $derived(saveAction.busy || rowAction.busy);
  const error = $derived(saveAction.error || rowAction.error);
  const sinks = createQuery(() => ({
    queryKey: observabilityKeys.sinks(),
    queryFn: ({ signal }) => listExportSinks(signal)
  }));
  let editorOpen = $state(false);
  let editingSink = $state<ExportSink | null>(null);
  let expanded = $state<{ sinkId: string; panel: 'gaps' | 'datasets' | 'delivery' } | null>(null);
  const streamTones: Record<string, string> = { failing: 'danger', pending: 'warning', idle: 'success' };
  const streamName = (stream = '') => sinkStreamLabels[stream] ?? stream;

  function openEditor(sink: ExportSink | null) {
    if (saveAction.busy) return;
    saveAction.reset();
    rowAction.dismiss();
    editingSink = sink;
    editorOpen = true;
  }

  function closeEditor() {
    editorOpen = false;
    editingSink = null;
  }

  function saved(updated: boolean) {
    closeEditor();
    notify(updated ? 'Sink updated' : 'Sink created');
  }

  async function toggleSink(sink: ExportSink) {
    if (!canMutate(sink.project_id)) return;
    saveAction.dismiss();
    await rowAction.run(
      () => updateExportSink(sink, { enabled: !sink.enabled }),
      async () => {
        await queryClient.invalidateQueries({ queryKey: observabilityKeys.root });
      },
      {
        key: `toggle:${sink.export_sink_id}`,
        failure: (cause) => errorMessage(cause, 'The sink could not be updated.')
      }
    );
  }

  async function removeSink(sink: ExportSink) {
    if (!canMutate(sink.project_id)) return;
    if (
      !(await confirmAction({
        title: `Delete ${sink.name}?`,
        body: 'Records stop exporting to this destination.',
        confirmLabel: 'Delete sink',
        danger: true
      }))
    )
      return;
    saveAction.dismiss();
    await rowAction.run(
      () => deleteExportSink(sink),
      async () => {
        notify('Sink deleted.');
        await queryClient.invalidateQueries({ queryKey: observabilityKeys.root });
      },
      {
        key: `delete:${sink.export_sink_id}`,
        failure: (cause) => errorMessage(cause, 'The sink could not be deleted.')
      }
    );
  }

  function togglePanel(sink: ExportSink, panel: 'gaps' | 'datasets' | 'delivery') {
    expanded =
      expanded?.sinkId === sink.export_sink_id && expanded.panel === panel
        ? null
        : { sinkId: sink.export_sink_id, panel };
  }
</script>

{#if error && !editorOpen}<Callout tone="danger">{error}</Callout>{/if}

{#if editorOpen}
  <ExportSinkDialog
    action={saveAction}
    {editingSink}
    {canManageInstallation}
    {memberships}
    {canMutate}
    onClose={closeEditor}
    {saved}
  />
{/if}

{#if canManageInstallation || canManageProjects}
  <div class="toolbar">
    <div class="page-actions">
      <Button variant="primary" onclick={() => openEditor(null)}>{SECTION_COPY.telemetryExports.createButton}</Button>
    </div>
  </div>
{/if}

<QueryView
  query={sinks}
  loading={SECTION_COPY.telemetryExports.loading}
  updating={sinks.isFetching}
  errorTitle={SECTION_COPY.telemetryExports.errorTitle}
  keepOnRefreshError
  emptyWhen={!sinks.data?.length}
>
  {#snippet empty()}
    <EmptyState title={SECTION_COPY.telemetryExports.emptyTitle}>
      Configure a telemetry export to stream usage, audit, or capture records to an external destination.
      {#snippet action()}
        {#if canManageInstallation || canManageProjects}
          <Button variant="primary" onclick={() => openEditor(null)}>
            {SECTION_COPY.telemetryExports.createButton}
          </Button>
        {/if}
      {/snippet}
    </EmptyState>
  {/snippet}
  <ScrollTable label={SECTIONS.telemetryExports} busy={sinks.isFetching}>
    <table class="data-table">
      <caption class="sr-only">Export sinks</caption>
      <thead>
        <tr>
          <th scope="col">Name</th><th scope="col">Type</th><th scope="col">Project</th><th scope="col">Streams</th><th
            scope="col"
          >
            Delivery
          </th><th scope="col">Enabled</th><th scope="col"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each sinks.data ?? [] as sink (sink.export_sink_id)}
          <tr>
            <td>
              <strong>{sink.name}</strong><small class="mono">{sink.destination}</small>
              {#if sinkSettingsSummary(sink)}<small>{sinkSettingsSummary(sink)}</small>{/if}
            </td>
            <td>{sinkTypeLabels[sink.type] ?? sink.type} · {sinkFormatLabel(sink)}</td>
            <td>{sink.project_id ? 'Project' : 'Installation-wide'}</td>
            <td>{sink.streams.map(streamName).join(', ')}</td>
            <td>
              {#each streamStatuses(sink) as status (status.stream)}
                {@const errorCodes = status.pending_error_codes ?? []}
                {@const state = streamState(status)}
                <div class="stream-status">
                  {streamName(status.stream)}
                  <span class="badge {streamTones[state] ?? ''}">{stateTitle(state)}</span>
                  <small>
                    {status.pending ?? 0} pending, {status.delivered_total ?? 0} delivered,
                    {status.failures_total ?? 0} failed, {status.gaps_total ?? 0} gaps
                  </small>
                  {#if errorCodes.length}<small>Errors: {errorCodes.join(', ')}</small>{/if}
                  {#if (status.pending ?? 0) > 0}<small>
                      {status.oldest_pending_at && Number.isFinite(Date.parse(status.oldest_pending_at))
                        ? `Lag about ${Math.round(lagSeconds(status))}s`
                        : 'Lag unknown'}
                    </small>{/if}
                  {#if status.last_success_at}<small>Last success {formatDate(status.last_success_at)}</small>{/if}
                  {#if status.last_attempt_at}<small>Last attempt {formatDate(status.last_attempt_at)}</small>{/if}
                </div>
              {/each}
            </td>
            <td>{sink.enabled ? 'Yes' : 'No'}</td>
            <td>
              <div class="page-actions">
                <Button
                  small
                  variant="quiet"
                  aria-expanded={expanded?.sinkId === sink.export_sink_id && expanded.panel === 'gaps'}
                  onclick={() => togglePanel(sink, 'gaps')}
                >
                  Gaps
                </Button>
                {#if sink.format === 'cloudevents'}
                  <Button
                    small
                    variant="quiet"
                    aria-expanded={expanded?.sinkId === sink.export_sink_id && expanded.panel === 'delivery'}
                    onclick={() => togglePanel(sink, 'delivery')}
                  >
                    Delivery lookup
                  </Button>
                {/if}
                {#if sink.format === 'csv_gzip'}
                  <Button
                    small
                    variant="quiet"
                    aria-expanded={expanded?.sinkId === sink.export_sink_id && expanded.panel === 'datasets'}
                    onclick={() => togglePanel(sink, 'datasets')}
                  >
                    Datasets
                  </Button>
                {/if}
                {#if canMutate(sink.project_id)}
                  <Button small variant="quiet" disabled={rowsBusy} busy={false} onclick={() => openEditor(sink)}>
                    Edit
                  </Button>
                  <Button
                    small
                    variant="quiet"
                    disabled={rowsBusy}
                    busy={rowAction.key === `toggle:${sink.export_sink_id}`}
                    onclick={() => toggleSink(sink)}
                  >
                    {sink.enabled ? 'Disable' : 'Enable'}
                  </Button>
                  <Button
                    small
                    variant="quiet"
                    disabled={rowsBusy}
                    busy={rowAction.key === `delete:${sink.export_sink_id}`}
                    onclick={() => removeSink(sink)}
                  >
                    Delete
                  </Button>
                {/if}
              </div>
            </td>
          </tr>
          {#if expanded?.sinkId === sink.export_sink_id && expanded.panel === 'gaps'}
            <tr class="gap-row"><td colspan="7"><ExportSinkHistory sinkId={sink.export_sink_id} kind="gaps" /></td></tr>
          {/if}
          {#if expanded?.sinkId === sink.export_sink_id && expanded.panel === 'delivery'}
            <tr class="gap-row"><td colspan="7"><MeteringDeliveryLookup sinkId={sink.export_sink_id} /></td></tr>
          {/if}
          {#if expanded?.sinkId === sink.export_sink_id && expanded.panel === 'datasets'}
            <tr class="gap-row">
              <td colspan="7"><ExportSinkHistory sinkId={sink.export_sink_id} kind="datasets" /></td>
            </tr>
          {/if}
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</QueryView>

<style>
  .stream-status {
    font-size: var(--text-caption);
  }

  .stream-status + .stream-status {
    margin-top: 0.5rem;
  }
</style>
