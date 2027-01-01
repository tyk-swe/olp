<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import InfoPopover from '#lib/components/InfoPopover.svelte';
  import LiveRefreshControl, { type LiveRefreshIntervalOption } from '#lib/components/LiveRefreshControl.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import SessionTimeline from './SessionTimeline.svelte';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import { formatCost, formatDate, formatInteger, stateTitle, statusLabel, statusTone } from '#lib/format.js';
  import type { ExportError } from '#lib/editing/exportController.svelte.js';
  import {
    requestSearch,
    sessionDrilldownSearch,
    sessionsReturnSearch,
    traceWaterfallSearch,
    type RequestListState
  } from '#lib/features/usage/history/requestListState.js';
  import type { JsonlExportFormat } from '#lib/features/usage/history/api.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { RequestListItem, RequestPollInterval } from '#lib/domain/requests/api.js';

  const POLL_OPTIONS: readonly LiveRefreshIntervalOption[] = [
    { value: false, label: 'Off' },
    { value: 10_000, label: '10s' },
    { value: 30_000, label: '30s' }
  ];

  let {
    requests,
    listState,
    queryProblem,
    exporting,
    exportingJsonl = false,
    exportError = '',
    exportErrors = [],
    pollInterval,
    onPollChange,
    onClearSession,
    onExport,
    onExportJsonl,
    onSaveToDataset
  }: {
    requests: CreateQueryResult<CursorPage<RequestListItem>>;
    listState: RequestListState;
    queryProblem: string | null;
    exporting: boolean;
    exportingJsonl?: boolean;
    exportError?: string;
    exportErrors?: readonly ExportError[];
    pollInterval: RequestPollInterval;
    onPollChange: (interval: RequestPollInterval) => void;
    onClearSession?: () => void;
    onExport: () => void;
    onExportJsonl?: (format?: JsonlExportFormat) => void;
    onSaveToDataset?: () => void;
  } = $props();

  const activeExportErrors = $derived(
    exportErrors.length > 0 ? exportErrors : exportError ? [{ slot: 'export', label: '', message: exportError }] : []
  );

  const empty = $derived(requests.data?.items.length === 0 && listState.history.length === 0);
  const resultsShown = $derived(!requests.isPending && !requests.isError && !empty);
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

  async function refresh() {
    timeline?.refresh();
    await requests.refetch();
  }

  function handlePollChange(interval: number | false) {
    if (interval === 10_000 || interval === 30_000) onPollChange(interval);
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

  const backToSessionsHref = $derived(
    listState.applied.from === 'sessions' ? resolve(`requests?${sessionsReturnSearch(listState.applied)}`) : undefined
  );

  function sessionHref(sessionId: string): string {
    const search = sessionDrilldownSearch(listState.applied, sessionId, {
      fromSessions: listState.applied.from === 'sessions'
    });
    return resolve(`requests${search ? `?${search}` : ''}`);
  }

  function traceHref(traceId: string): string {
    const projectId = listState.applied.project_id ?? page.url.searchParams.get('project_id') ?? undefined;
    const search = traceWaterfallSearch({ projectId, returnSearch: requestSearch(listState.applied) });
    return resolve(`traces/${encodeURIComponent(traceId)}${search ? `?${search}` : ''}`);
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
      href={sessionHref(request.session_id)}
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

{#if !queryProblem && listState.applied.session_id}
  <SessionTimeline
    bind:this={timeline}
    bind:maxLatencyMs={sessionMaxLatencyMs}
    items={requests.data?.items ?? []}
    sessionId={listState.applied.session_id}
    applied={listState.applied}
    pollInterval={pollPaused ? false : pollInterval}
    backHref={backToSessionsHref}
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
      <LiveRefreshControl
        small
        intervalOptions={POLL_OPTIONS}
        selectedInterval={pollInterval}
        onIntervalChange={handlePollChange}
        pauseReason={pollPaused ? 'Live paused on older page' : undefined}
        refreshing={requests.isFetching}
        lastUpdatedAt={requests.dataUpdatedAt}
        onRefresh={refresh}
      />
      <Button small onclick={onExport} busy={exporting}>{exporting ? 'Exporting…' : 'Export CSV'}</Button>
      {#if onExportJsonl}
        <Button small onclick={() => onExportJsonl('eval_record')} busy={exportingJsonl}>
          {exportingJsonl ? 'Exporting JSONL…' : 'Export JSONL'}
        </Button>
      {/if}
      {#if onSaveToDataset}
        <Button small onclick={onSaveToDataset}>Save to dataset</Button>
      {/if}
    </div>
  </div>
  {#if activeExportErrors.length > 0}<div class="export-problem stack">
      {#each activeExportErrors as problem (problem.slot)}
        <Callout tone="danger" title={problem.label ? `${problem.label} export failed` : undefined}>
          {problem.message}
        </Callout>
      {/each}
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
          <dl class="fact-grid fact-grid-2">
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
  .mobile-results dl {
    --fact-dd-gap: 0.15rem;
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
