<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { apiKeyLookup, projectLookup } from '#lib/domain/entityLookup.svelte.js';
  import { apiKeyOptions, mcpServerOptions, projectOptions } from '#lib/domain/options.js';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { formatDate, formatLatency, stateTitle } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import {
    getToolCallAnalytics,
    getToolCallAnalyticsBreakdown,
    listToolCalls,
    type ToolCall,
    type ToolCallStatus
  } from './activityApi.js';
  import ToolCallsAnalyticsPanel from './ToolCallsAnalyticsPanel.svelte';

  type TimeRangeOption = 'all' | '24h' | '7d' | '30d';

  const statusOptions: Record<'' | ToolCallStatus, string> = {
    '': 'All statuses',
    dispatched: 'Dispatched',
    succeeded: 'Succeeded',
    upstream_error: 'Upstream error',
    outcome_unknown: 'Outcome unknown',
    settled: 'Settled',
    not_accepted: 'Not accepted',
    refused_unpriced: 'Refused unpriced',
    guardrail_blocked: 'Guardrail blocked'
  };

  const timeRangeOptions: Record<TimeRangeOption, string> = {
    all: 'All time',
    '24h': 'Last 24 hours',
    '7d': 'Last 7 days',
    '30d': 'Last 30 days'
  };

  interface AppliedFilters {
    project: string;
    key: string;
    server: string;
    toolAlias: string;
    status: '' | ToolCallStatus;
    isError: boolean;
    timeRange: TimeRangeOption;
    windowStart: string;
    windowEnd: string;
  }

  function computeWindow(range: TimeRangeOption): { start: string; end: string } {
    const end = new Date();
    const hours = range === '30d' ? 30 * 24 : range === '7d' ? 7 * 24 : 24;
    const start = new Date(end.getTime() - hours * 60 * 60 * 1000);
    return { start: start.toISOString(), end: end.toISOString() };
  }

  const initialWindow = computeWindow('24h');

  let project = $state('');
  let key = $state('');
  let server = $state('');
  let toolAlias = $state('');
  let status = $state<'' | ToolCallStatus>('');
  let isError = $state(false);
  let timeRange = $state<TimeRangeOption>('all');
  let breakdownDimension = $state<'server' | 'tool_alias'>('server');

  let applied = $state.raw<AppliedFilters>({
    project: '',
    key: '',
    server: '',
    toolAlias: '',
    status: '',
    isError: false,
    timeRange: 'all',
    windowStart: initialWindow.start,
    windowEnd: initialWindow.end
  });

  const pagination = $state(emptyCursorHistory());

  const analyticsGranularity = $derived<'hour' | 'day'>(
    applied.timeRange === '7d' || applied.timeRange === '30d' ? 'day' : 'hour'
  );

  const analyticsWindowLabel = $derived(
    applied.timeRange === 'all' ? 'Last 24 hours' : timeRangeOptions[applied.timeRange]
  );

  const listQueryFilters = $derived({
    project: applied.project || undefined,
    key: applied.key || undefined,
    server: applied.server || undefined,
    toolAlias: applied.toolAlias || undefined,
    status: applied.status || undefined,
    isError: applied.isError || undefined,
    startedAfter: applied.timeRange === 'all' ? undefined : applied.windowStart,
    startedBefore: applied.timeRange === 'all' ? undefined : applied.windowEnd
  });

  const analyticsQueryFilters = $derived({
    start: applied.windowStart,
    end: applied.windowEnd,
    granularity: analyticsGranularity,
    project: applied.project || undefined,
    key: applied.key || undefined,
    server: applied.server || undefined,
    toolAlias: applied.toolAlias || undefined,
    status: applied.status || undefined,
    isError: applied.isError || undefined
  });

  const calls = createQuery(() => ({
    queryKey: agentKeys.toolCalls(listQueryFilters, pagination.cursor),
    queryFn: ({ signal }) => listToolCalls(listQueryFilters, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));

  const analytics = createQuery(() => ({
    queryKey: agentKeys.toolCallAnalytics(analyticsQueryFilters),
    queryFn: ({ signal }) => getToolCallAnalytics(analyticsQueryFilters, signal),
    placeholderData: keepPreviousData
  }));

  const breakdown = createQuery(() => ({
    queryKey: agentKeys.toolCallBreakdown(breakdownDimension, analyticsQueryFilters),
    queryFn: ({ signal }) =>
      getToolCallAnalyticsBreakdown(
        {
          start: analyticsQueryFilters.start,
          end: analyticsQueryFilters.end,
          dimension: breakdownDimension,
          limit: 10,
          project: analyticsQueryFilters.project,
          key: analyticsQueryFilters.key,
          server: analyticsQueryFilters.server,
          toolAlias: analyticsQueryFilters.toolAlias,
          status: analyticsQueryFilters.status,
          isError: analyticsQueryFilters.isError
        },
        signal
      ),
    placeholderData: keepPreviousData
  }));

  const hasActiveFilters = $derived(
    Boolean(
      applied.project ||
      applied.key ||
      applied.server ||
      applied.toolAlias ||
      applied.status ||
      applied.isError ||
      applied.timeRange !== 'all'
    )
  );

  function applyFilters(overrides?: Partial<Omit<AppliedFilters, 'windowStart' | 'windowEnd'>>) {
    const nextRange = overrides?.timeRange ?? timeRange;
    const window = computeWindow(nextRange);
    applied = {
      project: overrides?.project ?? project,
      key: (overrides?.key ?? key).trim().toLowerCase(),
      server: (overrides?.server ?? server).trim().toLowerCase(),
      toolAlias: (overrides?.toolAlias ?? toolAlias).trim(),
      status: overrides?.status ?? status,
      isError: overrides?.isError ?? isError,
      timeRange: nextRange,
      windowStart: window.start,
      windowEnd: window.end
    };
    resetCursor(pagination);
  }

  function clearFilters() {
    project = '';
    key = '';
    server = '';
    toolAlias = '';
    status = '';
    isError = false;
    timeRange = 'all';
    applyFilters();
  }

  function filterByServer(serverID: string) {
    server = serverID;
    applyFilters({ server: serverID });
  }

  function filterByToolAlias(alias: string) {
    toolAlias = alias;
    applyFilters({ toolAlias: alias });
  }

  const projects = projectLookup(() => Boolean(calls.data?.items.some((call) => call.project_id)));
  const apiKeys = apiKeyLookup(() => Boolean(calls.data?.items.some((call) => call.api_key_id)));
  const zeroAmount = /^0(?:\.0+)?$/;
  function observedAmounts(call: ToolCall) {
    if (
      call.pricing_state === 'unpriced' &&
      call.status === 'succeeded' &&
      call.debit_state === 'settled' &&
      zeroAmount.test(call.observed_cost) &&
      zeroAmount.test(call.observed_charge)
    ) {
      return 'Unknown (unpriced)';
    }
    return `${call.observed_cost} / ${call.observed_charge}`;
  }
</script>

<ToolCallsAnalyticsPanel
  {analytics}
  {breakdown}
  {breakdownDimension}
  onBreakdownDimensionChange={(next) => (breakdownDimension = next)}
  granularity={analyticsGranularity}
  windowStart={applied.windowStart}
  windowEnd={applied.windowEnd}
  windowLabel={analyticsWindowLabel}
  onFilterServer={filterByServer}
  onFilterToolAlias={filterByToolAlias}
/>

<form
  novalidate
  class="filter-bar"
  onsubmit={(event) => {
    event.preventDefault();
    applyFilters();
  }}
>
  <FormField label="Project">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={projectOptions} emptyLabel="All authorized projects" bind:value={project} />
    {/snippet}
  </FormField>
  <FormField label="API key (optional)">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={apiKeyOptions} emptyLabel="All API keys" bind:value={key} />
    {/snippet}
  </FormField>
  <FormField label="Server">
    {#snippet control(attributes)}
      <EntityPicker {...attributes} source={mcpServerOptions} emptyLabel="All MCP servers" bind:value={server} />
    {/snippet}
  </FormField>
  <InputField label="Tool alias" placeholder="t_..." bind:value={toolAlias} />
  <SelectField label="Status" options={statusOptions} bind:value={status} />
  <SelectField label="Time range" options={timeRangeOptions} bind:value={timeRange} />
  <div class="error-toggle">
    <CheckField label="Errors only" bind:checked={isError} />
  </div>
  <Button type="submit">Filter</Button>
  {#if hasActiveFilters}
    <Button type="button" onclick={clearFilters}>Clear</Button>
  {/if}
</form>

<QueryTable
  query={calls}
  rows={calls.data?.items}
  key={(value) => value.id}
  label="Tool calls"
  loading="Loading tool calls…"
  filtering={hasActiveFilters}
  itemLabel={['tool call', 'tool calls']}
  emptyTitle="No tool calls in this view"
  emptyText="Recorded MCP and tool call attempts matching your filters will appear here."
  columns={[
    'Tool / attempt',
    'Server',
    'Outcome / debit',
    { label: 'Duration', num: true },
    'Unit price',
    'Observed cost / charge',
    'Unresolved cost / charge',
    'Started'
  ]}
  pages={{ state: pagination, next: calls.data?.nextCursor, label: 'Tool call pages', refresh: true }}
>
  {#snippet row(value)}
    <td>
      <code>{value.tool_alias}</code>
      <details>
        <summary>Attempt {value.id}</summary>
        <a class="table-link" href={resolve(`activity/tool-calls/${value.id}`)}>
          Inspect and resolve <span class="sr-only">attempt {value.id}</span>
        </a>
        <dl class="detail-list">
          <dt>Dispatch</dt>
          <dd><code>{value.dispatch_id}</code></dd>
          <dt>Server</dt>
          <dd>{value.server_name || value.server_id}</dd>
          <dt>Project</dt>
          <dd><EntityName id={value.project_id} lookup={projects} /></dd>
          <dt>API key</dt>
          <dd><EntityName id={value.api_key_id} lookup={apiKeys} /></dd>
          <dt>Toolset revision</dt>
          <dd><code>{value.toolset_revision_id}</code></dd>
          <dt>Server revision</dt>
          <dd><code>{value.server_revision_id}</code></dd>
          <dt>Input digest</dt>
          <dd><code>{value.input_digest}</code></dd>
          <dt>Result digest</dt>
          <dd><code>{value.result_digest ?? 'Not observed'}</code></dd>
          <dt>Duration</dt>
          <dd>{value.duration_ms != null ? formatLatency(value.duration_ms) : 'Pending'}</dd>
          <dt>Completed</dt>
          <dd>{value.completed_at ? formatDate(value.completed_at) : 'Pending'}</dd>
        </dl>
        {#if value.identity_decisions.length}
          <h3>Identity decisions</h3>
          {#each value.identity_decisions as decision (decision.hook)}
            <p>{decision.hook}: {stateTitle(decision.outcome)}</p>
          {/each}
        {/if}
        {#if value.guardrail_decisions.length}
          <h3>Guardrail decisions</h3>
          <CodeBlock label="Guardrail decisions">{JSON.stringify(value.guardrail_decisions, null, 2)}</CodeBlock>
        {/if}
      </details>
    </td>
    <td>{value.server_name || value.server_id}</td>
    <td>
      {stateTitle(value.status)}
      {#if value.is_error}
        <StatusBadge tone="danger" label="Error" />
      {/if}
      <br />{stateTitle(value.debit_state)}
    </td>
    <td class="num">{value.duration_ms != null ? formatLatency(value.duration_ms) : 'Pending'}</td>
    <td>
      {value.unit_price ?? 'Unpriced'}
      {value.currency ?? ''}<br />{stateTitle(value.pricing_state)}
    </td>
    <td aria-label="Observed cost and charge">{observedAmounts(value)}</td>
    <td aria-label="Unresolved cost and charge">{value.remaining_cost} / {value.remaining_charge}</td>
    <td>{formatDate(value.started_at)}</td>
  {/snippet}
</QueryTable>

<style>
  .error-toggle {
    display: flex;
    align-items: center;
    align-self: end;
    min-height: 2.25rem;
  }
</style>
