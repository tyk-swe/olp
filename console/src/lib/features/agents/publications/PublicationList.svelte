<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import type { PublicationKind, PublicationSummary } from '#lib/domain/publications/api.js';

  let {
    kind,
    busy,
    busyKey = '',
    canCreate,
    list,
    projects,
    emptyTitle,
    onCreate,
    onOpen
  }: {
    kind: PublicationKind;
    busy: boolean;
    busyKey?: string;
    canCreate: boolean;
    list: {
      isPending: boolean;
      isFetching: boolean;
      isError: boolean;
      error: unknown;
      data: PublicationSummary[] | undefined;
      refetch: () => Promise<unknown>;
    };
    projects: readonly { id: string; name: string }[];
    emptyTitle: string;
    onCreate: (trigger: HTMLButtonElement) => void;
    onOpen: (trigger: HTMLButtonElement, id: string) => void;
  } = $props();
  const emptyText: Record<PublicationKind, string> = {
    toolsets: 'Create a toolset draft to curate MCP server tools for agent workloads.',
    prompts: 'Create a prompt draft to version and publish reusable prompt templates.',
    agents: 'Create an agent publication to expose a trusted A2A endpoint.'
  };
</script>

{#snippet emptyAction()}
  {#if canCreate}
    <Button
      variant="primary"
      disabled={busy}
      busy={busyKey === 'create'}
      onclick={(event) => onCreate(event.currentTarget)}
    >
      New {kind.slice(0, -1)}
    </Button>
  {/if}
{/snippet}

<section class="section" aria-label="Publications">
  <div class="page-actions">
    <Button
      variant="primary"
      disabled={busy || !canCreate}
      busy={busyKey === 'create'}
      onclick={(event) => onCreate(event.currentTarget)}
    >
      New {kind.slice(0, -1)}
    </Button>
  </div>
  <QueryTable
    query={list}
    rows={list.data}
    key={(item) => item.id}
    label="Publications"
    loading="Loading publications…"
    keepOnRefreshError
    {emptyTitle}
    emptyText={emptyText[kind]}
    {emptyAction}
    columns={['Name', 'Project', 'Published revision', 'Inspect']}
  >
    {#snippet row(item)}
      <td>{item.name}</td>
      <td>{projects.find((project) => project.id === item.project_id)?.name ?? item.project_id}</td>
      <td>
        {#if item.revision_id}<code>{item.revision_id}</code>{:else}Draft only{/if}
      </td>
      <td>
        <Button
          small
          disabled={busy}
          busy={busyKey === `open:${item.id}`}
          srContext={item.name}
          onclick={(event) => onOpen(event.currentTarget, item.id)}
        >
          Open
        </Button>
      </td>
    {/snippet}
  </QueryTable>
</section>
