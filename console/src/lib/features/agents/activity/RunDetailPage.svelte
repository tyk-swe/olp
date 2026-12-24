<script lang="ts">
  import EntityName from '#lib/components/EntityName.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { apiKeyLookup, projectLookup } from '#lib/domain/entityLookup.svelte.js';
  import { formatDate, stateLabel, stateTitle } from '#lib/format.js';
  import { emptyCursorHistory } from '#lib/listing/pagination.js';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { createQuery } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { agentQueries } from '#lib/features/agents/queries.js';

  let { runID }: { runID: string } = $props();
  const selectedStepID = $derived(page.url.searchParams.get('step_id'));
  const selectedSpanID = $derived(page.url.searchParams.get('span_id'));
  const pagination = $state(emptyCursorHistory());
  const access = useRole();
  const projects = projectLookup();
  const apiKeys = apiKeyLookup();
  const run = createQuery(() => agentQueries.run(runID));
  const spans = createQuery(() => agentQueries.runSpans(runID, pagination.cursor));
  const selectedSpan = createQuery(() => ({
    ...agentQueries.runSpan(runID, selectedSpanID ?? ''),
    enabled: !!selectedSpanID && !!run.data && !run.error
  }));
  const spanStatus = ['Unset', 'OK', 'Error'];
  function spanTime(nanos: string): string {
    return formatDate(new Date(Number(BigInt(nanos) / 1_000_000n)).toISOString());
  }
</script>

