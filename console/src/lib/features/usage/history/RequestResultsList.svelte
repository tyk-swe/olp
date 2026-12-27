<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import ExportMenu from '#lib/components/ExportMenu.svelte';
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
    hasUnappliedChanges = false,
    pollInterval,
    onPollChange,
    onClearSession,
    onApplyFilters,
    onApplyAndExport,
    onApplyAndExportJsonl,
    onExport,
    onExportJsonl
  }: {
    requests: CreateQueryResult<CursorPage<RequestListItem>>;
    listState: RequestListState;
    queryProblem: string | null;
    exporting: boolean;
    exportingJsonl?: boolean;
    exportError: string;
    hasUnappliedChanges?: boolean;
    pollInterval: RequestPollInterval;
    onPollChange: (interval: RequestPollInterval) => void;
    onClearSession?: () => void;
    onApplyFilters?: () => void;
    onApplyAndExport?: () => void;
    onApplyAndExportJsonl?: (format?: JsonlExportFormat) => void;
    onExport: () => void;
    onExportJsonl?: (format?: JsonlExportFormat) => void;
  } = $props();

  const empty = $derived(requests.data?.items.length === 0 && listState.history.length === 0);
  const resultsShown = $derived(!requests.isPending && !requests.isError && !empty);
  const pollValue = $derived(pollInterval === false ? 'off' : String(pollInterval));
  const pollPaused = $derived(pollInterval !== false && Boolean(listState.cursor));
  const sessionActive = $derived(Boolean(!queryProblem && listState.applied.session_id));
  let timeline = $state<ReturnType<typeof SessionTimeline>>();
  let sessionMaxLatencyMs = $state<number | null>(null);

  const maxLatencyMs = $derived.by(() => {
    const summaryMax = sessionActive ? (sessionMaxLatencyMs ?? 0) : 0;
    const pageMax = (requests.data?.items ?? []).reduce((acc, item) => Math.max(acc, item.total_latency_ms ?? 0), 0);
    return Math.max(summaryMax, pageMax, 1);
  });

  function latencyBarWidth(latencyMs: number | null | undefined): number {
    if (latencyMs == null || latencyMs <= 0) return 2;
    return Math.min(100, Math.max(2, (latencyMs / maxLatencyMs) * 100));
  }

  function isRequestError(item: RequestListItem): boolean {
    return Boolean(item.error_class) || (item.status_code != null && item.status_code >= 400);
  }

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

  function formatLatencyPair(request: RequestListItem): string {
    const ttft = request.first_byte_ms == null ? '—' : `${request.first_byte_ms} ms`;
    const total = request.total_latency_ms == null ? '—' : `${request.total_latency_ms} ms`;
    return `${ttft} / ${total}`;
  }

  function formatCacheTokens(request: RequestListItem): string {
    return `${formatInteger(request.cached_input_tokens)} cached · ${formatInteger(request.cache_write_input_tokens)} cache write`;
  }

  function traceHref(traceId: string): string {
    return resolve(`traces/${encodeURIComponent(traceId)}`);
  }

  function detailHref(requestId: string): string {
    return resolve(`requests/${requestId}${page.url.search}`);
  }
</script>

