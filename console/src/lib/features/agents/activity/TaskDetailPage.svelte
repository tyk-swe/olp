<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { SECTION_COPY } from '#lib/copy/glossary.js';
  import { apiKeyLookup, projectLookup } from '#lib/domain/entityLookup.svelte.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import { getRemoteTask, cancelRemoteTask } from './activityApi.js';
  import { agentQueries } from '#lib/features/agents/queries.js';

  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  const access = useRole();
  const action = useMutation();
  let remote = $state<Awaited<ReturnType<typeof getRemoteTask>> | null>(null);
  let observedAt = $state('');
  const acceptRemote = (value: Awaited<ReturnType<typeof getRemoteTask>>) => {
    remote = value;
    observedAt = formatDate(new Date().toISOString());
  };
  let { taskID }: { taskID: string } = $props();
  const projects = projectLookup();
  const apiKeys = apiKeyLookup();
  const task = createQuery(() => agentQueries.task(taskID));
</script>

<PageTitle title={SECTION_COPY.agentToAgentTasks.singular} />
<PageHeader
  title="Task"
  description={taskID}
  back={{ href: resolve('activity/tasks'), label: SECTION_COPY.agentToAgentTasks.backLabel }}
>
  {#snippet actions()}
    {#if task.data && !task.isError}
      <Button disabled={task.isFetching} aria-busy={task.isFetching} onclick={() => task.refetch()}>Refresh</Button>
    {/if}
  {/snippet}
</PageHeader>
<QueryView query={task} loading="Loading task…" updating={task.isFetching}>
  {#if task.data}
    <dl class="detail-list">
      <dt>State</dt>
      <dd>{stateTitle(task.data.state)}</dd>
      <dt>Callbacks admitted</dt>
      <dd>{task.data.callback_attempts}</dd>
      <dt>Project</dt>
      <dd><EntityName id={task.data.project_id} lookup={projects} /></dd>
      <dt>API key</dt>
      <dd><EntityName id={task.data.api_key_id} lookup={apiKeys} /></dd>
      <dt>Agent publication</dt>
      <dd><code>{task.data.publication_id}</code></dd>
      <dt>Revision</dt>
      <dd><code>{task.data.revision_id}</code></dd>
      {#if task.data.agent_principal_id}
        <dt>Initiating agent</dt>
        <dd><code>{task.data.agent_principal_id}</code></dd>
      {/if}
      {#if task.data.member_principal_id}
        <dt>Consenting member</dt>
        <dd><code>{task.data.member_principal_id}</code></dd>
      {/if}
      {#if task.data.delegation_pair_id}
        <dt>Delegation pair</dt>
        <dd><code>{task.data.delegation_pair_id}</code></dd>
      {/if}
      <dt>Started</dt>
      <dd>{formatDate(task.data.created_at)}</dd>
      <dt>Deadline</dt>
      <dd>{formatDate(task.data.deadline_at)}</dd>
    </dl>
    <section class="section" aria-labelledby="remote-fees">
      <h2 id="remote-fees">Remote message fees</h2>
      <p class="section-help">Unresolved exposure is reserved, not charged.</p>
      <QueryTable
        emptyText="Fees appear after the remote agent sends billable messages."
        rows={task.data.remote_fees}
        key={(fee) => fee.dispatch_id}
        label="Remote message fees"
        emptyTitle="No remote message fees recorded"
        columns={['Run', 'State', 'Observed cost / charge', 'Unresolved cost / charge', 'Started']}
      >
        {#snippet row(fee)}
          <td>
            <a class="table-link" href={resolve(`activity/runs/${fee.run_id}`)}>
              <code>{fee.run_id}</code>
            </a>
          </td>
          <td>{stateTitle(fee.state)}</td>
          <td aria-label="Observed cost and charge">
            {fee.observed_cost} / {fee.observed_charge}
            {fee.currency}
          </td>
          <td aria-label="Unresolved cost and charge">
            {fee.remaining_cost} / {fee.remaining_charge}
            {fee.currency}
          </td>
          <td>{formatDate(fee.created_at)}</td>
        {/snippet}
      </QueryTable>
    </section>
    <section class="section" aria-labelledby="callback-models">
      <h2 id="callback-models">Callback model usage</h2>
      <QueryTable
        emptyText="Model callbacks appear here when this task makes inference requests."
        rows={task.data.callback_models}
        key={(model, index) => model.attempt_id ?? `${model.request_id}-${index}`}
        label="Callback model usage"
        emptyTitle="No model callback accounting recorded"
        columns={['Request', 'Pricing', 'Observed cost / charge', 'Unresolved cost / charge']}
      >
        {#snippet row(model)}
          <td><code>{model.request_id}</code></td><td>
            {stateTitle(model.state)}
          </td>
          <td>
            {model.observed_cost ?? 'Unknown'} / {model.observed_charge ?? 'Unknown'}
            {model.currency ?? ''}
          </td>
          <td>
            {model.remaining_cost ?? 'Unknown'} / {model.remaining_charge ?? 'Unknown'}
            {model.currency ?? ''}
          </td>
        {/snippet}
      </QueryTable>
    </section>
    <section class="section" aria-labelledby="callback-tools">
      <h2 id="callback-tools">Callback tool usage</h2>
      <QueryTable
        emptyText="Tool callbacks appear here when this task invokes tools."
        rows={task.data.callback_tools}
        key={(tool) => tool.dispatch_id}
        label="Callback tool usage"
        emptyTitle="No tool callback accounting recorded"
        columns={['Run', 'State', 'Pricing', 'Observed cost / charge', 'Unresolved cost / charge']}
      >
        {#snippet row(tool)}
          <td>
            <a class="table-link" href={resolve(`activity/runs/${tool.run_id}`)}>
              <code>{tool.run_id}</code>
            </a>
          </td>
          <td>{stateTitle(tool.state)}</td>
          <td>{stateTitle(tool.pricing_state)}</td>
          <td>
            {tool.observed_cost ?? 'Unknown'} / {tool.observed_charge ?? 'Unknown'}
            {tool.currency}
          </td>
          <td>
            {tool.remaining_cost ?? 'Unknown'} / {tool.remaining_charge ?? 'Unknown'}
            {tool.currency}
          </td>
        {/snippet}
      </QueryTable>
    </section>
  {/if}
</QueryView>

{#if task.data && access.allows('POST /api/v1/a2a-tasks/{task_id}/cancel')}
  <section class="card stack-card" aria-labelledby="remote-task">
    <h2 id="remote-task">Remote task</h2>
    <div class="page-actions">
      <Button
        disabled={action.busy}
        busy={action.key === 'fetch-remote'}
        onclick={() => action.run(() => getRemoteTask(taskID), acceptRemote, { key: 'fetch-remote' })}
      >
        Fetch remote status
      </Button>
      <ConfirmAction
        danger
        label="Cancel remote task"
        description="Ask the remote agent to cancel this task"
        identity={taskID}
        {action}
        run={() => cancelRemoteTask(taskID)}
        done={async (result) => {
          acceptRemote(result);
          await task.refetch();
        }}
      />
    </div>
    {#if remote}<p>
        Remote state {remote.status.state}, retrieved {observedAt}
      </p>
      <CodeBlock label="Remote task status">{JSON.stringify(remote, null, 2)}</CodeBlock>{/if}
  </section>
{/if}
