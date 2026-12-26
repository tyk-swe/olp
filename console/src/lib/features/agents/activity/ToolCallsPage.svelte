<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { apiKeyLookup, projectLookup } from '#lib/domain/entityLookup.svelte.js';
  import { apiKeyOptions, projectOptions } from '#lib/domain/options.js';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import { listToolCalls, type ToolCall } from './activityApi.js';

  let project = $state('');
  let key = $state('');
  let applied = $state.raw({ project: '', key: '' });
  const pagination = $state(emptyCursorHistory());
  const calls = createQuery(() => ({
    queryKey: agentKeys.toolCalls(applied.project, applied.key, pagination.cursor),
    queryFn: ({ signal }) => listToolCalls(applied.project, applied.key, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));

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

<form
  novalidate
  class="filter-bar"
  onsubmit={(event) => {
    event.preventDefault();
    applied = { project, key: key.trim().toLowerCase() };
    resetCursor(pagination);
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
  <Button type="submit">Filter</Button>
</form>
<QueryTable
  query={calls}
  rows={calls.data?.items}
  key={(value) => value.id}
  label="Tool calls"
  loading="Loading tool calls…"
  filtering={Boolean(applied.project || applied.key)}
  itemLabel={['tool call', 'tool calls']}
  emptyTitle="No tool calls in this view"
  emptyText="Recorded MCP and tool call attempts matching your filters will appear here."
  columns={[
    'Tool / attempt',
    'Outcome / debit',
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
    <td>{stateTitle(value.status)}<br />{stateTitle(value.debit_state)}</td>
    <td>
      {value.unit_price ?? 'Unpriced'}
      {value.currency ?? ''}<br />{stateTitle(value.pricing_state)}
    </td>
    <td aria-label="Observed cost and charge">{observedAmounts(value)}</td>
    <td aria-label="Unresolved cost and charge">{value.remaining_cost} / {value.remaining_charge}</td>
    <td>{formatDate(value.started_at)}</td>
  {/snippet}
</QueryTable>
