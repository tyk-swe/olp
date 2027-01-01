<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';

  import RequestFilters from './RequestFilters.svelte';
  import type { CursorPage } from '#lib/management/http.js';
  import RequestResultsList from './RequestResultsList.svelte';
  import TraceResultsList from './TraceResultsList.svelte';
  import SessionResultsList from './SessionResultsList.svelte';
  import {
    apiRequestFilters,
    requestSearch,
    type RequestListState,
    type RequestView
  } from '#lib/features/usage/history/requestListState.js';

  import { useExportController } from '#lib/editing/exportController.svelte.js';
  import SaveLogsToDatasetDialog from '#lib/features/agents/publications/SaveLogsToDatasetDialog.svelte';
  import RequestExportPanel from './RequestExportPanel.svelte';
  import { exportRequestsCsv, exportRequestsJsonl, type JsonlExportFormat } from '#lib/features/usage/history/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type {
    RequestListItem,
    RequestPollInterval,
    SessionSummary,
    TraceListItem
  } from '#lib/domain/requests/api.js';
  let {
    view = 'requests',
    requests,
    traces,
    sessions,
    listState = $bindable(),
    applyFilters,
    resetFilters,
    onStatusClassChange,
    onClearSession,
    pollInterval,
    onPollChange,
    problem,
    queryProblem
  }: {
    view?: RequestView;
    requests: CreateQueryResult<CursorPage<RequestListItem>>;
    traces?: CreateQueryResult<CursorPage<TraceListItem>>;
    sessions?: CreateQueryResult<CursorPage<SessionSummary>>;
    listState: RequestListState;
    applyFilters: (event: SubmitEvent) => void;
    resetFilters: () => void;
    onStatusClassChange: () => void;
    onClearSession?: () => void;
    pollInterval: RequestPollInterval;
    onPollChange: (interval: RequestPollInterval) => void;
    problem: string | null;
    queryProblem: string | null;
  } = $props();

  const exports = useExportController({
    csv: { label: 'CSV', fallback: 'The export could not be created.' },
    jsonl: { label: 'JSONL', fallback: 'The JSONL export could not be created.' }
  });
  const role = useRole();
  const canSaveLogsToDataset = $derived(role.allows('POST /api/v1/evals/datasets/{dataset_id}/items/from-logs'));
  const canManageAsyncExports = $derived(role.allows('POST /api/v1/requests/exports'));
  const exportFilters = $derived(apiRequestFilters(listState.applied));

  let saveLogsOpen = $state(false);
  let exportPanelOpen = $state(false);
  let selectedCsvFields = $state<string[] | undefined>(undefined);
  let selectedJsonlFields = $state<string[] | undefined>(undefined);

  $effect(() => {
    void listState.applied;
    void requestSearch(listState.applied);
    exports.reset();
  });

  function handleResetFilters() {
    exports.reset();
    resetFilters();
  }

  function exportCsv() {
    void exports.run('csv', {
      fetch: (signal) => exportRequestsCsv(exportFilters, signal, selectedCsvFields),
      filename: 'olp-requests.csv',
      type: 'text/csv'
    });
  }

  function exportJsonl(format: JsonlExportFormat = 'eval_record') {
    void exports.run('jsonl', {
      fetch: (signal) => exportRequestsJsonl(exportFilters, format, signal, selectedJsonlFields),
      filename: 'olp-requests.jsonl',
      type: 'application/x-ndjson'
    });
  }
</script>

<RequestFilters bind:listState onApply={applyFilters} onReset={handleResetFilters} {onStatusClassChange} />

{#if problem}<Callout tone="danger">{problem}</Callout>{/if}
{#if view === 'traces' && traces}
  <TraceResultsList {traces} {listState} {queryProblem} {pollInterval} {onPollChange} />
{:else if view === 'sessions' && sessions}
  <SessionResultsList {sessions} {listState} {queryProblem} {pollInterval} {onPollChange} />
{:else}
  {#if exportPanelOpen && canManageAsyncExports}
    <RequestExportPanel
      filters={exportFilters}
      bind:selectedCsvFields
      bind:selectedJsonlFields
      onClose={() => (exportPanelOpen = false)}
    />
  {/if}
  <RequestResultsList
    {requests}
    {listState}
    {queryProblem}
    exporting={exports.busy('csv')}
    exportingJsonl={exports.busy('jsonl')}
    exportErrors={exports.errors}
    {pollInterval}
    {onPollChange}
    {onClearSession}
    onExport={exportCsv}
    onExportJsonl={exportJsonl}
    {exportPanelOpen}
    onToggleExportPanel={canManageAsyncExports ? () => (exportPanelOpen = !exportPanelOpen) : undefined}
    onSaveToDataset={canSaveLogsToDataset ? () => (saveLogsOpen = true) : undefined}
  />
{/if}

{#if saveLogsOpen}
  <SaveLogsToDatasetDialog filters={exportFilters} onClose={() => (saveLogsOpen = false)} />
{/if}