<PageTitle title="Run" />
<PageHeader title="Run" description={runID} back={{ href: resolve('activity/runs'), label: 'All runs' }}>
  {#snippet actions()}
    {#if run.data && !run.isError && access.allows('POST /api/v1/investigations')}
      <a
        class="button button-secondary"
        href={`${resolve('investigations/new')}?project=${encodeURIComponent(run.data.project_id)}&run=${encodeURIComponent(runID)}`}
      >
        Save investigation
      </a>
    {/if}
  {/snippet}
</PageHeader>
<QueryView query={run} loading="Loading run…" updating={run.isFetching}>
  {#if run.data}
    <dl class="detail-list">
      <dt>Project</dt>
      <dd><EntityName id={run.data.project_id} lookup={projects} /></dd>
      <dt>API key</dt>
      <dd><EntityName id={run.data.api_key_id} lookup={apiKeys} /></dd>
      <dt>Route revision</dt>
      <dd><code>{run.data.route_revision_id ?? 'None'}</code></dd>
      <dt>Publication revision</dt>
      <dd><code>{run.data.revision_id ?? 'None'}</code></dd>
      <dt>Started</dt>
      <dd>{formatDate(run.data.created_at)}</dd>
    </dl>
    {#if selectedSpanID}
      <section class="section" aria-labelledby="selected-span">
        <h2 id="selected-span">Selected span</h2>
        <QueryView query={selectedSpan} loading="Loading selected span…" updating={selectedSpan.isFetching} compact>
          {#if selectedSpan.data?.items.length}
            {@const span = selectedSpan.data.items[0]}
            <dl class="detail-list">
              <dt>Evidence ID</dt>
              <dd><code>{span.id}</code></dd>
              <dt>Trace ID</dt>
              <dd><code>{span.trace_id}</code></dd>
              <dt>Span ID</dt>
              <dd><code>{span.span_id}</code></dd>
              <dt>Attempt</dt>
              <dd><code>{span.attempt_id ?? 'Run only'}</code></dd>
              <dt>Category / status</dt>
              <dd>
                {stateTitle(span.category)} / {spanStatus[span.status]}
              </dd>
              <dt>Started</dt>
              <dd>{spanTime(span.started_nanos)}</dd>
              <dt>Ended</dt>
              <dd>{spanTime(span.ended_nanos)}</dd>
            </dl>
          {:else}
            <p>The referenced span is no longer available in this run.</p>
          {/if}
        </QueryView>
      </section>
    {/if}
    {#if selectedStepID}
      {#if run.data.steps.some((step) => step.id === selectedStepID)}
        <p>
          Referenced step <a href={`#step-${selectedStepID}`}>
            <code>{selectedStepID}</code>
          </a>
        </p>
      {:else}
        <p>The referenced step is no longer available in this run.</p>
      {/if}
    {/if}
    <section class="section" aria-labelledby="steps">
      <h2 id="steps">Steps and attempts</h2>
      <p class="section-help">Unresolved exposure is reserved, not charged.</p>
      <QueryTable
        emptyText="Run the agent to see its steps and attempts."
        rows={run.data.steps}
        key={(step) => step.id}
        label="Run steps and attempts"
        emptyTitle="No steps recorded"
        rowId={(step) => `step-${step.id}`}
        rowClass={(step) => (step.id === selectedStepID ? 'selected-evidence' : undefined)}
        columns={[
          'Step / tool',
          'Attempt',
          'State / outcome',
          'Observed cost / charge',
          'Unresolved cost / charge',
          'Started'
        ]}
      >
        {#snippet row(step)}
          <td>
            {#if step.id === selectedStepID}<strong> Selected evidence </strong><br /><code>{step.id}</code><br
              />{/if}{step.ordinal + 1}. {stateTitle(step.kind)}{#if step.tool_alias}<br /><code>
                {step.tool_alias}
              </code>{/if}
          </td>
          <td><code>{step.dispatch_id}</code></td>

          <td>
            {stateTitle(step.state)}{#if step.tool_status}
              <br />
              Tool: {stateLabel(step.tool_status)}{step.tool_is_error ? ' (tool error)' : ''}
            {/if}{#if step.bound_violation}
              <br />Bound exceeded
            {/if}
          </td>

          <td>
            {#if step.pricing_state === 'unpriced'}
              Unknown (unpriced)
            {:else}
              {step.observed_cost} / {step.observed_charge}
              {step.currency}
              {#if step.pricing_state === 'free'}<br />Free{/if}
            {/if}
          </td>
          <td>
            {#if step.pricing_state === 'unpriced'}
              Unknown (unpriced)
            {:else}
              {step.remaining_cost} / {step.remaining_charge}
              {step.currency}
            {/if}
          </td>
          <td>{formatDate(step.created_at)}</td>
        {/snippet}
      </QueryTable>
    </section>
    <section class="section" aria-labelledby="approvals">
      <h2 id="approvals">Approvals</h2>
      <QueryTable
        emptyText="Requests for approval appear here when the run requires them."
        rows={run.data.approvals}
        key={(approval) => approval.id}
        label="Run approvals"
        emptyTitle="No approvals recorded"
        columns={['Approval', 'Expires', 'Consumed', 'Attempt']}
      >
        {#snippet row(approval)}
          <td><code>{approval.id}</code></td>
          <td>{formatDate(approval.expires_at)}</td>
          <td>
            {approval.consumed_at ? formatDate(approval.consumed_at) : 'Not consumed'}
          </td>
          <td><code>{approval.dispatch_id ?? 'None'}</code></td>
        {/snippet}
      </QueryTable>
    </section>
    <section class="section" aria-labelledby="spans">
      <h2 id="spans">Linked spans</h2>
      <QueryTable
        query={spans}
        rows={spans.data?.items}
        key={(span) => span.id}
        label="Linked spans"
        loading="Loading spans…"
        compact
        emptyTitle="No linked spans recorded"
        emptyText="Trace spans associated with this run will appear here once telemetry is ingested."
        columns={['Trace / span', 'Attempt', 'Category / status', 'Started', 'Ended']}
        pages={{ state: pagination, next: spans.data?.nextCursor, label: 'Span pages', refresh: true }}
      >
        {#snippet row(span)}
          <td>
            <code>{span.trace_id}</code><br /><code>{span.span_id}</code>{#if span.parent_span_id}<br />Parent
              <code>{span.parent_span_id}</code>{/if}
          </td>
          <td><code>{span.attempt_id ?? 'Run only'}</code></td>
          <td>{stateTitle(span.category)} / {spanStatus[span.status]}</td>
          <td>{spanTime(span.started_nanos)}</td>
          <td>{spanTime(span.ended_nanos)}</td>
        {/snippet}
      </QueryTable>
    </section>
  {/if}
</QueryView>

<style>
  :global(.selected-evidence) {
    background: var(--surface-hover);
  }
</style>
