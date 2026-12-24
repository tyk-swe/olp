<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { formatDate } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { agentQueries } from '#lib/features/agents/queries.js';
  import ProjectFilter from '#lib/features/agents/ProjectFilter.svelte';

  const access = useRole();
  let projectID = $state('');
  const pagination = $state(emptyCursorHistory());
  const projects = createQuery(projectQueries.memberships);
  const investigations = createQuery(() => agentQueries.investigations(projectID, pagination.cursor));
</script>

<PageTitle title="Investigations" />
<PageHeader title="Investigations">
  {#snippet actions()}
    {#if access.allows('POST /api/v1/investigations')}
      <a class="button button-primary" href={resolve('investigations/new')}> New investigation </a>
    {/if}
  {/snippet}
</PageHeader>
<ProjectFilter
  {projects}
  onFilter={(value) => {
    projectID = value;
    resetCursor(pagination);
  }}
/>
{#snippet emptyAction()}
  {#if access.allows('POST /api/v1/investigations') && !pagination.cursor}
    <a class="button button-primary" href={resolve('investigations/new')}> New investigation </a>
  {/if}
{/snippet}

<QueryTable
  query={investigations}
  rows={investigations.data?.items}
  key={(investigation) => investigation.id}
  label="Investigations"
  loading="Loading investigations…"
  emptyTitle="No investigations in this view"
  emptyText="Save an investigation to capture filtered runs, tasks, and evidence references."
  {emptyAction}
  columns={['Summary', 'Project', 'Saved']}
  pages={{ state: pagination, next: investigations.data?.nextCursor, label: 'Investigation pages', refresh: true }}
>
  {#snippet row(investigation)}
    <td>
      <a class="table-link" href={resolve(`investigations/${investigation.id}`)}>{investigation.summary}</a>
    </td>
    <td>
      {projects.data?.find((project) => project.id === investigation.project_id)?.name ?? investigation.project_id}
    </td>
    <td>{formatDate(investigation.created_at)}</td>
  {/snippet}
</QueryTable>
