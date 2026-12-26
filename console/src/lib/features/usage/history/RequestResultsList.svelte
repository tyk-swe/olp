<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import InfoPopover from '#lib/components/InfoPopover.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import SessionTimeline from './SessionTimeline.svelte';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import { formatCost, formatDate, formatInteger, stateTitle, statusLabel, statusTone } from '#lib/format.js';
  import type { RequestListState } from '#lib/features/usage/history/requestListState.js';
  import type { JsonlExportFormat } from '#lib/features/usage/history/api.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { RequestListItem, RequestPollInterval } from '#lib/domain/requests/api.js';

  const POLL_OPTIONS = [
    { value: 'off', label: 'Off' },
    { value: '10000', label: 'Live: 10s' },
    { value: '30000', label: 'Live: 30s' }
  ] as const;

  let {
    requests,
    listState,
    queryProblem,
    exporting,
    exportingJsonl = false,
    exportError,
    pollInterval,
    onPollChange,
    onExport,
    onExportJsonl
  }: {
    requests: CreateQueryResult<CursorPage<RequestListItem>>;
    listState: RequestListState;
    queryProblem: string | null;
    exporting: boolean;
    exportingJsonl?: boolean;
    exportError: string;
    pollInterval: RequestPollInterval;
    onPollChange: (interval: RequestPollInterval) => void;
    onExport: () => void;
    onExportJsonl?: (format?: JsonlExportFormat) => void;
  } = $props();

  const empty = $derived(requests.data?.items.length === 0 && listState.history.length === 0);
  const resultsShown = $derived(!requests.isPending && !requests.isError && !empty);
  const pollValue = $derived(pollInterval === false ? 'off' : String(pollInterval));
  const pollPaused = $derived(pollInterval !== false && Boolean(listState.cursor));
  let timeline = $state<ReturnType<typeof SessionTimeline>>();

  function refresh() {
    void requests.refetch();
    timeline?.refresh();
  }

  function handlePollChange(value: string) {
    if (value === '10000') onPollChange(10_000);
    else if (value === '30000') onPollChange(30_000);
    else onPollChange(false);
  }

  function cacheResultTone(result: string): StatusTone {
    switch (result) {
      case 'hit':
        return 'success';
      case 'semantic-hit':
        return 'accent';
      case 'bypass':
        return 'warning';
      default:
        return 'neutral';
    }
  }

  function feedbackTone(score: number): StatusTone {
    if (score > 0) return 'success';
    if (score < 0) return 'danger';
    return 'neutral';
  }

  function formatFeedbackScore(score: number): string {
    const rounded = Number(score.toFixed(2));
    return rounded > 0 ? `+${rounded}` : `${rounded}`;
  }
</script>

