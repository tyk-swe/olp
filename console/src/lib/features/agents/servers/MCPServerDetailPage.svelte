<script lang="ts">
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { listPublications, publicationKeys } from '#lib/domain/publications/api.js';
  import MCPConnectPanel, { type MCPToolsetOption } from '#lib/features/agents/MCPConnectPanel.svelte';
  import { getRevision } from '#lib/features/agents/publications/publicationApi.js';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import MCPCatalogReview from './MCPCatalogReview.svelte';
  import MCPServerEditor from './MCPServerEditor.svelte';
  import MCPToolTester from './MCPToolTester.svelte';
  import { getServer, retireServer, type MCPServer } from './serverApi.js';
  import { transportLabels } from './serverDraft.js';

  let { serverId }: { serverId: string } = $props();

  const access = useRole();
  const client = useQueryClient();
  const detail = createQuery(() => ({
    queryKey: agentKeys.server(serverId),
    queryFn: ({ signal }) => getServer(serverId, signal),
    enabled: Boolean(serverId)
  }));
  const projects = createQuery(projectQueries.memberships);

  const retirement = useMutation();
  let editor = $state<ReturnType<typeof MCPServerEditor>>();
  let catalog = $state<ReturnType<typeof MCPCatalogReview>>();
  let tester = $state<ReturnType<typeof MCPToolTester>>();
  const pendingChanges = $derived(editor?.isDirty() || editor?.isBusy() || catalog?.isBusy() || tester?.isBusy());
  let editorVersion = $state(0);

  const current = $derived(detail.data?.id === serverId ? detail.data : null);
  const canEdit = $derived(access.allows('PUT /api/v1/mcp-servers/{server_id}'));
  const canTest = $derived(access.allows('POST /api/v1/mcp-servers/{server_id}/tool-tests'));
  const canPreviewCatalog = $derived(access.allows('POST /api/v1/mcp-servers/{server_id}/catalog-preview'));
  const canRetire = $derived(access.allows('DELETE /api/v1/mcp-servers/{server_id}'));
  const canReadToolsets = $derived(access.allows('GET /api/v1/toolsets'));
  const canViewApiKeys = $derived(access.allows('GET /api/v1/api-keys'));

  const showCatalogTab = $derived(
    Boolean(current && !current.retired_at && current.transport !== 'stdio' && canPreviewCatalog)
  );
  const showConnectTab = $derived(Boolean(current && !current.retired_at));

  const ALL_TABS = [
    { key: 'configuration', label: 'Configuration' },
    { key: 'tools', label: 'Certified tools' },
    { key: 'catalog', label: 'Live catalog' },
    { key: 'connect', label: 'Connect' }
  ] as const;
  type ServerTabKey = (typeof ALL_TABS)[number]['key'];

  const visibleTabs = $derived(
    ALL_TABS.filter((item) => {
      if (item.key === 'catalog') return showCatalogTab;
      if (item.key === 'connect') return showConnectTab;
      return true;
    })
  );
  const requestedTab = $derived(page.url.searchParams.get('tab'));
  const activeTab = $derived.by((): ServerTabKey => {
    if (!requestedTab) return 'configuration';
    return visibleTabs.find((item) => item.key === requestedTab)?.key ?? 'configuration';
  });
  const serverToolsetsQuery = createQuery(() => ({
    queryKey: [...publicationKeys.list('toolsets'), 'server-connect', current?.id ?? ''] as const,
    enabled: Boolean(current && activeTab === 'connect' && canReadToolsets),
    queryFn: async ({ signal }): Promise<MCPToolsetOption[]> => {
      if (!current) return [];
      const toolsets = await listPublications('toolsets', signal);
      const published = toolsets.filter(
        (item) => !item.retired && Boolean(item.revision_id) && item.project_id === current.project_id
      );
      const matches = await Promise.all(
        published.map(async (item) => {
          const revision = await getRevision('toolsets', item.id, item.revision_id!, signal);
          const includesServer =
            revision.definition.toolset?.tools?.some((tool) => tool.server_id === current.id) ?? false;
          return includesServer ? { id: item.id, name: item.name } : null;
        })
      );
      return matches.filter((match) => match !== null);
    }
  }));
  const tabs = $derived(
    visibleTabs.map((item) => ({
      key: item.key,
      label: item.label,
      href:
        item.key === 'configuration'
          ? resolve(`mcp-servers/${serverId}`)
          : `${resolve(`mcp-servers/${serverId}`)}?tab=${item.key}`
    }))
  );
  const activeTabHref = $derived(tabs.find((item) => item.key === activeTab)?.href);

  const projectName = $derived.by(() => {
    if (!current) return '';
    return projects.data?.find((item) => item.id === current.project_id)?.name ?? current.project_id;
  });

  async function saved(server: MCPServer) {
    client.setQueryData(agentKeys.server(server.id), server);
    notify('Server certified and available to toolsets');
    await client.invalidateQueries({ queryKey: agentKeys.servers() });
  }
</script>

<PageTitle title={current?.name ?? 'MCP server'} />

