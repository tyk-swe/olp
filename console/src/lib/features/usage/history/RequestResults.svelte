<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';

  import RequestFilters from './RequestFilters.svelte';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import RequestResultsList from './RequestResultsList.svelte';
  import type { RequestListState } from '#lib/features/usage/history/requestListState.js';

  import { downloadBlob } from '#lib/download.js';
  import { readResult } from '#lib/editing/result.js';
  import { exportRequestsCsv, exportRequestsJsonl, type JsonlExportFormat } from '#lib/features/usage/history/api.js';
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

  let exporting = $state(false);
  let exportingJsonl = $state(false);
  let exportError = $state('');

  async function exportCsv() {
    if (exporting) return;
    exporting = true;
    exportError = '';
    const result = await readResult(() => exportRequestsCsv(listState.applied));
    exporting = false;
    if (!result.ok) {
      exportError = errorMessage(result.error, 'The export could not be created.');
      return;
    }
    downloadBlob(new Blob([result.value], { type: 'text/csv' }), 'olp-requests.csv');
  }

  async function exportJsonl(format: JsonlExportFormat = 'eval_record') {
    if (exportingJsonl) return;
    exportingJsonl = true;
    exportError = '';
    const result = await readResult(() => exportRequestsJsonl(listState.applied, format));
    exportingJsonl = false;
    if (!result.ok) {
      exportError = errorMessage(result.error, 'The JSONL export could not be created.');
      return;
    }
    downloadBlob(new Blob([result.value], { type: 'application/x-ndjson' }), 'olp-requests.jsonl');
  }
</script>

<RequestFilters bind:listState onApply={applyFilters} onReset={resetFilters} {onStatusClassChange} />

{#if problem}<Callout tone="danger">{problem}</Callout>{/if}
<RequestResultsList
  {requests}
  {listState}
  {queryProblem}
  {exporting}
  {exportingJsonl}
  {exportError}
  {pollInterval}
  {onPollChange}
  {onClearSession}
  onExport={exportCsv}
  onExportJsonl={exportJsonl}
/>
