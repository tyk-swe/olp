<script lang="ts">
  import type { Project } from '#lib/domain/projects/api.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import type {
    PublicationKind,
    PublicationSummary
  } from '#lib/domain/publications/api.js';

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
    projects: Project[];
    emptyCopy: { title: string; body: string };
    onCreate: () => void;
    onOpen: (id: string) => void;
  } = $props();
</script>

<section class="section" aria-label="Publications">
  <div class="page-actions">
    <button
      class="button button-primary"
      type="button"
      disabled={busy || !canCreate}
      onclick={onCreate}
    >
      New {kind.slice(0, -1)}
    </button>
  </div>
  <QueryView
    query={list}
    loading="Loading publications…"
    updating={list.isFetching}
    keepOnRefreshError
    emptyWhen={!list.data?.length}
  >
    {#snippet empty()}
      <EmptyState title={emptyCopy.title}>{emptyCopy.body}</EmptyState>
    {/snippet}
    <ScrollTable label="Publications" busy={list.isFetching}>
      <table class="data-table">
        <thead>
          <tr>
            <th scope="col">Name</th><th scope="col">Project</th><th
              scope="col"
            >
              Published revision
            </th><th scope="col">Inspect</th>
          </tr>
        </thead>
        <tbody>
          {#each list.data ?? [] as item (item.id)}
            <tr>
              <td>{item.name}</td>
              <td>
                {projects.find((project) => project.id === item.project_id)
                  ?.name ?? item.project_id}
              </td>
              <td>
                {#if item.revision_id}<code>
                    {item.revision_id}
                  </code>{:else}Draft only{/if}
              </td>
              <td>
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  disabled={busy}
                  onclick={() => onOpen(item.id)}
                >
                  Open
                </button>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
  </QueryView>
</section>
