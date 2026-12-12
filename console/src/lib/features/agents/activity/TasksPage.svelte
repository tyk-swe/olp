<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { agentQueries } from '#lib/features/agents/queries.js';
  import ListPager from '#lib/features/agents/ListPager.svelte';
  import ProjectFilter from '#lib/features/agents/ProjectFilter.svelte';

  let projectID = $state('');
  const pagination = $state(emptyCursorHistory());
  const projects = createQuery(projectQueries.memberships);
  const tasks = createQuery(() => agentQueries.tasks(projectID, pagination.cursor));
</script>

<PageTitle title="A2A tasks" />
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
  label="A2A tasks"
  loading="Loading tasks…"
  emptyTitle="No tasks in this view"
  columns={['Task', 'Project', 'State', 'Callbacks', 'Started']}
>
  {#snippet row(task)}
    <td><a class="table-link" href={resolve(`activity/tasks/${task.id}`)}><code>{task.id}</code></a></td>
    <td>{projects.data?.find((project) => project.id === task.project_id)?.name ?? task.project_id}</td>
    <td>{stateTitle(task.state)}</td>
    <td>{task.callback_attempts}</td>
    <td>{formatDate(task.created_at)}</td>
  {/snippet}
</QueryTable>
<ListPager {pagination} query={tasks} label="Task pages" />
