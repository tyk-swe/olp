<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';

  import RequestFilters from './RequestFilters.svelte';
  import type { CursorPage } from '#lib/management/http.js';
  import RequestResultsList from './RequestResultsList.svelte';
  import { requestSearch, type RequestListState } from '#lib/features/usage/history/requestListState.js';

  import { useExportController } from '#lib/editing/exportController.svelte.js';
  import SaveLogsToDatasetDialog from '#lib/features/agents/publications/SaveLogsToDatasetDialog.svelte';
  import { exportRequestsCsv, exportRequestsJsonl, type JsonlExportFormat } from '#lib/features/usage/history/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { RequestListItem, RequestPollInterval } from '#lib/domain/requests/api.js';
  let {
    requests,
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
    requests: CreateQueryResult<CursorPage<RequestListItem>>;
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

  const role = useRole();
  const canSaveLogsToDataset = $derived(role.allows('POST /api/v1/evals/datasets/{dataset_id}/items/from-logs'));

  let saveLogsOpen = $state(false);
  const exports = useExportController({
    csv: { label: 'CSV', fallback: 'The export could not be created.' },
    jsonl: { label: 'JSONL', fallback: 'The JSONL export could not be created.' }
  });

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
      fetch: (signal) => exportRequestsCsv(listState.applied, signal),
      filename: 'olp-requests.csv',
      type: 'text/csv'
    });
  }

  function exportJsonl(format: JsonlExportFormat = 'eval_record') {
    void exports.run('jsonl', {
      fetch: (signal) => exportRequestsJsonl(listState.applied, format, signal),
      filename: 'olp-requests.jsonl',
      type: 'application/x-ndjson'
    });
  }
</script>

<RequestFilters bind:listState onApply={applyFilters} onReset={handleResetFilters} {onStatusClassChange} />

{#if problem}<Callout tone="danger">{problem}</Callout>{/if}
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
  onSaveToDataset={canSaveLogsToDataset ? () => (saveLogsOpen = true) : undefined}
/>

{#if saveLogsOpen}
  <SaveLogsToDatasetDialog filters={listState.applied} onClose={() => (saveLogsOpen = false)} />
{/if}
