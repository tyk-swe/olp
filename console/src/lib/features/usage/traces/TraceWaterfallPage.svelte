<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import WaterfallTimeline from '#lib/components/waterfall/WaterfallTimeline.svelte';
  import {
    buildWaterfallTree,
    formatDurationMs,
    nanosToEpochMs,
    traceToWaterfallItems,
    type WaterfallNode
  } from '#lib/components/waterfall/waterfallTree.js';
  import { requestKeys, type RequestListItem } from '#lib/domain/requests/api.js';
  import SaveToDatasetDialog from '#lib/features/agents/publications/SaveToDatasetDialog.svelte';
  import { extractDatasetCaseFromPayload } from '#lib/features/agents/publications/payloadExtract.js';
  import { getRequest, getRequestPayload } from '#lib/features/usage/history/api.js';
  import { formatCost, formatDate, formatInteger, stateTitle, statusLabel, statusTone } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { traceQueries, type TraceSpanItem } from './api.js';

  let { traceId, projectId }: { traceId: string; projectId?: string } = $props();

  const role = useRole();
  const canReadPayload = $derived(role.allows('GET /api/v1/requests/{request_id}/payload'));
  const canWriteDataset = $derived(role.allows('POST /api/v1/evals/datasets/{dataset_id}/items'));

  const trace = createQuery(() => ({ ...traceQueries.detail(traceId, projectId), enabled: Boolean(traceId) }));

  let selectedNodeId = $state<string | null>(null);
  let saveDatasetOpen = $state(false);
  let saveTargetRequest = $state<RequestListItem | null>(null);
  let loadingSavePayload = $state(false);
  let savePayloadError = $state('');
  let saveInitialInput = $state('');
  let saveInitialExpected = $state('');
  let saveLoadEpoch = 0;

  const tree = $derived.by(() => {
    if (!trace.data) return buildWaterfallTree([]);
    return buildWaterfallTree(traceToWaterfallItems(trace.data));
  });

  const selectedNode = $derived<WaterfallNode | null>(
    tree.flatNodes.find((n) => n.id === selectedNodeId) ?? tree.flatNodes[0] ?? null
  );

  const truncationNotice = $derived.by(() => {
    const data = trace.data;
    if (!data) return null;
    const parts: string[] = [];
    if (data.requests_truncated) {
      parts.push(
        `showing first ${formatInteger(data.request_limit)} of ${formatInteger(data.totals.request_count)} requests`
      );
    }
    if (data.spans_truncated) {
      parts.push(`showing first ${formatInteger(data.span_limit)} of ${formatInteger(data.totals.span_count)} spans`);
    }
    if (parts.length === 0) return null;
    return `Trace response truncated (${parts.join('; ')}). Header totals reflect the full trace.`;
  });

  const SPAN_STATUS = ['Unset', 'OK', 'Error'];

  function selectedRequest(node: WaterfallNode | null): RequestListItem | null {
    if (!node || node.kind !== 'request') return null;
    return (node.meta?.request as RequestListItem | undefined) ?? null;
  }

  function selectedSpan(node: WaterfallNode | null): TraceSpanItem | null {
    if (!node || node.kind !== 'span') return null;
    return (node.meta?.span as TraceSpanItem | undefined) ?? null;
  }

  const activeRequest = $derived(selectedRequest(selectedNode));

  const selectedRequestDetail = createQuery(() => ({
    queryKey: requestKeys.detail(activeRequest?.id ?? ''),
    queryFn: ({ signal }) => getRequest(activeRequest!.id, signal),
    enabled: Boolean(activeRequest?.id) && canReadPayload && canWriteDataset,
    notifyOnChangeProps: 'all'
  }));

  const canSaveSelectedRequest = $derived(
    Boolean(activeRequest) &&
      canReadPayload &&
      canWriteDataset &&
      Boolean(selectedRequestDetail.data?.local_payload_available)
  );

  async function openSaveDataset(req: RequestListItem) {
    const epoch = ++saveLoadEpoch;
    saveTargetRequest = req;
    saveDatasetOpen = true;
    loadingSavePayload = true;
    savePayloadError = '';
    saveInitialInput = '';
    saveInitialExpected = '';
    try {
      const payload = await getRequestPayload(req.id);
      if (epoch !== saveLoadEpoch) return;
      const extracted = extractDatasetCaseFromPayload(payload);
      saveInitialInput = extracted.input;
      saveInitialExpected = extracted.expectedOutput;
    } catch (cause) {
      if (epoch === saveLoadEpoch) {
        savePayloadError = errorMessage(cause, 'Could not load the captured payload for this request.');
      }
    } finally {
      if (epoch === saveLoadEpoch) {
        loadingSavePayload = false;
      }
    }
  }

  function formatNanosTimestamp(nanos: string): string {
    const ms = nanosToEpochMs(nanos);
    if (!ms) return '—';
    return formatDate(new Date(ms).toISOString());
  }