{#if !queryProblem && listState.applied.session_id && requests.data && !requests.isPending && !requests.isError && !requests.isPlaceholderData}
  <SessionTimeline
    bind:this={timeline}
    items={requests.data.items}
    sessionId={listState.applied.session_id}
    applied={listState.applied}
    pollInterval={pollPaused ? false : pollInterval}
  />
{/if}

{#if !queryProblem}
  <div class="toolbar">
    <p class="muted" aria-live="polite">
      {#if requests.data}
        {requests.data.items.length} requests on this page
      {/if}
    </p>
    <div class="page-actions">
      {#if pollPaused}
        <span class="poll-paused muted" role="status">Live paused on older page</span>
      {/if}
      <SegmentedRadioGroup
        label="Live refresh"
        name="request_poll_interval"
        hideLabel
        value={pollValue}
        items={POLL_OPTIONS}
        onChange={handlePollChange}
      />
      <Button small onclick={onExport} busy={exporting}>{exporting ? 'Exporting…' : 'Export CSV'}</Button>
      {#if onExportJsonl}
        <Button small onclick={() => onExportJsonl('eval_record')} busy={exportingJsonl}>
          {exportingJsonl ? 'Exporting JSONL…' : 'Export JSONL'}
        </Button>
      {/if}
      <Button small onclick={refresh} busy={requests.isFetching}>Refresh</Button>
    </div>
  </div>
  {#if exportError}<div class="export-problem">
      <Callout tone="danger">{exportError}</Callout>
    </div>{/if}

  <div class="desktop-results">
    <QueryTable
      query={requests}
      rows={requests.data?.items}
      key={(request) => request.id}
      label="Request results"
      loading="Loading request metadata…"
      columns={[
        'Started',
        'Route / operation',
        'Status',
        { label: 'Attempts', num: true },
        { label: 'TTFT / latency', num: true },
        { label: 'Tokens', num: true },
        { label: 'Cost', num: true },
        { label: 'Feedback', num: true },
        { label: 'Details', hidden: true }
      ]}
      caption="Request metadata, newest first"
      emptyTitle="No matching requests"
      emptyText="Adjust the filters above or send traffic through a gateway route to inspect request history."
      emptyWhen={empty}
      failure={errorMessage(requests.error, 'Request metadata is unavailable.')}
      retryLabel="Try again"
      busy={requests.isPlaceholderData}
    >
      {#snippet row(request)}
        <td>
          {formatDate(request.started_at)}<small>
            {request.completed_at ? `Completed ${formatDate(request.completed_at)}` : 'In flight'}
          </small>
        </td>
        <td>
          <strong>{request.route}</strong><small>
            {stateTitle(request.operation)} · {request.surface}
          </small>
        </td>
        <td>
          <div class="status-badges">
            <StatusBadge
              tone={statusTone(request.status_code, request.error_class)}
              label={statusLabel(request.status_code, request.error_class)}
            />
            {#if request.cache_result}
              <StatusBadge
                tone={cacheResultTone(request.cache_result)}
                label={`Cache: ${request.cache_result}`}
                title={`Response cache: ${request.cache_result}`}
              />
            {/if}
          </div>
          {#if request.payload_captured}
            <small class="capture-note">
              <span>Capture queued</span>
              <InfoPopover
                label="About capture delivery"
                text="Queued for capture, so delivery is not guaranteed"
                tone="warning"
              />
            </small>
          {/if}
        </td>
        <td class="num">{request.attempt_count}</td>
        <td class="num">
          {request.first_byte_ms == null ? '—' : `${request.first_byte_ms} ms`} / {request.total_latency_ms == null
            ? '—'
            : `${request.total_latency_ms} ms`}
        </td>
        <td class="num">
          {formatInteger(request.input_tokens)} in<br />{formatInteger(request.output_tokens)} out<small>
            {formatInteger(request.cached_input_tokens)} cached · {formatInteger(request.cache_write_input_tokens)}
            write
          </small>
        </td>
        <td class="num">
          <span class:unpriced={request.unpriced}>
            {formatCost(request.estimated_cost, request.currency)}
          </span>{#if request.usage_complete === false}<small class="warning-text"> Incomplete usage </small>{/if}
        </td>
        <td class="num">
          {#if (request.feedback_count ?? 0) > 0 && request.feedback_score != null}
            <StatusBadge
              tone={feedbackTone(request.feedback_score)}
              label={formatFeedbackScore(request.feedback_score)}
              title={`Weighted average score across ${request.feedback_count} feedback entries`}
            />
            <small>{request.feedback_count} {request.feedback_count === 1 ? 'score' : 'scores'}</small>
          {:else}
            —
          {/if}
        </td>
        <td>
          <a
            class="table-link"
            href={resolve(`requests/${request.id}${page.url.search}`)}
            aria-label={`View request ${request.id}`}
          >
            View
          </a>
        </td>
      {/snippet}
    </QueryTable>
  </div>
  {#if resultsShown}
    <ul class="mobile-results" aria-label="Request results">
      {#each requests.data?.items ?? [] as request (request.id)}
        <li class="card">
          <div class="mobile-result-heading">
            <div>
              <strong>{request.route}</strong><small>
                {stateTitle(request.operation)} · {request.surface}
              </small>
            </div>
            <div class="mobile-badges">
              <StatusBadge
                tone={statusTone(request.status_code, request.error_class)}
                label={statusLabel(request.status_code, request.error_class)}
              />
              {#if request.cache_result}
                <StatusBadge
                  tone={cacheResultTone(request.cache_result)}
                  label={`Cache: ${request.cache_result}`}
                  title={`Response cache: ${request.cache_result}`}
                />
              {/if}
              {#if request.payload_captured}
                <small class="capture-note">
                  <span>Capture queued</span>
                  <InfoPopover
                    label="About capture delivery"
                    text="Queued for capture, so delivery is not guaranteed"
                    tone="warning"
                  />
                </small>
              {/if}
            </div>
          </div>
          <dl class="stack">
            <div>
              <dt>Started</dt>
              <dd>{formatDate(request.started_at)}</dd>
            </div>
            <div>
              <dt>Completed</dt>
              <dd>
                {request.completed_at ? formatDate(request.completed_at) : 'In flight'}
              </dd>
            </div>
            <div>
              <dt>TTFT / latency</dt>
              <dd>
                {request.first_byte_ms == null ? '—' : `${request.first_byte_ms} ms`} / {request.total_latency_ms ==
                null
                  ? '—'
                  : `${request.total_latency_ms} ms`}
              </dd>
            </div>
            <div>
              <dt>Tokens</dt>
              <dd>
                {formatInteger(request.input_tokens)} in · {formatInteger(request.output_tokens)} out · {formatInteger(
                  request.cached_input_tokens
                )} cached · {formatInteger(request.cache_write_input_tokens)} cache write
              </dd>
            </div>
            <div>
              <dt>Cost</dt>
              <dd class:unpriced={request.unpriced}>
                {formatCost(request.estimated_cost, request.currency)}
              </dd>
            </div>
            <div>
              <dt>Feedback</dt>
              <dd>
                {#if (request.feedback_count ?? 0) > 0 && request.feedback_score != null}
                  <StatusBadge
                    tone={feedbackTone(request.feedback_score)}
                    label={formatFeedbackScore(request.feedback_score)}
                  />
                  ({request.feedback_count})
                {:else}
                  —
                {/if}
              </dd>
            </div>
          </dl>
          <a
            class="button button-secondary"
            href={resolve(`requests/${request.id}${page.url.search}`)}
            aria-label={`View timeline for request ${request.id}`}
          >
            View timeline
          </a>
        </li>
      {/each}
    </ul>
    <CursorPagination
      {...cursorPaginationProps(listState, requests.isPlaceholderData ? null : requests.data?.nextCursor)}
      label="Request pages"
    />
  {/if}
{/if}

<style>
  .export-problem {
    margin-bottom: 0.75rem;
  }
  .poll-paused {
    font-size: var(--text-caption);
  }
  .capture-note.capture-note {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    color: var(--warning);
    font-size: var(--text-caption);
    white-space: nowrap;
  }
  .status-badges {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
  }
  .mobile-badges {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: flex-end;
    gap: 0.375rem;
  }
  td strong,
  td small {
    display: block;
  }
  td small {
    margin-top: 0.15rem;
    color: var(--foreground-muted);
  }
  .warning-text {
    color: var(--warning);
  }
  .mobile-results {
    display: none;
  }
  .mobile-results li {
    padding: var(--pad-card);
  }
  .mobile-results li > .button {
    width: 100%;
    margin-top: var(--space);
  }
  .mobile-result-heading {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem;
  }
  .mobile-result-heading strong,
  .mobile-result-heading small {
    display: block;
  }
  .mobile-result-heading small {
    margin-top: 0.15rem;
    color: var(--foreground-muted);
  }
  dl {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    margin-top: var(--space);
  }
  dl div {
    min-width: 0;
  }
  dt {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  dd {
    overflow-wrap: anywhere;
    margin-top: 0.15rem;
  }
  @media (max-width: 40rem) {
    .desktop-results :global(.scroll-table) {
      display: none;
    }
    .mobile-results {
      display: grid;
      gap: 0.75rem;
      margin-top: var(--space);
    }
  }
</style>