{#snippet routeMeta(request: RequestListItem)}
  <strong>{request.route}</strong><small>
    {stateTitle(request.operation)} · {request.surface}
  </small>
  {#if request.session_id}
    <a
      class="session-link mono"
      href={resolve(`requests?session_id=${encodeURIComponent(request.session_id)}`)}
      aria-label={`${request.session_id} — filter by session`}
    >
      {request.session_id}
    </a>
  {/if}
{/snippet}

{#snippet statusBadges(request: RequestListItem)}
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
{/snippet}

{#snippet captureNote(request: RequestListItem)}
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
{/snippet}

{#snippet latencyCell(request: RequestListItem, mobile = false)}
  {formatLatencyPair(request)}
  {#if sessionActive}
    <div class="latency-track" class:mobile-latency-track={mobile} aria-hidden="true">
      <div
        class="latency-fill"
        class:latency-fill-error={isRequestError(request)}
        style={`width: ${latencyBarWidth(request.total_latency_ms)}%`}
      ></div>
    </div>
  {/if}
{/snippet}

{#snippet costDisplay(request: RequestListItem)}
  <span class:unpriced={request.unpriced}>
    {formatCost(request.estimated_cost, request.currency)}
  </span>{#if request.usage_complete === false}<small class="warning-text">Incomplete usage</small>{/if}
{/snippet}

{#snippet feedbackDisplay(request: RequestListItem)}
  {#if (request.feedback_count ?? 0) > 0 && request.feedback_score != null}
    <StatusBadge
      tone={feedbackTone(request.feedback_score)}
      label={formatFeedbackScore(request.feedback_score)}
      title={`Weighted average score across ${request.feedback_count} feedback ${request.feedback_count === 1 ? 'entry' : 'entries'}`}
    />
    <small>{request.feedback_count} {request.feedback_count === 1 ? 'score' : 'scores'}</small>
  {:else}
    —
  {/if}
{/snippet}

{#snippet actionLinks(request: RequestListItem, variant: 'desktop' | 'mobile')}
  {@const linkClass = variant === 'desktop' ? 'table-link' : 'button button-secondary'}
  {#if request.trace_id}
    <a class={linkClass} href={traceHref(request.trace_id)} aria-label={`Trace request ${request.id}`}> Trace </a>
  {/if}
  <a
    class={linkClass}
    href={detailHref(request.id)}
    aria-label={variant === 'desktop' ? `View request ${request.id}` : `View timeline for request ${request.id}`}
  >
    {variant === 'desktop' ? 'View' : 'View timeline'}
  </a>
{/snippet}

{#if !queryProblem && listState.applied.session_id && requests.data && !requests.isPending && !requests.isError && !requests.isPlaceholderData}
  <SessionTimeline
    bind:this={timeline}
    bind:maxLatencyMs={sessionMaxLatencyMs}
    items={requests.data.items}
    sessionId={listState.applied.session_id}
    applied={listState.applied}
    pollInterval={pollPaused ? false : pollInterval}
    onClear={onClearSession}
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
      <ExportMenu
        small
        busy={exporting || exportingJsonl}
        {hasUnappliedChanges}
        onExportCsv={onExport}
        onExportJsonl={onExportJsonl ? () => onExportJsonl('eval_record') : undefined}
        {onApplyFilters}
        onApplyAndExportCsv={onApplyAndExport}
        onApplyAndExportJsonl={onApplyAndExportJsonl ? () => onApplyAndExportJsonl('eval_record') : undefined}
      />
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
          {@render routeMeta(request)}
        </td>
        <td>
          <div class="status-badges">
            {@render statusBadges(request)}
          </div>
          {@render captureNote(request)}
        </td>
        <td class="num">{request.attempt_count}</td>
        <td class="num">
          {@render latencyCell(request, false)}
        </td>
        <td class="num">
          {formatInteger(request.input_tokens)} in<br />{formatInteger(request.output_tokens)} out<small>
            {formatCacheTokens(request)}
          </small>
        </td>
        <td class="num">
          {@render costDisplay(request)}
        </td>
        <td class="num">
          {@render feedbackDisplay(request)}
        </td>
        <td>
          <div class="row-actions">
            {@render actionLinks(request, 'desktop')}
          </div>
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
              {@render routeMeta(request)}
            </div>
            <div class="mobile-badges">
              {@render statusBadges(request)}
              {@render captureNote(request)}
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
              <dt>Attempts</dt>
              <dd>{request.attempt_count}</dd>
            </div>
            <div>
              <dt>TTFT / latency</dt>
              <dd>
                {@render latencyCell(request, true)}
              </dd>
            </div>
            <div>
              <dt>Tokens</dt>
              <dd>
                {formatInteger(request.input_tokens)} in · {formatInteger(request.output_tokens)} out · {formatCacheTokens(
                  request
                )}
              </dd>
            </div>
            <div>
              <dt>Cost</dt>
              <dd>
                {@render costDisplay(request)}
              </dd>
            </div>
            <div>
              <dt>Feedback</dt>
              <dd>
                {@render feedbackDisplay(request)}
              </dd>
            </div>
          </dl>
          <div class="mobile-card-actions">
            {@render actionLinks(request, 'mobile')}
          </div>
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
  td small,
  dd small {
    display: block;
  }
  td small,
  dd small {
    margin-top: 0.15rem;
    color: var(--foreground-muted);
  }
  .session-link {
    display: inline-block;
    margin-top: 0.2rem;
    font-size: var(--text-caption);
    color: var(--foreground-muted);
    text-decoration: none;
    overflow-wrap: anywhere;
  }
  .session-link:hover {
    color: var(--foreground);
    text-decoration: underline;
    text-underline-offset: 0.15em;
  }
  .latency-track {
    margin-top: 0.35rem;
    margin-left: auto;
    width: 6rem;
    height: 0.375rem;
    border-radius: 9999px;
    background: var(--surface-subtle);
    overflow: hidden;
  }
  .mobile-latency-track {
    margin-left: 0;
  }
  .latency-fill {
    height: 100%;
    border-radius: 9999px;
    background: var(--chart);
  }
  .latency-fill-error {
    background: var(--danger);
  }
  .row-actions {
    display: inline-flex;
    flex-wrap: nowrap;
    align-items: center;
    gap: 0.75rem;
    white-space: nowrap;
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
  .mobile-card-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
    margin-top: var(--space);
  }
  .mobile-card-actions .button {
    flex: 1 1 8rem;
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
