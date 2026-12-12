<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { formatDate } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { agentQueries } from '#lib/features/agents/queries.js';
  import ListPager from '#lib/features/agents/ListPager.svelte';
  import ProjectFilter from '#lib/features/agents/ProjectFilter.svelte';

  const access = useRole();
  let projectID = $state('');
  const pagination = $state(emptyCursorHistory());
  const projects = createQuery(projectQueries.memberships);
  const investigations = createQuery(() => agentQueries.investigations(projectID, pagination.cursor));
</script>

<PageTitle title="Investigations" />
<PageHeader
  title="Investigations"
  description="Saved filters, evidence references and operator summaries for your projects."
>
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
<QueryTable
  query={investigations}
  rows={investigations.data?.items}
  key={(investigation) => investigation.id}
  label="Investigations"
  loading="Loading investigations…"
  emptyTitle="No investigations in this view"
  columns={['Summary', 'Project', 'Saved']}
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
<ListPager {pagination} query={investigations} label="Investigation pages" />
