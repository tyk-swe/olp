<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import type { PublicationKind, PublicationSummary } from '#lib/domain/publications/api.js';

  let {
    kind,
    busy,
    canCreate,
    list,
    projects,
    emptyCopy,
    onCreate,
    onOpen
  }: {
    kind: PublicationKind;
    busy: boolean;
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
    emptyCopy: { title: string; body: string };
    onCreate: () => void;
    onOpen: (id: string) => void;
  } = $props();
</script>

<section class="section" aria-label="Publications">
  <div class="page-actions">
    <Button variant="primary" disabled={busy || !canCreate} onclick={onCreate}>New {kind.slice(0, -1)}</Button>
  </div>
  <QueryTable
    query={list}
    rows={list.data}
    key={(item) => item.id}
    label="Publications"
    loading="Loading publications…"
    keepOnRefreshError
    emptyTitle={emptyCopy.title}
    emptyText={emptyCopy.body}
    columns={['Name', 'Project', 'Published revision', 'Inspect']}
  >
    {#snippet row(item)}
      <td>{item.name}</td>
      <td>{projects.find((project) => project.id === item.project_id)?.name ?? item.project_id}</td>
      <td>
        {#if item.revision_id}<code>{item.revision_id}</code>{:else}Draft only{/if}
      </td>
      <td><Button small disabled={busy} onclick={() => onOpen(item.id)}>Open</Button></td>
    {/snippet}
  </QueryTable>
</section>
