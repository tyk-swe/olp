<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { SECTION_COPY, SECTIONS } from '#lib/copy/glossary.js';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { agentQueries } from '#lib/features/agents/queries.js';
  import ProjectFilter from '#lib/features/agents/ProjectFilter.svelte';

  let projectID = $state('');
  const pagination = $state(emptyCursorHistory());
  const projects = createQuery(projectQueries.memberships);
  const tasks = createQuery(() => agentQueries.tasks(projectID, pagination.cursor));
</script>

<ProjectFilter
  {projects}
  onFilter={(value) => {
    projectID = value;
    resetCursor(pagination);
  }}
/>
<QueryTable
  query={tasks}
  rows={tasks.data?.items}
  key={(task) => task.id}
  label={SECTIONS.agentToAgentTasks}
  loading={SECTION_COPY.agentToAgentTasks.loading}
  emptyTitle={SECTION_COPY.agentToAgentTasks.emptyTitle}
  emptyText="Agent-to-agent tasks will appear here once workloads start delegating work."
  columns={['Task', 'Project', 'State', 'Callbacks', 'Started']}
  pages={{
    state: pagination,
    next: tasks.data?.nextCursor,
    label: SECTION_COPY.agentToAgentTasks.pagesLabel,
    refresh: true
  }}
>
  {#snippet row(task)}
    <td><a class="table-link" href={resolve(`activity/tasks/${task.id}`)}><code>{task.id}</code></a></td>
    <td>{projects.data?.find((project) => project.id === task.project_id)?.name ?? task.project_id}</td>
    <td>{stateTitle(task.state)}</td>
    <td>{task.callback_attempts}</td>
    <td>{formatDate(task.created_at)}</td>
  {/snippet}
</QueryTable>
