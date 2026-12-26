<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import Button from '#lib/components/Button.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import MCPServerEditor from './MCPServerEditor.svelte';
  import MCPCatalogReview from './MCPCatalogReview.svelte';
  import MCPExecutables from './MCPExecutables.svelte';
  import { getServer, retireServer, type MCPServer } from './serverApi.js';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import { agentQueries } from '#lib/features/agents/queries.js';
  import { transportLabels } from './serverDraft.js';

  const access = useRole();
  const client = useQueryClient();
  const servers = createQuery(agentQueries.servers);
  const projects = createQuery(projectQueries.memberships);
  let selected = $state('');
  let editorVersion = $state(0);
  let editorOpen = $state(false);
  let editor = $state<ReturnType<typeof MCPServerEditor>>();
  const detail = createQuery(() => ({
    queryKey: agentKeys.server(selected),
    queryFn: ({ signal }) => getServer(selected, signal),
    enabled: Boolean(selected)
  }));
  const current = $derived(detail.data ?? null);
  const selectedSummary = $derived(servers.data?.find((server) => server.id === selected) ?? null);
  const canEdit = $derived(access.allows('PUT /api/v1/mcp-servers/{server_id}'));

  async function select(id: string) {
    if (editor?.isDirty() && !(await confirmDiscardChanges(true))) return;
    selected = id;
    editorVersion += 1;
    editorOpen = true;
  }
  async function saved(server: MCPServer) {
    client.setQueryData(agentKeys.server(server.id), server);
    selected = '';
    editorOpen = false;
    notify('Server certified and available to toolsets');
    await client.invalidateQueries({ queryKey: agentKeys.servers() });
  }
</script>

<PageTitle title="MCP servers" />
<PageHeader title="MCP servers">
  {#snippet actions()}
    {#if access.allows('POST /api/v1/mcp-servers')}
      <Button variant="primary" disabled={!projects.data} onclick={() => select('')}>New server</Button>
    {/if}
  {/snippet}
</PageHeader>
<QueryError query={projects} />

{#snippet emptyAction()}
  {#if access.allows('POST /api/v1/mcp-servers')}
    <Button variant="primary" disabled={!projects.data} onclick={() => select('')}>New server</Button>
  {/if}
{/snippet}

<QueryTable
  query={servers}
  rows={servers.data}
  key={(server) => server.id}
  label="MCP servers"
  loading="Loading servers…"
  caption="Registered MCP servers"
  emptyTitle="No MCP servers yet"
  emptyText="Register an MCP server to certify and expose tools to agent toolsets."
  {emptyAction}
  columns={['Server', 'Transport', 'State', 'Certified revision', { label: 'Actions', hidden: true }]}
>
  {#snippet row(server)}
    <td><strong>{server.name}</strong></td>
    <td>{transportLabels[server.transport]}</td>
    <td>
      {#if server.retired_at}
        <StatusBadge label="Retired" />
      {:else if server.enabled}
        <StatusBadge tone="success" label="Enabled" />
      {:else}
        <StatusBadge label="Disabled" />
      {/if}
    </td>
    <td>{server.revision}</td>
    <td>
      <div class="page-actions">
        <Button small srContext={server.name} onclick={() => select(server.id)}>{canEdit ? 'Edit' : 'View'}</Button>
        {#if !server.retired_at && access.allows('DELETE /api/v1/mcp-servers/{server_id}')}
          <ConfirmAction
            small
            danger
            label="Retire server"
            description={`Retire ${server.name} and stop new use of this server.`}
            identity={`${server.id}:${server.etag}`}
            run={(requestId) => retireServer(server, requestId)}
            done={async () => {
              await client.invalidateQueries({ queryKey: agentKeys.servers() });
            }}
          />
        {/if}
      </div>
    </td>
  {/snippet}
</QueryTable>

{#if editorOpen}
  <FormDialog
    title={current?.name ?? selectedSummary?.name ?? (selected ? 'MCP server' : 'New MCP server')}
    placement="side"
    size="wide"
    busy={false}
    dirty={editor?.isDirty() ?? false}
    onClose={() => {
      editorOpen = false;
      selected = '';
    }}
  >
    {#if selected}
      <QueryView query={detail} loading="Loading server…" errorTitle="Server didn’t load" keepOnRefreshError>
        {#if current}
          <details class="stack-card">
            <summary>Certified tool catalog</summary>
            <CodeBlock label="Certified tool catalog">{JSON.stringify(current.catalog, null, 2)}</CodeBlock>
          </details>
          {#if !current.retired_at && current.transport !== 'stdio' && access.allows('POST /api/v1/mcp-servers/{server_id}/catalog-preview')}
            {#key current.id}
              <MCPCatalogReview
                {current}
                canApprove={() => confirmDiscardChanges(editor?.isDirty() ?? false)}
                onsaved={saved}
              />
            {/key}
          {/if}
          {#if !current.retired_at && access.allows('PUT /api/v1/mcp-servers/{server_id}')}
            {#key `${current.id}:${editorVersion}`}
              <MCPServerEditor
                bind:this={editor}
                {current}
                reload={() => {
                  editorVersion += 1;
                }}
                projects={projects.data ?? []}
                onsaved={saved}
              />
            {/key}
          {/if}
        {/if}
      </QueryView>
    {:else if access.allows('POST /api/v1/mcp-servers')}
      {#key `new:${editorVersion}`}
        <MCPServerEditor
          bind:this={editor}
          current={null}
          reload={() => {
            editorVersion += 1;
          }}
          projects={projects.data ?? []}
          onsaved={saved}
        />
      {/key}
    {/if}
  </FormDialog>
{/if}

<MCPExecutables />
