<script lang="ts">
  import { resolve } from '$app/paths';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import Button from '#lib/components/Button.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import MCPServerCatalogDialog from './MCPServerCatalogDialog.svelte';
  import MCPJsonImportDialog from './MCPJsonImportDialog.svelte';
  import MCPServerEditor from './MCPServerEditor.svelte';
  import MCPExecutables from './MCPExecutables.svelte';
  import { retireServer, type MCPServer, type MCPServerCatalogEntry } from './serverApi.js';
  import { agentKeys, agentQueries } from '#lib/features/agents/queries.js';
  import { serverDraftFromCatalog, transportLabels, type ServerDraft } from './serverDraft.js';

  const access = useRole();
  const client = useQueryClient();
  const servers = createQuery(agentQueries.servers);
  const projects = createQuery(projectQueries.memberships);
  let editorVersion = $state(0);
  let editorOpen = $state(false);
  let editorInitialDraft = $state.raw<ServerDraft | undefined>(undefined);
  let catalogOpen = $state(false);
  let importOpen = $state(false);
  let editor = $state<ReturnType<typeof MCPServerEditor>>();
  const canEdit = $derived(access.allows('PUT /api/v1/mcp-servers/{server_id}'));
  const canCreate = $derived(access.allows('POST /api/v1/mcp-servers'));

  function openNew() {
    editorInitialDraft = undefined;
    editorVersion += 1;
    editorOpen = true;
  }

  function openCatalog() {
    catalogOpen = true;
  }

  function openImport() {
    importOpen = true;
  }

  function selectCatalogTemplate(entry: MCPServerCatalogEntry) {
    catalogOpen = false;
    editorInitialDraft = serverDraftFromCatalog(entry);
    editorVersion += 1;
    editorOpen = true;
  }

  async function saved(server: MCPServer) {
    client.setQueryData(agentKeys.server(server.id), server);
    editorOpen = false;
    editorInitialDraft = undefined;
    notify(
      server.transport === 'openapi'
        ? 'Server certified and available to toolsets'
        : 'Server registered. Preview and approve its tool catalog to expose tools.'
    );
    await client.invalidateQueries({ queryKey: agentKeys.servers() });
  }
</script>

<PageTitle title="MCP servers" />
<PageHeader title="MCP servers">
  {#snippet actions()}
    {#if canCreate}
      <Button variant="secondary" disabled={!projects.data} onclick={openImport}>Import mcp.json</Button>
      <Button variant="secondary" disabled={!projects.data} onclick={openCatalog}>Browse catalog</Button>
      <Button variant="primary" disabled={!projects.data} onclick={openNew}>New server</Button>
    {/if}
  {/snippet}
</PageHeader>
<QueryError query={projects} />

{#snippet emptyAction()}
  {#if canCreate}
    <div class="page-actions">
      <Button variant="secondary" disabled={!projects.data} onclick={openImport}>Import mcp.json</Button>
      <Button variant="secondary" disabled={!projects.data} onclick={openCatalog}>Browse catalog</Button>
      <Button variant="primary" disabled={!projects.data} onclick={openNew}>New server</Button>
    </div>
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
        <a class="button button-secondary button-sm" href={resolve(`mcp-servers/${server.id}`)}>
          {canEdit ? 'Edit' : 'View'}<span class="sr-only"> {server.name}</span>
        </a>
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

{#if catalogOpen && canCreate}
  <MCPServerCatalogDialog
    onSelect={selectCatalogTemplate}
    onImportJson={() => {
      catalogOpen = false;
      importOpen = true;
    }}
    onClose={() => {
      catalogOpen = false;
    }}
  />
{/if}

{#if importOpen && canCreate}
  <MCPJsonImportDialog
    projects={projects.data ?? []}
    onClose={() => {
      importOpen = false;
    }}
  />
{/if}

{#if editorOpen && canCreate}
  <FormDialog
    title="New MCP server"
    placement="side"
    size="wide"
    busy={false}
    dirty={editor?.isDirty() ?? false}
    onClose={() => {
      editorOpen = false;
      editorInitialDraft = undefined;
    }}
  >
    {#key `new:${editorVersion}`}
      <MCPServerEditor
        bind:this={editor}
        current={null}
        initialDraft={editorInitialDraft}
        reload={() => {
          editorVersion += 1;
        }}
        projects={projects.data ?? []}
        onsaved={saved}
      />
    {/key}
  </FormDialog>
{/if}

<MCPExecutables />
