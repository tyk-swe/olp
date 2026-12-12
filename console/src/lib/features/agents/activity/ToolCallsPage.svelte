<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { agentKeys } from '#lib/features/agents/agentKeys.js';
  import { listToolCalls, type ToolCall } from './activityApi.js';
  import ListPager from '#lib/features/agents/ListPager.svelte';

  let project = $state('');
  let key = $state('');
  let applied = $state.raw({ project: '', key: '' });
  const pagination = $state(emptyCursorHistory());
  const projects = createQuery(projectQueries.memberships);
  const calls = createQuery(() => ({
    queryKey: agentKeys.toolCalls(applied.project, applied.key, pagination.cursor),
    queryFn: ({ signal }) => listToolCalls(applied.project, applied.key, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));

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

<PageTitle title="Tool calls" />
<form
  class="filter-bar"
  onsubmit={(event) => {
    event.preventDefault();
    applied = { project, key: key.trim() };
    resetCursor(pagination);
  }}
>
  <SelectField
    label="Project"
    placeholder="All authorized projects"
    options={(projects.data ?? []).map((value) => ({ value: value.id, label: value.name }))}
    bind:value={project}
  />
  <InputField label="API key UUID (optional)" pattern={'[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}'} bind:value={key} />
  <Button type="submit">Filter</Button>
</form>
{#if projects.error}
  <Callout tone="danger">{errorMessage(projects.error)}</Callout>
{/if}
<QueryTable
  query={calls}
  rows={calls.data?.items}
  key={(value) => value.id}
  label="Tool calls"
  loading="Loading tool calls…"
  emptyTitle="No tool calls in this view"
  columns={[
    'Tool / attempt',
    'Outcome / debit',
    'Unit price',
    'Observed cost / charge',
    'Unresolved cost / charge',
    'Started'
  ]}
>
  {#snippet row(value)}
    <td>
      <code>{value.tool_alias}</code>
      <details>
        <summary>Attempt {value.id}</summary>
        <a class="table-link" href={resolve(`activity/tool-calls/${value.id}`)}> Inspect and resolve </a>
        <dl class="detail-list">
          <dt>Dispatch</dt>
          <dd><code>{value.dispatch_id}</code></dd>
          <dt>Project</dt>
          <dd><code>{value.project_id}</code></dd>
          <dt>API key</dt>
          <dd><code>{value.api_key_id}</code></dd>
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
          <pre class="code-block">{JSON.stringify(value.guardrail_decisions, null, 2)}</pre>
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
<ListPager {pagination} query={calls} label="Tool call pages" />