<PageHeader
  back={{ href: resolve('mcp-servers'), label: 'All MCP servers' }}
  title={current?.name ?? 'MCP server'}
  description={current ? `${transportLabels[current.transport]} · Revision ${current.revision}` : undefined}
>
  {#snippet meta()}
    {#if current}
      {#if current.retired_at}
        <StatusBadge label="Retired" />
      {:else if current.enabled}
        <StatusBadge tone="success" label="Enabled" />
      {:else}
        <StatusBadge label="Disabled" />
      {/if}
    {/if}
  {/snippet}
  {#snippet actions()}
    {#if current && !current.retired_at && canRetire}
      <ConfirmAction
        danger
        action={retirement}
        disabled={pendingChanges}
        label="Retire server"
        description={`Retire ${current.name} and stop new use of this server.`}
        identity={`${current.id}:${current.etag}`}
        run={(requestId) => retireServer(current, requestId)}
        done={async () => {
          await Promise.all([
            client.invalidateQueries({ queryKey: agentKeys.servers() }),
            client.invalidateQueries({ queryKey: agentKeys.server(serverId) })
          ]);
        }}
      />
    {/if}
  {/snippet}
</PageHeader>

{#if current}
  <Tabs label="Server sections" {tabs} active={activeTabHref} />
{/if}

<QueryError query={projects} />

<div inert={retirement.busy}>
  <QueryView query={detail} loading="Loading server…" errorTitle="Server didn’t load" keepOnRefreshError>
    {#if current}
      {#if activeTab === 'configuration'}
        {#if !current.retired_at && canEdit}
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
        {:else}
          <section class="stack-card readonly-details">
            {#if current.retired_at}
              <Callout tone="info" title="Server retired">This MCP server is retired and cannot be modified.</Callout>
            {:else}
              <Callout tone="info" title="Read-only access">
                Configuration permission is required to edit this MCP server.
              </Callout>
            {/if}
            <h3>Configuration</h3>
            <dl class="detail-list">
              <div>
                <dt>Name</dt>
                <dd>{current.name}</dd>
              </div>
              <div>
                <dt>Project</dt>
                <dd>{projectName}</dd>
              </div>
              <div>
                <dt>Transport</dt>
                <dd>{transportLabels[current.transport]}</dd>
              </div>
              {#if current.transport === 'stdio'}
                <div>
                  <dt>Approved executable</dt>
                  <dd><code>{current.stdio?.executable ?? '—'}</code></dd>
                </div>
                <div>
                  <dt>Executable SHA256</dt>
                  <dd><code>{current.stdio?.digest ?? '—'}</code></dd>
                </div>
              {:else}
                <div>
                  <dt>Endpoint</dt>
                  <dd><code>{current.endpoint ?? '—'}</code></dd>
                </div>
                <div>
                  <dt>Bearer credential</dt>
                  <dd>{current.has_credential ? 'Stored' : 'Not configured'}</dd>
                </div>
              {/if}
              <div>
                <dt>State</dt>
                <dd>{current.retired_at ? 'Retired' : current.enabled ? 'Enabled' : 'Disabled'}</dd>
              </div>
              <div>
                <dt>Certified revision</dt>
                <dd>{current.revision}</dd>
              </div>
              <div>
                <dt>Limits</dt>
                <dd>{current.calls_per_minute} calls/min · {current.max_concurrency} concurrent</dd>
              </div>
            </dl>
          </section>
        {/if}
      {:else if activeTab === 'tools'}
        {#key `${current.id}:${current.revision_id}`}
          <MCPToolTester bind:this={tester} {current} {canTest} />
        {/key}
      {:else if activeTab === 'catalog' && showCatalogTab}
        {#key current.id}
          <MCPCatalogReview bind:this={catalog} {current} onsaved={saved} />
        {/key}
      {:else if activeTab === 'connect' && showConnectTab}
        {#key current.id}
          <section class="stack-card connect-panel">
            {#if !current.enabled}
              <Callout tone="info" title="Server disabled">Enable this MCP server before connecting clients.</Callout>
            {/if}
            {#if canReadToolsets && serverToolsetsQuery.isPending}
              <Skeleton label="Finding toolsets for this server…" rows={3} />
            {:else if serverToolsetsQuery.isError}
              <QueryError query={serverToolsetsQuery} title="Could not load toolsets for this server" />
            {:else}
              <MCPConnectPanel
                headingLevel="h2"
                serverName={current.name}
                toolsets={serverToolsetsQuery.data ?? []}
                showApiKeysLink={canViewApiKeys}
              />
            {/if}
          </section>
        {/key}
      {/if}
    {/if}
  </QueryView>
</div>

<style>
  .readonly-details,
  .connect-panel {
    display: grid;
    gap: var(--space);
  }

  .readonly-details h3 {
    margin: 0;
  }

  .detail-list {
    margin: 0;
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(16rem, 1fr));
    gap: var(--space);
  }

  .detail-list > div {
    display: grid;
    gap: 0.25rem;
    min-width: 0;
  }

  .detail-list dt {
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }

  .detail-list dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
</style>
