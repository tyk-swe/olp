<script lang="ts">
  import { onDestroy } from 'svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import { formatDate, formatInteger } from '#lib/format.js';
  import type { RequestFilters } from '#lib/domain/requests/api.js';
  import { parseAttributionParam } from '../attributionFilter.js';
  import {
    cancelRequestExport,
    createRequestExport,
    deleteRequestExport,
    downloadRequestExport,
    getExportFieldRestrictions,
    listRequestExports,
    type CreateRequestExportRequest,
    type ExportFieldRestrictions,
    type JsonlExportFormat,
    type RequestExportJob
  } from './api.js';

  type FormatOption = 'csv' | 'eval_record' | 'openai_messages';

  const POLL_INTERVAL_MS = 2500;

  let {
    filters,
    selectedCsvFields = $bindable<string[] | undefined>(undefined),
    selectedJsonlFields = $bindable<string[] | undefined>(undefined),
    onClose
  }: {
    filters: Omit<RequestFilters, 'cursor' | 'limit'>;
    selectedCsvFields?: string[];
    selectedJsonlFields?: string[];
    onClose?: () => void;
  } = $props();

  let restrictions = $state<ExportFieldRestrictions | null>(null);
  let restrictionsLoading = $state(true);
  let restrictionsError = $state<string | null>(null);

  let jobs = $state<RequestExportJob[]>([]);
  let jobsLoading = $state(true);
  let jobsError = $state<string | null>(null);
  let actionError = $state<string | null>(null);

  let selectedFormat = $state<FormatOption>('csv');
  let customSelection = $state<Record<FormatOption, string[] | null>>({
    csv: null,
    eval_record: null,
    openai_messages: null
  });

  let creating = $state(false);
  let busyJobId = $state<string | null>(null);
  let downloadingJobId = $state<string | null>(null);
  let jobsSectionEl = $state<HTMLDivElement | null>(null);

  const deniedSet = $derived(new Set(restrictions?.denied_fields ?? []));
  const payloadSet = $derived(new Set(restrictions?.payload_fields ?? []));
  const canReadPayloads = $derived(restrictions?.can_read_payloads ?? false);

  const formatFields = $derived.by(() => {
    const map = restrictions?.formats;
    if (!map) return [] as string[];
    return map[selectedFormat] ?? [];
  });

  function isFieldDenied(field: string): boolean {
    return deniedSet.has(field);
  }

  function isFieldPayloadBlocked(field: string): boolean {
    return !canReadPayloads && payloadSet.has(field);
  }

  function isFieldDisabled(field: string): boolean {
    return isFieldDenied(field) || isFieldPayloadBlocked(field);
  }

  const permittedFields = $derived(formatFields.filter((f) => !isFieldDisabled(f)));

  const activeFields = $derived.by(() => {
    const custom = customSelection[selectedFormat];
    if (custom === null) return permittedFields;
    return custom.filter((f) => !isFieldDisabled(f));
  });

  const activeFieldSet = $derived(new Set(activeFields));

  const hasActiveJobs = $derived(jobs.some((job) => job.status === 'queued' || job.status === 'running'));

  let pollTimer: ReturnType<typeof setInterval> | undefined;
  let loadController: AbortController | undefined;
  // A list response applies only if it was requested after whatever `jobs` already reflects.
  let listSequence = 0;
  let appliedSequence = 0;

  function stopPolling() {
    if (pollTimer !== undefined) {
      clearInterval(pollTimer);
      pollTimer = undefined;
    }
  }

  $effect(() => {
    if (hasActiveJobs) {
      if (pollTimer === undefined) {
        pollTimer = setInterval(() => {
          void refreshJobs(true);
        }, POLL_INTERVAL_MS);
      }
    } else {
      stopPolling();
    }
  });

  $effect(() => {
    const csvCustom = customSelection.csv;
    selectedCsvFields = csvCustom === null ? undefined : csvCustom.filter((f) => !isFieldDisabled(f));
    const jsonlKey: FormatOption = selectedFormat === 'openai_messages' ? 'openai_messages' : 'eval_record';
    const jsonlCustom = customSelection[jsonlKey];
    selectedJsonlFields = jsonlCustom === null ? undefined : jsonlCustom.filter((f) => !isFieldDisabled(f));
  });

  onDestroy(() => {
    stopPolling();
    loadController?.abort();
  });

  async function loadInitial() {
    loadController?.abort();
    const controller = new AbortController();
    loadController = controller;
    restrictionsLoading = true;
    jobsLoading = true;
    restrictionsError = null;
    jobsError = null;
    const [restrictionsRes, jobsRes] = await Promise.allSettled([
      getExportFieldRestrictions(controller.signal),
      listRequestExports(controller.signal)
    ]);
    if (controller.signal.aborted) return;
    if (restrictionsRes.status === 'fulfilled') {
      restrictions = restrictionsRes.value;
    } else {
      restrictionsError = errorMessage(restrictionsRes.reason, 'Export field restrictions could not be loaded.');
    }
    restrictionsLoading = false;

    if (jobsRes.status === 'fulfilled') {
      jobs = jobsRes.value.items;
    } else {
      jobsError = errorMessage(jobsRes.reason, 'Export jobs could not be loaded.');
    }
    jobsLoading = false;
  }

  async function refreshJobs(silent = false) {
    if (!silent) {
      jobsLoading = true;
      jobsError = null;
    }
    const sequence = ++listSequence;
    try {
      const res = await listRequestExports();
      if (sequence > appliedSequence) {
        appliedSequence = sequence;
        jobs = res.items;
      }
    } catch (err) {
      if (!silent) {
        jobsError = errorMessage(err, 'Export jobs could not be refreshed.');
      }
    } finally {
      if (!silent) {
        jobsLoading = false;
      }
    }
  }

  void loadInitial();

  function applyJobChange(next: RequestExportJob[]) {
    appliedSequence = listSequence;
    jobs = next;
  }

  function toggleField(field: string) {
    if (isFieldDisabled(field)) return;
    const current = activeFields;
    const next = activeFieldSet.has(field)
      ? current.filter((f) => f !== field)
      : formatFields.filter((f) => !isFieldDisabled(f) && (activeFieldSet.has(f) || f === field));
    customSelection = { ...customSelection, [selectedFormat]: next };
  }

  function selectAllPermitted() {
    customSelection = { ...customSelection, [selectedFormat]: null };
  }

  function clearSelection() {
    customSelection = { ...customSelection, [selectedFormat]: [] };
  }

  const EXPORT_FILTER_KEYS = new Set([
    'route',
    'provider_id',
    'model',
    'api_key_id',
    'operation',
    'status_code',
    'status_class',
    'cache_result',
    'trace_id',
    'request_id',
    'error_class',
    'attribution_key',
    'attribution_value',
    'attribution_match',
    'session_id',
    'started_after',
    'started_before',
    'has_feedback',
    'feedback_min',
    'feedback_max',
    'search',
    'has_payload',
    'guardrail_id',
    'guardrail_outcome',
    'project_id'
  ]);

  function buildExportFilters(): CreateRequestExportRequest['filters'] {
    const out: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(filters)) {
      if (key === 'attribution' || !EXPORT_FILTER_KEYS.has(key)) continue;
      if (value !== undefined && value !== null && value !== '') {
        out[key] = value;
      }
    }
    const attributions = (filters.attribution ?? [])
      .map((raw) => raw.trim())
      .filter(Boolean)
      .map((raw) => {
        const parsed = parseAttributionParam(raw);
        return parsed.value ? { key: parsed.key, value: parsed.value } : { key: parsed.key };
      });
    if (attributions.length > 0) {
      out.attributions = attributions;
    }
    return out as CreateRequestExportRequest['filters'];
  }

  async function handleStartAsyncExport() {
    actionError = null;
    if (activeFields.length === 0) {
      actionError = 'Select at least one permitted column before starting an export.';
      return;
    }
    creating = true;
    try {
      const isJsonl = selectedFormat !== 'csv';
      const payload: CreateRequestExportRequest = {
        format: isJsonl ? 'jsonl' : 'csv',
        jsonl_format: isJsonl ? (selectedFormat as JsonlExportFormat) : undefined,
        fields: customSelection[selectedFormat] === null ? undefined : activeFields,
        filters: buildExportFilters()
      };
      const created = await createRequestExport(payload);
      applyJobChange([created, ...jobs.filter((j) => j.id !== created.id)]);
    } catch (err) {
      actionError = errorMessage(err, 'The export job could not be created.');
    } finally {
      creating = false;
    }
  }

  async function handleCancel(job: RequestExportJob) {
    actionError = null;
    busyJobId = job.id;
    try {
      const updated = await cancelRequestExport(job.id);
      applyJobChange(jobs.map((j) => (j.id === updated.id ? updated : j)));
    } catch (err) {
      actionError = errorMessage(err, 'The export job could not be cancelled.');
    } finally {
      busyJobId = null;
    }
  }

  async function handleDelete(job: RequestExportJob, index: number) {
    actionError = null;
    busyJobId = job.id;
    try {
      await deleteRequestExport(job.id);
      applyJobChange(jobs.filter((j) => j.id !== job.id));
      await focusAfterRemoval({
        index,
        getItems: () => jobsSectionEl?.querySelectorAll<HTMLElement>('.job-row button') ?? [],
        fallback: () => jobsSectionEl?.querySelector<HTMLElement>('button')
      });
    } catch (err) {
      actionError = errorMessage(err, 'The export job could not be deleted.');
    } finally {
      busyJobId = null;
    }
  }

  async function handleDownload(job: RequestExportJob) {
    actionError = null;
    downloadingJobId = job.id;
    try {
      const blob = await downloadRequestExport(job.id);
      const url = URL.createObjectURL(blob);
      try {
        const anchor = document.createElement('a');
        anchor.href = url;
        anchor.download = job.artifact_filename ?? `olp-requests-${job.id}.${job.format}.gz`;
        document.body.append(anchor);
        anchor.click();
        anchor.remove();
      } finally {
        URL.revokeObjectURL(url);
      }
    } catch (err) {
      actionError = errorMessage(err, 'The export artifact could not be downloaded.');
    } finally {
      downloadingJobId = null;
    }
  }

  function jobStatusTone(status: RequestExportJob['status']): StatusTone {
    switch (status) {
      case 'completed':
        return 'success';
      case 'running':
      case 'queued':
        return 'accent';
      case 'failed':
        return 'danger';
      case 'cancelled':
      case 'expired':
        return 'warning';
      default:
        return 'neutral';
    }
  }

  function jobFormatLabel(job: RequestExportJob): string {
    if (job.format === 'jsonl' && job.jsonl_format) {
      return `JSONL (${job.jsonl_format})`;
    }
    return job.format.toUpperCase();
  }