</script>

<PageTitle title={`Trace ${traceId}`} />

<PageHeader
  title="Trace waterfall"
  description={traceId}
  back={{ href: resolve(`requests?trace_id=${encodeURIComponent(traceId)}`), label: 'Matching requests' }}
>
  {#snippet actions()}
    <CopyButton value={traceId} label="Copy trace ID" context={`trace ${traceId}`} />
    {#if trace.data?.trace_url}
      <a class="button button-secondary" href={trace.data.trace_url} target="_blank" rel="noreferrer">
        Open in external viewer
      </a>
    {/if}
  {/snippet}
</PageHeader>

<QueryView
  query={trace}
  loading="Loading trace waterfall…"
  updating={trace.isFetching}
  failure={errorMessage(trace.error, 'The trace could not be loaded.')}
  retryLabel="Try again"
>
  {#if trace.data}
    {@const totals = trace.data.totals}
    <section class="metric-grid" aria-label="Trace summary">
      <article class="card metric-card">
        <p>Total duration</p>
        <strong>{formatDurationMs(totals.total_duration_ms)}</strong>
        <small>
          {formatInteger(totals.request_count)}
          {totals.request_count === 1 ? 'request' : 'requests'} · {formatInteger(totals.span_count)}
          {totals.span_count === 1 ? 'span' : 'spans'}
        </small>
      </article>
      <article class="card metric-card">
        <p>Tokens</p>
        <strong>
          {formatInteger(totals.input_tokens)} in / {formatInteger(totals.output_tokens)} out
        </strong>
        {#if totals.cached_input_tokens > 0}
          <small>{formatInteger(totals.cached_input_tokens)} cached input</small>
        {/if}
      </article>
      <article class="card metric-card">
        <p>Estimated cost</p>
        <strong class:unpriced={totals.unpriced}>
          {totals.estimated_cost == null ? '—' : formatCost(totals.estimated_cost, totals.currency)}
        </strong>
        {#if totals.charge != null}
          <small>Charge {formatCost(totals.charge, totals.currency)}</small>
        {/if}
      </article>
      <article class="card metric-card">
        <p>Errors</p>
        <strong>
          <StatusBadge
            tone={totals.error_count > 0 ? 'danger' : 'success'}
            label={totals.error_count > 0
              ? `${formatInteger(totals.error_count)} ${totals.error_count === 1 ? 'error' : 'errors'}`
              : 'No errors'}
          />
        </strong>
      </article>
    </section>

    <section class="section" aria-labelledby="waterfall-heading">
      <h2 id="waterfall-heading">Timeline</h2>
      <WaterfallTimeline
        nodes={tree.flatNodes}
        totalDurationMs={tree.totalDurationMs}
        selectedId={selectedNode?.id ?? null}
        {truncationNotice}
        onSelect={(node) => {
          selectedNodeId = node.id;
        }}
      />
    </section>

    {#if selectedNode}
      {@const req = selectedRequest(selectedNode)}
      {@const span = selectedSpan(selectedNode)}
      <section class="card inspector" aria-labelledby="inspector-heading">
        <div class="inspector-header">
          <div>
            <h2 id="inspector-heading">{selectedNode.label}</h2>
            {#if selectedNode.sublabel}
              <p class="muted mono">{selectedNode.sublabel}</p>
            {/if}
          </div>
          <div class="inspector-actions">
            {#if req}
              {#if canSaveSelectedRequest}
                <Button variant="quiet" onclick={() => void openSaveDataset(req)}>Save to dataset</Button>
              {/if}
              <a class="button button-secondary" href={resolve(`requests/${req.id}`)}>Open request detail</a>
            {:else if span?.run_id}
              <a class="button button-secondary" href={resolve(`activity/runs/${span.run_id}?span_id=${span.id}`)}>
                Open agent run
              </a>
            {/if}
          </div>
        </div>

        {#if req}
          <dl class="detail-grid">
            <div>
              <dt>Request ID</dt>
              <dd class="mono">{req.id}</dd>
            </div>
            <div>
              <dt>Status</dt>
              <dd>
                <StatusBadge
                  tone={statusTone(req.status_code, req.error_class)}
                  label={statusLabel(req.status_code, req.error_class)}
                />
              </dd>
            </div>
            <div>
              <dt>Latency / TTFT</dt>
              <dd>
                {formatDurationMs(req.total_latency_ms)} / {req.first_byte_ms == null ? '—' : `${req.first_byte_ms} ms`}
              </dd>
            </div>
            <div>
              <dt>Tokens</dt>
              <dd>{formatInteger(req.input_tokens)} in · {formatInteger(req.output_tokens)} out</dd>
            </div>
            <div>
              <dt>Estimated cost</dt>
              <dd>{formatCost(req.estimated_cost, req.currency)}</dd>
            </div>
            <div>
              <dt>Started</dt>
              <dd>{formatDate(req.started_at)}</dd>
            </div>
          </dl>
        {:else if span}
          <dl class="detail-grid">
            <div>
              <dt>Span ID</dt>
              <dd class="mono">{span.span_id}</dd>
            </div>
            <div>
              <dt>Parent span</dt>
              <dd class="mono">{span.parent_span_id ?? 'Root'}</dd>
            </div>
            <div>
              <dt>Category / status</dt>
              <dd>{stateTitle(span.category)} · {SPAN_STATUS[span.status] ?? 'Unset'}</dd>
            </div>
            <div>
              <dt>Duration</dt>
              <dd>{formatDurationMs(span.duration_ms)}</dd>
            </div>
            <div>
              <dt>Started</dt>
              <dd>{formatNanosTimestamp(span.started_nanos)}</dd>
            </div>
            <div>
              <dt>Ended</dt>
              <dd>{formatNanosTimestamp(span.ended_nanos)}</dd>
            </div>
            {#if span.input_tokens != null || span.output_tokens != null}
              <div>
                <dt>Span tokens</dt>
                <dd>{formatInteger(span.input_tokens)} in · {formatInteger(span.output_tokens)} out</dd>
              </div>
            {/if}
            {#if span.attempt_id}
              <div>
                <dt>Attempt ID</dt>
                <dd class="mono">{span.attempt_id}</dd>
              </div>
            {/if}
          </dl>
        {/if}
      </section>
    {/if}
  {/if}
</QueryView>

{#if saveDatasetOpen && saveTargetRequest}
  <SaveToDatasetDialog
    projectId={projectId ?? ''}
    initialInput={saveInitialInput}
    initialExpectedOutput={saveInitialExpected}
    metadata={{
      source: 'trace',
      request_id: saveTargetRequest.id,
      trace_id: saveTargetRequest.trace_id ?? traceId,
      route: saveTargetRequest.route
    }}
    loadingPayload={loadingSavePayload}
    payloadError={savePayloadError}
    onClose={() => {
      saveDatasetOpen = false;
      saveTargetRequest = null;
    }}
  />
{/if}

<style>
  .section {
    margin-top: var(--space-section);
  }
  .section h2 {
    margin-bottom: var(--space-tight);
  }
  .inspector {
    margin-top: var(--space);
    padding: var(--pad-card);
  }
  .inspector-header {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem;
    padding-bottom: var(--space-tight);
    border-bottom: 1px solid var(--border-hairline);
  }
  .inspector-actions {
    display: flex;
    gap: 0.5rem;
  }
  .detail-grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: var(--space);
    margin-top: var(--space);
  }
  .detail-grid div {
    min-width: 0;
  }
  dt {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  dd {
    margin-top: 0.25rem;
    overflow-wrap: anywhere;
  }
  @media (max-width: 48rem) {
    .detail-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
