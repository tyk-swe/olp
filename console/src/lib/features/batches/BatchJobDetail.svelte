<script lang="ts">
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import RetainedResourceControls from '#lib/features/resources/RetainedResourceControls.svelte';
  import type { ProviderResource } from '#lib/features/resources/api.js';
  import { formatDate, formatErrorClass, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { batchJobTone } from './batchJobListState.js';
  import { batchJobKeys, previewBatchJobStream, type BatchJob, type BatchStreamKind } from './api.js';

  let {
    job,
    canOperate,
    canDownload,
    canRetry,
    actionBusy,
    actionError,
    onRefresh,
    onCancel,
    onRetry,
    onDownload,
    onSettlementChanged
  }: {
    job: BatchJob;
    canOperate: boolean;
    canDownload: boolean;
    canRetry: boolean;
    actionBusy: string | null;
    actionError: string | null;
    onRefresh: () => void;
    onCancel: () => void;
    onRetry: () => void;
    onDownload: (stream: BatchStreamKind) => void;
    onSettlementChanged: () => void;
  } = $props();

  type SecondaryTab = 'preview' | 'guardrails' | 'settlement';
  const secondaryTabs: readonly { id: SecondaryTab; label: string }[] = [
    { id: 'preview', label: 'Output & error preview' },
    { id: 'guardrails', label: 'Guardrails' },
    { id: 'settlement', label: 'Billing settlement' }
  ];
  const idPrefix = $props.id();
  let activeTab = $state<SecondaryTab>('preview');
  let previewStream = $state<BatchStreamKind>('output');
  const previewLimit = 20;

  function tabId(tab: SecondaryTab): string {
    return `${idPrefix}-tab-${tab}`;
  }

  function panelId(tab: SecondaryTab): string {
    return `${idPrefix}-panel-${tab}`;
  }

  function handleTabKeydown(event: KeyboardEvent & { currentTarget: HTMLButtonElement }, currentIndex: number) {
    if (event.altKey || event.ctrlKey || event.metaKey) return;
    let nextIndex: number | null = null;
    if (event.key === 'ArrowRight') {
      nextIndex = (currentIndex + 1) % secondaryTabs.length;
    } else if (event.key === 'ArrowLeft') {
      nextIndex = (currentIndex - 1 + secondaryTabs.length) % secondaryTabs.length;
    } else if (event.key === 'Home') {
      nextIndex = 0;
    } else if (event.key === 'End') {
      nextIndex = secondaryTabs.length - 1;
    }
    if (nextIndex === null) return;
    event.preventDefault();
    activeTab = secondaryTabs[nextIndex].id;
    const tabs = event.currentTarget.closest('[role="tablist"]')?.querySelectorAll<HTMLButtonElement>('[role="tab"]');
    tabs?.[nextIndex]?.focus();
  }

  $effect(() => {
    if (previewStream === 'output' && !job.output_file_id && job.error_file_id) {
      previewStream = 'error';
    } else if (previewStream === 'error' && !job.error_file_id && job.output_file_id) {
      previewStream = 'output';
    }
  });

  const hasSelectedStream = $derived(
    previewStream === 'output' ? Boolean(job.output_file_id) : Boolean(job.error_file_id)
  );

  const previewQuery = createQuery(() => ({
    queryKey: batchJobKeys.preview(job.id, previewStream, previewLimit),
    queryFn: ({ signal }) => previewBatchJobStream(job.id, previewStream, previewLimit, signal),
    enabled: activeTab === 'preview' && hasSelectedStream,
    retry: false,
    refetchOnWindowFocus: false
  }));

  const settlementResource = $derived<ProviderResource>({
    id: job.resource_id,
    kind: job.kind as ProviderResource['kind'],
    api_key_id: job.api_key_id,
    api_key_name: job.api_key_name,
    route: job.route,
    provider_id: job.provider_id,
    provider_name: job.provider_name,
    upstream_id: job.upstream_id ?? '',
    upstream_model: job.upstream_model,
    state: job.state,
    expires_at: job.expires_at ?? null,
    created_at: job.created_at,
    updated_at: job.updated_at,
    settlement: {
      state: job.settlement_state,
      expected_results: job.counts.expected ?? null,
      settled_results: job.counts.settled,
      uncertain_results: job.counts.uncertain,
      last_error_class: job.last_error_class ?? null,
      close_after: job.close_after,
      closed_at: job.closed_at ?? null
    },
    retained_settlement: {
      state:
        job.settlement_state === 'closed'
          ? 'closed'
          : job.settlement_state === 'uncertain'
            ? 'evidence_missing'
            : 'pending',
      missing_evidence: job.settlement_state === 'uncertain',
      remote_terminated: job.closed_at != null,
      terminal_at: job.closed_at ?? null,
      last_error: job.last_error_class ?? null,
      next_observation_at: job.close_after,
      models: job.upstream_model ? [job.upstream_model] : []
    }
  });

  const surfaceLabels: Readonly<Record<string, string>> = {
    openai: 'OpenAI',
    anthropic: 'Anthropic',
    gemini: 'Gemini',
    bedrock: 'Bedrock',
    vertex: 'Vertex',
    native: 'Native'
  };
</script>

{#snippet fact(term: string, value: string)}
  <dt>{term}</dt>
  <dd>{value}</dd>
{/snippet}

<div class="batch-layout stack">
  <section class="card job-detail stack" aria-labelledby="job-state-heading">
    <div class="job-heading">
      <div>
        <h2 id="job-state-heading">{job.route}</h2>
        <p class="muted">
          {stateTitle(job.line_operation)} · {surfaceLabels[job.surface] ?? job.surface} · {stateTitle(job.adapter)}
        </p>
      </div>
      <StatusBadge label={stateTitle(job.state)} tone={batchJobTone(job.state)} />
    </div>

    <div class="counts-grid" role="region" aria-label="Batch item counts">
      <div class="count-tile">
        <span class="count-label">Expected</span>
        <strong>{job.counts.expected ?? '—'}</strong>
      </div>
      <div class="count-tile">
        <span class="count-label">Succeeded</span>
        <strong class="tone-success">{job.counts.succeeded}</strong>
      </div>
      <div class="count-tile">
        <span class="count-label">Errored</span>
        <strong class={job.counts.errored > 0 ? 'tone-danger' : ''}>{job.counts.errored}</strong>
      </div>
      <div class="count-tile">
        <span class="count-label">Cancelled</span>
        <strong>{job.counts.cancelled}</strong>
      </div>
      <div class="count-tile">
        <span class="count-label">Expired</span>
        <strong>{job.counts.expired}</strong>
      </div>
      <div class="count-tile">
        <span class="count-label">Settled</span>
        <strong>{job.counts.settled}</strong>
      </div>
    </div>

    {#if job.last_error_class}
      <Callout tone="danger" title={formatErrorClass(job.last_error_class)}>
        The latest status sync reported: {formatErrorClass(job.last_error_class)}.
      </Callout>
    {/if}

    <dl class="detail-list">
      <dt>Provider</dt>
      <dd>
        {job.provider_name}
        {#if job.upstream_model}<small>{job.upstream_model}</small>{/if}
      </dd>
      {@render fact('API key', `${job.api_key_name} (${job.api_key_id.slice(0, 8)})`)}
      {@render fact('Settlement state', stateTitle(job.settlement_state))}
      {@render fact('Created', formatDate(job.created_at))}
      {@render fact('Updated', formatDate(job.updated_at))}
      {@render fact('Expires', job.expires_at ? formatDate(job.expires_at) : 'Provider managed')}
      {@render fact('Close after', formatDate(job.close_after))}
      {@render fact('Closed', job.closed_at ? formatDate(job.closed_at) : 'Open')}
    </dl>

    <dl class="detail-list">
      <dt>Batch job ID</dt>
      <dd><code>{job.id}</code></dd>
      <dt>Upstream batch</dt>
      <dd><code>{job.upstream_id ?? 'not assigned'}</code></dd>
      <dt>Input file</dt>
      <dd><code>{job.input_file_id ?? '—'}</code></dd>
      <dt>Output file</dt>
      <dd><code>{job.output_file_id ?? '—'}</code></dd>
      <dt>Error file</dt>
      <dd><code>{job.error_file_id ?? '—'}</code></dd>
      {#if job.parent_job_id}
        <dt>Retried from</dt>
        <dd>
          <a href={resolve(`batch-jobs/${job.parent_job_id}${page.url.search}`)}>
            <code>{job.parent_job_id}</code>
          </a>
        </dd>
      {/if}
      {#if job.retry_job_ids && job.retry_job_ids.length > 0}
        <dt>Retry jobs</dt>
        <dd class="retry-links">
          {#each job.retry_job_ids as retryId (retryId)}
            <a href={resolve(`batch-jobs/${retryId}${page.url.search}`)}>
              <code>{retryId}</code>
            </a>
          {/each}
        </dd>
      {/if}
    </dl>

    <div class="form-actions job-actions">
      {#if canOperate}
        <Button
          onclick={onRefresh}
          busy={actionBusy === 'refresh'}
          disabled={actionBusy !== null && actionBusy !== 'refresh'}
        >
          {actionBusy === 'refresh' ? 'Refreshing…' : 'Refresh status'}
        </Button>
      {/if}
      {#if canDownload && job.output_file_id}
        <Button
          onclick={() => onDownload('output')}
          busy={actionBusy === 'download-output'}
          disabled={actionBusy !== null && actionBusy !== 'download-output'}
        >
          {actionBusy === 'download-output' ? 'Downloading…' : 'Download output JSONL'}
        </Button>
      {/if}
      {#if canDownload && job.error_file_id}
        <Button
          onclick={() => onDownload('error')}
          busy={actionBusy === 'download-error'}
          disabled={actionBusy !== null && actionBusy !== 'download-error'}
        >
          {actionBusy === 'download-error' ? 'Downloading…' : 'Download error JSONL'}
        </Button>
      {/if}
      {#if canRetry && job.retryable}
        <Button
          variant="primary"
          onclick={onRetry}
          busy={actionBusy === 'retry'}
          disabled={actionBusy !== null && actionBusy !== 'retry'}
        >
          {actionBusy === 'retry' ? 'Submitting retry…' : 'Retry failed lines'}
        </Button>
      {/if}
      {#if canOperate && job.cancellable}
        <Button
          variant="danger"
          onclick={onCancel}
          busy={actionBusy === 'cancel'}
          disabled={actionBusy !== null && actionBusy !== 'cancel'}
        >
          {actionBusy === 'cancel' ? 'Cancelling…' : 'Cancel batch'}
        </Button>
      {/if}
    </div>
    <FormErrorSummary message={actionError ?? undefined} />
  </section>

  <section class="card stack secondary-panel" aria-label="Batch inspection panels">
    <div class="tab-bar" role="tablist" aria-label="Batch detail sections">
      {#each secondaryTabs as tab, index (tab.id)}
        <button
          id={tabId(tab.id)}
          type="button"
          role="tab"
          class="tab-btn"
          aria-selected={activeTab === tab.id}
          aria-controls={activeTab === tab.id ? panelId(tab.id) : undefined}
          tabindex={activeTab === tab.id ? 0 : -1}
          onclick={() => (activeTab = tab.id)}
          onkeydown={(event) => handleTabKeydown(event, index)}
        >
          {tab.label}
        </button>
      {/each}
    </div>

    {#if activeTab === 'preview'}
      <div class="stack" role="tabpanel" id={panelId('preview')} aria-labelledby={tabId('preview')} tabindex="0">
        <div class="preview-toolbar">
          <div class="stream-toggle" role="group" aria-label="Preview stream">
            <Button
              variant={previewStream === 'output' ? 'primary' : 'secondary'}
              aria-pressed={previewStream === 'output'}
              disabled={!job.output_file_id}
              onclick={() => (previewStream = 'output')}
            >
              Output stream
            </Button>
            <Button
              variant={previewStream === 'error' ? 'primary' : 'secondary'}
              aria-pressed={previewStream === 'error'}
              disabled={!job.error_file_id}
              onclick={() => (previewStream = 'error')}
            >
              Error stream
            </Button>
          </div>
          {#if hasSelectedStream}
            <Button onclick={() => previewQuery.refetch()} busy={previewQuery.isFetching}>Reload preview</Button>
          {/if}
        </div>

        {#if !hasSelectedStream}
          <EmptyState title="No file available for this stream">
            {previewStream === 'output'
              ? 'This batch job does not have an output JSONL file yet.'
              : 'This batch job has no error JSONL file.'}
          </EmptyState>
        {:else}
          {#if previewQuery.data?.truncated}
            <Callout>
              Showing the first {previewQuery.data.lines.length} lines of this bounded preview. Use Download JSONL for the
              full stream.
            </Callout>
          {/if}
          <QueryTable
            query={previewQuery}
            rows={previewQuery.data?.lines}
            key={(line) => line.line_number}
            label="Batch preview lines"
            loading="Streaming bounded preview…"
            columns={['Line', 'Custom ID', 'Status / Error', 'Excerpt']}
            emptyTitle="Stream is empty"
            emptyText="No JSONL entries were returned in this file."
            failure={errorMessage(previewQuery.error, 'The batch preview could not be loaded.')}
          >
            {#snippet row(line)}
              <td>{line.line_number}</td>
              <td><code>{line.custom_id ?? '—'}</code></td>
              <td>
                {#if line.error_code}
                  <StatusBadge label={line.error_code} tone="danger" />
                {:else if line.status_code != null}
                  <StatusBadge
                    label={`HTTP ${line.status_code}`}
                    tone={line.status_code >= 400 ? 'danger' : 'success'}
                  />
                {:else}
                  —
                {/if}
              </td>
              <td class="excerpt-cell">
                <code>{line.excerpt}</code>
                {#if line.redacted}
                  <StatusBadge label="Redacted" tone="warning" />
                {/if}
              </td>
            {/snippet}
          </QueryTable>
        {/if}
      </div>
    {:else if activeTab === 'guardrails'}
      <div class="stack" role="tabpanel" id={panelId('guardrails')} aria-labelledby={tabId('guardrails')} tabindex="0">
        {#if !job.guardrail_summary}
          <EmptyState title="No guardrail scan recorded">
            No input or output guardrail violations were recorded for this batch job.
          </EmptyState>
        {:else}
          {@const summary = job.guardrail_summary}
          <dl class="detail-list">
            {@render fact('Phase', stateTitle(summary.phase))}
            {@render fact('Configured action', stateTitle(summary.action))}
            {@render fact('Lines scanned', String(summary.scanned_lines))}
            {@render fact('Lines flagged', String(summary.flagged_lines))}
            {@render fact('Lines dropped', String(summary.dropped_lines))}
            {@render fact('Lines redacted', String(summary.redacted_lines))}
            {@render fact('Lines blocked', String(summary.blocked_lines))}
          </dl>
          {#if summary.sample_triggers && summary.sample_triggers.length > 0}
            <ul class="trigger-list" aria-label="Sample guardrail triggers">
              {#each summary.sample_triggers as trigger, idx (idx)}
                <li class="trigger-item">
                  <div class="trigger-meta">
                    <strong>Line {trigger.line_number}</strong>
                    {#if trigger.custom_id}<code>{trigger.custom_id}</code>{/if}
                    <code>{trigger.guardrail_id}</code>
                    <StatusBadge label={stateTitle(trigger.outcome)} tone="warning" />
                  </div>
                  {#if trigger.categories && trigger.categories.length > 0}
                    <small class="muted">Categories: {trigger.categories.join(', ')}</small>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}
        {/if}
      </div>
    {:else}
      <div role="tabpanel" id={panelId('settlement')} aria-labelledby={tabId('settlement')} tabindex="0">
        <RetainedResourceControls resource={settlementResource} changed={onSettlementChanged} />
      </div>
    {/if}
  </section>
</div>

<style>
  .batch-layout {
    max-width: 72rem;
  }
  .job-detail,
  .secondary-panel {
    padding: var(--pad-card);
  }
  .job-heading {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: var(--space);
  }
  .counts-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(7.5rem, 1fr));
    gap: 0.75rem;
  }
  .count-tile {
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
    padding: 0.65rem 0.85rem;
    background: var(--surface-subtle, transparent);
  }
  .count-label {
    display: block;
    font-size: 0.78rem;
    color: var(--foreground-muted);
    margin-bottom: 0.2rem;
  }
  .count-tile strong {
    font-size: 1.2rem;
    font-variant-numeric: tabular-nums;
  }
  .tone-success {
    color: var(--success, #15803d);
  }
  .tone-danger {
    color: var(--danger, #b91c1c);
  }
  .detail-list {
    margin-top: 0;
  }
  dd small {
    display: block;
    color: var(--foreground-muted);
  }
  .retry-links {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
  .job-actions {
    flex-wrap: wrap;
    align-items: center;
  }
  .tab-bar {
    display: flex;
    gap: 0.25rem;
    border-bottom: 1px solid var(--border-hairline);
    padding-bottom: 0.5rem;
  }
  .tab-btn {
    background: transparent;
    border: 1px solid transparent;
    border-radius: var(--radius-field);
    padding: 0.45rem 0.85rem;
    font: inherit;
    cursor: pointer;
    color: var(--foreground-muted);
  }
  .tab-btn[aria-selected='true'] {
    background: var(--surface-subtle, rgba(0, 0, 0, 0.05));
    border-color: var(--border-hairline);
    color: var(--foreground);
    font-weight: 600;
  }
  .preview-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }
  .stream-toggle {
    display: flex;
    gap: 0.5rem;
  }
  .excerpt-cell code {
    white-space: pre-wrap;
    word-break: break-word;
    font-size: 0.82rem;
  }
  .trigger-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.5rem;
  }
  .trigger-item {
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
    padding: 0.6rem 0.8rem;
    display: grid;
    gap: 0.25rem;
  }
  .trigger-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
</style>
