<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { SECTION_COPY } from '#lib/copy/glossary.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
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
      <dd><code>{task.data.project_id}</code></dd>
      <dt>API key</dt>
      <dd><code>{task.data.api_key_id}</code></dd>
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
      {#if !task.data.remote_fees.length}
        <EmptyState title="No remote message fees recorded">
          Fees reported for remote agent messages on this task will appear here.
        </EmptyState>
      {:else}
        <ScrollTable label="Remote message fees">
          <table class="data-table">
            <caption class="sr-only">Remote message fees</caption>
            <thead>
              <tr>
                <th scope="col">Run</th>
                <th scope="col">State</th>
                <th scope="col">Observed cost / charge</th>
                <th scope="col">Unresolved cost / charge</th>
                <th scope="col">Started</th>
              </tr>
            </thead>

            <tbody>
              {#each task.data.remote_fees as fee (fee.dispatch_id)}
                <tr>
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
                </tr>
              {/each}
            </tbody>
          </table>
        </ScrollTable>
      {/if}
    </section>
    <section class="section" aria-labelledby="callback-models">
      <h2 id="callback-models">Callback model usage</h2>
      {#if !task.data.callback_models.length}
        <EmptyState title="No model callback accounting recorded">
          Model requests billed back to this task will appear here once recorded.
        </EmptyState>
      {:else}
        <ScrollTable label="Callback model usage">
          <table class="data-table">
            <caption class="sr-only">Callback model usage</caption>
            <thead>
              <tr>
                <th scope="col">Request</th><th scope="col">Pricing</th><th scope="col"> Observed cost / charge </th><th
                  scope="col"
                >
                  Unresolved cost / charge
                </th>
              </tr>
            </thead>
            <tbody>
              {#each task.data.callback_models as model, index (model.attempt_id ?? `${model.request_id}-${index}`)}
                <tr>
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
                </tr>
              {/each}
            </tbody>
          </table>
        </ScrollTable>
      {/if}
    </section>
    <section class="section" aria-labelledby="callback-tools">
      <h2 id="callback-tools">Callback tool usage</h2>
      {#if !task.data.callback_tools.length}
        <EmptyState title="No tool callback accounting recorded">
          Tool executions billed back to this task will appear here once recorded.
        </EmptyState>
      {:else}
        <ScrollTable label="Callback tool usage">
          <table class="data-table">
            <caption class="sr-only">Callback tool usage</caption>
            <thead>
              <tr>
                <th scope="col">Run</th>
                <th scope="col">State</th>
                <th scope="col">Pricing</th>
                <th scope="col">Observed cost / charge</th>
                <th scope="col">Unresolved cost / charge</th>
              </tr>
            </thead>

            <tbody>
              {#each task.data.callback_tools as tool (tool.dispatch_id)}
                <tr>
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
                </tr>
              {/each}
            </tbody>
          </table>
        </ScrollTable>
      {/if}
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
