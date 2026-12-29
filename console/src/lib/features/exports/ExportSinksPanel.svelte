<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import { SECTION_COPY, SECTIONS } from '#lib/copy/glossary.js';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { lookupFrom } from '#lib/domain/entityLookup.svelte.js';
  import type { ProjectMembership } from '#lib/domain/projects/api.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import ExportSinkDialog from './ExportSinkDialog.svelte';
  import ExportSinkHistory from './ExportSinkHistory.svelte';
  import MeteringDeliveryLookup from './MeteringDeliveryLookup.svelte';
  import SinkTestAction from './SinkTestAction.svelte';
  import { deleteExportSink, listExportSinks, testExportSink, updateExportSink, type ExportSink } from './api';
  import type { ExportSinkField } from './exportSinkDraft';
  import { observabilityKeys } from './api';
  import {
    exportErrorLabel,
    lagSeconds,
    sinkSettingsSummary,
    sinkStreamLabels,
    sinkTypeAndFormatLabel,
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
  const projects = lookupFrom({
    get data() {
      return memberships;
    },
    isPending: false,
    isError: false
  });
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
  const streamTones: Record<string, StatusTone> = { failing: 'danger', pending: 'warning', idle: 'success' };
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

<QueryTable
  emptyText="Configure an export sink to stream usage, audit, or capture telemetry to an external destination."
  query={sinks}
  rows={sinks.data}
  key={(sink) => sink.export_sink_id}
  label={SECTIONS.telemetryExports}
  loading="Loading sinks…"
  updating={sinks.isFetching}
  busy={sinks.isFetching}
  errorTitle="Sinks are unavailable."
  keepOnRefreshError
  emptyWhen={!sinks.data?.length}
  emptyTitle={SECTION_COPY.telemetryExports.emptyTitle}
  columns={['Name', 'Type', 'Project', 'Streams', 'Delivery', 'State', { label: 'Actions', hidden: true }]}
>
  {#snippet emptyAction()}
    {#if canManageInstallation || canManageProjects}
      <Button variant="primary" onclick={() => openEditor(null)}>New sink</Button>
    {/if}
  {/snippet}
  {#snippet row(sink)}
    {@const projectName = projects.name(sink.project_id)}
    <td>
      <strong>{sink.name}</strong><small class="mono">{sink.destination}</small>
      {#if sinkSettingsSummary(sink)}<small>{sinkSettingsSummary(sink)}</small>{/if}
    </td>
    <td>{sinkTypeAndFormatLabel(sink)}</td>
    <td>
      {#if !sink.project_id}
        Installation-wide
      {:else if projectName}
        <EntityLink
          kind="project"
          id={sink.project_id}
          label={projectName}
          copy
          copyAriaLabel={`Copy project ID ${sink.project_id}`}
        />
      {:else}
        <EntityName id={sink.project_id} lookup={projects} inline />
      {/if}
    </td>
    <td>{sink.streams.map(streamName).join(', ')}</td>
    <td>
      {#each streamStatuses(sink) as status (status.stream)}
        {@const errorCodes = status.pending_error_codes ?? []}
        {@const state = streamState(status)}
        <div class="stream-status">
          {streamName(status.stream)}
          <StatusBadge label={stateTitle(state)} tone={streamTones[state] ?? 'neutral'} />
          <small>
            {status.pending ?? 0} pending, {status.delivered_total ?? 0} delivered,
            {status.failures_total ?? 0} failed, {status.gaps_total ?? 0} gaps
          </small>
          {#if errorCodes.length}<small>Errors: {errorCodes.map(exportErrorLabel).join(', ')}</small>{/if}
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
    <td>
      {#if sink.enabled}<StatusBadge tone="success" label="Enabled" />
      {:else}<StatusBadge label="Disabled" />{/if}
    </td>
    <td>
      <div class="page-actions">
        <Button
          small
          variant="quiet"
          srContext={`for ${sink.name}`}
          aria-expanded={expanded?.sinkId === sink.export_sink_id && expanded.panel === 'gaps'}
          onclick={() => togglePanel(sink, 'gaps')}
        >
          Gaps
        </Button>
        {#if sink.format === 'cloudevents'}
          <Button
            small
            variant="quiet"
            srContext={`for ${sink.name}`}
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
            srContext={`for ${sink.name}`}
            aria-expanded={expanded?.sinkId === sink.export_sink_id && expanded.panel === 'datasets'}
            onclick={() => togglePanel(sink, 'datasets')}
          >
            Datasets
          </Button>
        {/if}
        {#if canMutate(sink.project_id)}
          <SinkTestAction
            sinkName={sink.name}
            disabled={rowsBusy}
            runTest={(signal) => testExportSink(sink.export_sink_id, signal)}
          />
          <Button
            busy={false}
            small
            variant="quiet"
            disabled={rowsBusy}
            srContext={sink.name}
            onclick={() => openEditor(sink)}
          >
            Edit
          </Button>
          <Button
            busy={rowAction.key === `toggle:${sink.export_sink_id}`}
            small
            variant="quiet"
            disabled={rowsBusy}
            srContext={sink.name}
            onclick={() => toggleSink(sink)}
          >
            {sink.enabled ? 'Disable' : 'Enable'}
          </Button>
          <Button
            busy={rowAction.key === `delete:${sink.export_sink_id}`}
            small
            variant="quiet"
            disabled={rowsBusy}
            srContext={sink.name}
            onclick={() => removeSink(sink)}
          >
            Delete
          </Button>
        {/if}
      </div>
    </td>
  {/snippet}
  {#snippet detail(sink)}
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
  {/snippet}
</QueryTable>

<style>
  .stream-status {
    font-size: var(--text-caption);
  }

  .stream-status + .stream-status {
    margin-top: 0.5rem;
  }
</style>
