<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import MCPServerEditor from './MCPServerEditor.svelte';
  import MCPCatalogReview from './MCPCatalogReview.svelte';
  import MCPExecutables from './MCPExecutables.svelte';
  import {
    listServers,
    getServer,
    retireServer,
    type MCPServer
  } from './serverApi';
  import { agentKeys } from './agentKeys';
  import { transportLabels } from './serverDraft';

  const access = useRole();
  const client = useQueryClient();
  const servers = createQuery(() => ({
    queryKey: agentKeys.servers(),
    queryFn: ({ signal }) => listServers(signal)
  }));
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
  const canEdit = $derived(
    access.allows('PUT /api/v1/mcp-servers/{server_id}')
  );

  function select(id: string) {
    if (!confirmDiscardChanges(editor?.isDirty() ?? false)) return;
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
<PageHeader
  title="MCP servers"
  description="Register and certify MCP servers, then add their tools to toolsets."
>
  {#snippet actions()}
    {#if access.allows('POST /api/v1/mcp-servers')}
      <button
        class="button button-primary"
        type="button"
        disabled={!projects.data}
        onclick={() => select('')}
      >
        New server
      </button>
    {/if}
  {/snippet}
</PageHeader>
{#if projects.error}
  <Callout tone="danger">{errorMessage(projects.error)}</Callout>
{/if}

<QueryView
  query={servers}
  loading="Loading servers…"
  failure={errorMessage(servers.error)}
  emptyWhen={!servers.data?.length}
>
  {#snippet empty()}
    <EmptyState title="No MCP servers yet">
      Register a server to make its tools available to agents.
    </EmptyState>
  {/snippet}
  <ScrollTable label="MCP servers">
    <table class="data-table">
      <caption class="sr-only">Registered MCP servers</caption>
      <thead>
        <tr>
          <th scope="col">Server</th>
          <th scope="col">Transport</th>
          <th scope="col">State</th>
          <th scope="col">Certified revision</th>
          <th scope="col">Actions</th>
        </tr>
      </thead>
      <tbody>
        {#each servers.data ?? [] as server (server.id)}
          <tr>
            <td><strong>{server.name}</strong></td>
            <td>{transportLabels[server.transport]}</td>
            <td>
              {#if server.retired_at}
                <span class="badge">Retired</span>
              {:else if server.enabled}
                <span class="badge success">Enabled</span>
              {:else}
                <span class="badge">Disabled</span>
              {/if}
            </td>
            <td>{server.revision}</td>
            <td>
              <div class="page-actions">
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  onclick={() => select(server.id)}
                >
                  {canEdit ? 'Edit' : 'View'}
                </button>
                {#if !server.retired_at && access.allows('DELETE /api/v1/mcp-servers/{server_id}')}
                  <ConfirmAction
                    small
                    danger
                    label="Retire server"
                    description={`Retire ${server.name} and stop new use of this server.`}
                    identity={`${server.id}:${server.etag}`}
                    run={(requestId) => retireServer(server, requestId)}
                    done={async () => {
                      await client.invalidateQueries({
                        queryKey: agentKeys.servers()
                      });
                    }}
                  />
                {/if}
              </div>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</QueryView>

{#if editorOpen && (!selected || current)}
  <Dialog
    title={current ? current.name : 'New MCP server'}
    placement="side"
    size="wide"
    canClose={() => confirmDiscardChanges(editor?.isDirty() ?? false)}
    onClose={() => {
      editorOpen = false;
      selected = '';
    }}
  >
    {#if current}
      <details class="stack-card">
        <summary>Certified tool catalog</summary>
        <pre class="code-block">{JSON.stringify(current.catalog, null, 2)}</pre>
      </details>
    {/if}
    {#if current && !current.retired_at && current.transport !== 'stdio' && access.allows('POST /api/v1/mcp-servers/{server_id}/catalog-preview')}
      {#key current.id}
        <MCPCatalogReview
          {current}
          canApprove={() => confirmDiscardChanges(editor?.isDirty() ?? false)}
          onsaved={saved}
        />
      {/key}
    {/if}
    {#if !current?.retired_at && access.allows(current ? 'PUT /api/v1/mcp-servers/{server_id}' : 'POST /api/v1/mcp-servers')}
      {#key `${current?.id ?? 'new'}:${editorVersion}`}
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
  </Dialog>
{/if}

<MCPExecutables />
