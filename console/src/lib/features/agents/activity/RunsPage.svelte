<script lang="ts">
  import EntityName from '#lib/components/EntityName.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { apiKeyLookup, lookupFrom } from '#lib/domain/entityLookup.svelte.js';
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
  const projectNames = lookupFrom(projects);
  const apiKeys = apiKeyLookup();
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
    <td><EntityName id={run.project_id} lookup={projectNames} /></td>
    <td><EntityName id={run.api_key_id} lookup={apiKeys} /></td>
    <td>{formatDate(run.created_at)}</td>
  {/snippet}
</QueryTable>
