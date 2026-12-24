<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import { formatDate } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { agentQueries } from '#lib/features/agents/queries.js';
  import ProjectFilter from '#lib/features/agents/ProjectFilter.svelte';

  let projectID = $state('');
  const pagination = $state(emptyCursorHistory());
  const projects = createQuery(projectQueries.memberships);
  const runs = createQuery(() => agentQueries.runs(projectID, pagination.cursor));
</script>

<ProjectFilter
  {projects}
  onFilter={(value) => {
    projectID = value;
    resetCursor(pagination);
  }}
/>
<QueryTable
  query={runs}
  rows={runs.data?.items}
  key={(run) => run.id}
  label="Agent runs"
  loading="Loading runs…"
  emptyTitle="No runs in this view"
  emptyText="Agent runs appear here as workloads execute against published routes and toolsets."
  columns={['Run', 'Project', 'API key', 'Started']}
  pages={{ state: pagination, next: runs.data?.nextCursor, label: 'Run pages', refresh: true }}
>
  {#snippet row(run)}
    <td><a class="table-link" href={resolve(`activity/runs/${run.id}`)}><code>{run.id}</code></a></td>
    <td>{projects.data?.find((project) => project.id === run.project_id)?.name ?? run.project_id}</td>
    <td><code>{run.api_key_id}</code></td>
    <td>{formatDate(run.created_at)}</td>
  {/snippet}
</QueryTable>