</script>

<section class="export-panel card" aria-label="Async exports and column selection">
  <div class="export-panel-header">
    <div>
      <h3>Exports &amp; columns</h3>
      <p class="muted">
        Choose columns for exports and launch background jobs for up to 50,000 matching requests (compressed `.gz`).
      </p>
    </div>
    {#if onClose}
      <Button small variant="secondary" onclick={onClose}>Close</Button>
    {/if}
  </div>

  {#if actionError}
    <Callout tone="danger">{actionError}</Callout>
  {/if}

  <div class="export-controls">
    <div class="format-selector" role="radiogroup" aria-label="Export format">
      <label class="format-option">
        <input type="radio" name="export-format" value="csv" bind:group={selectedFormat} />
        <span>CSV</span>
      </label>
      <label class="format-option">
        <input type="radio" name="export-format" value="eval_record" bind:group={selectedFormat} />
        <span>JSONL (eval_record)</span>
      </label>
      <label class="format-option">
        <input type="radio" name="export-format" value="openai_messages" bind:group={selectedFormat} />
        <span>JSONL (openai_messages)</span>
      </label>
    </div>

    <div class="export-launch-actions">
      <Button small onclick={handleStartAsyncExport} busy={creating} disabled={restrictionsLoading}>
        {creating ? 'Starting export…' : 'Start async export'}
      </Button>
    </div>
  </div>

  <div class="column-picker">
    <div class="column-picker-header">
      <span class="column-count">
        Columns ({activeFields.length} of {permittedFields.length} permitted selected)
      </span>
      <div class="column-picker-actions">
        <Button small variant="secondary" onclick={selectAllPermitted} disabled={restrictionsLoading}>
          Select all permitted
        </Button>
        <Button small variant="secondary" onclick={clearSelection} disabled={restrictionsLoading}>Clear</Button>
      </div>
    </div>

    {#if restrictionsLoading}
      <Skeleton label="Loading column restrictions" rows={2} />
    {:else if restrictionsError}
      <Callout tone="danger">{restrictionsError}</Callout>
    {:else}
      {#if deniedSet.size > 0}
        <p class="restriction-note muted">
          Installation-wide restricted fields are disabled and excluded from exports:
          <span class="mono">{[...deniedSet].join(', ')}</span>
        </p>
      {/if}
      <div class="column-grid">
        {#each formatFields as field (field)}
          {@const denied = isFieldDenied(field)}
          {@const payloadBlocked = isFieldPayloadBlocked(field)}
          {@const disabled = denied || payloadBlocked}
          <label class="column-item" class:column-disabled={disabled}>
            <input
              type="checkbox"
              checked={!disabled && activeFieldSet.has(field)}
              {disabled}
              onchange={() => toggleField(field)}
            />
            <span class="mono">{field}</span>
            {#if denied}
              <StatusBadge tone="warning" label="Restricted" title="Blocked by installation export policy" />
            {:else if payloadBlocked}
              <StatusBadge tone="neutral" label="Payload" title="Requires payload read access" />
            {/if}
          </label>
        {/each}
      </div>
    {/if}
  </div>

  <div class="jobs-section" bind:this={jobsSectionEl}>
    <div class="jobs-header">
      <h4>Export jobs</h4>
      <div class="jobs-header-actions">
        {#if hasActiveJobs}
          <span class="muted">Polling live…</span>
        {/if}
        <Button small variant="secondary" onclick={() => void refreshJobs(false)} busy={jobsLoading}>Refresh</Button>
      </div>
    </div>

    {#if jobsError}
      <Callout tone="danger">{jobsError}</Callout>
    {:else if jobsLoading && jobs.length === 0}
      <Skeleton label="Loading export jobs" rows={2} />
    {:else if jobs.length === 0}
      <p class="muted">No async export jobs yet. Start one above to export up to 50,000 rows in the background.</p>
    {:else}
      <ul class="jobs-list" aria-label="Async export jobs">
        {#each jobs as job, index (job.id)}
          {@const isActive = job.status === 'queued' || job.status === 'running'}
          <li class="job-row">
            <div class="job-meta">
              <div class="job-title">
                <strong>{jobFormatLabel(job)}</strong>
                <StatusBadge tone={jobStatusTone(job.status)} label={job.status} />
                {#if job.cancel_requested && isActive}
                  <small class="muted">Cancelling…</small>
                {/if}
              </div>
              <div class="job-details muted">
                <span>Created {formatDate(job.created_at)}</span>
                <span>{formatInteger(job.row_count)} rows</span>
                <span>{job.effective_fields.length} columns</span>
                {#if job.expires_at && job.status === 'completed'}
                  <span>Expires {formatDate(job.expires_at)}</span>
                {/if}
              </div>
              {#if job.error_message}
                <small class="danger-text block">{job.error_message}</small>
              {/if}
            </div>
            <div class="job-actions">
              {#if job.status === 'completed'}
                <Button
                  small
                  srContext={`export ${job.id}`}
                  onclick={() => void handleDownload(job)}
                  busy={downloadingJobId === job.id}
                  disabled={busyJobId === job.id}
                >
                  {downloadingJobId === job.id ? 'Downloading…' : 'Download'}
                </Button>
              {/if}
              {#if isActive}
                <Button
                  small
                  variant="secondary"
                  srContext={`export ${job.id}`}
                  onclick={() => void handleCancel(job)}
                  busy={busyJobId === job.id}
                  disabled={job.cancel_requested}
                >
                  Cancel
                </Button>
              {:else}
                <Button
                  small
                  variant="secondary"
                  srContext={`export ${job.id}`}
                  onclick={() => void handleDelete(job, index)}
                  busy={busyJobId === job.id}
                >
                  Delete
                </Button>
              {/if}
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </div>
</section>

<style>
  .export-panel {
    display: flex;
    flex-direction: column;
    gap: 1rem;
    padding: 1rem 1.25rem;
    margin-bottom: 1rem;
    border: 1px solid var(--border, #d8dde6);
    border-radius: 8px;
    background: var(--surface, #fff);
  }

  .export-panel-header,
  .export-controls,
  .column-picker-header,
  .jobs-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }

  .export-panel-header h3,
  .jobs-header h4 {
    margin: 0;
  }

  .export-panel-header p {
    margin: 0.25rem 0 0;
    font-size: 0.875rem;
  }

  .format-selector {
    display: flex;
    flex-wrap: wrap;
    gap: 0.75rem;
  }

  .format-option {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    font-size: 0.875rem;
    cursor: pointer;
  }

  .column-picker {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }

  .column-count {
    font-size: 0.875rem;
    font-weight: 500;
  }

  .column-picker-actions,
  .jobs-header-actions,
  .job-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }

  .restriction-note {
    margin: 0;
    font-size: 0.8125rem;
  }

  .column-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(210px, 1fr));
    gap: 0.375rem 0.75rem;
    max-height: 220px;
    overflow-y: auto;
    padding: 0.5rem;
    border: 1px solid var(--border, #d8dde6);
    border-radius: 6px;
  }

  .column-item {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    font-size: 0.8125rem;
    cursor: pointer;
  }

  .column-disabled {
    opacity: 0.65;
    cursor: not-allowed;
  }

  .jobs-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }

  .job-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    padding: 0.625rem 0.75rem;
    border: 1px solid var(--border, #d8dde6);
    border-radius: 6px;
  }

  .job-meta {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .job-title,
  .job-details {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
    font-size: 0.875rem;
  }

  .job-details {
    font-size: 0.8125rem;
  }

  .block {
    display: block;
  }

  .danger-text {
    color: var(--danger, #c62828);
  }
</style>
