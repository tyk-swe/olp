<script lang="ts">
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { formatUTCDate, stateTitle } from '#lib/format.js';
  import type { CapturePolicy } from '#lib/features/exports/api.js';

  let {
    canCreate,
    onCreate,
    list,
    canMutate,
    busy,
    onEdit,
    onToggle,
    onRemove,
    sinkOptionLabel
  }: {
    canCreate: boolean;
    onCreate: () => void;
    list: {
      data?: CapturePolicy[];
      error: unknown;
      isError: boolean;
      isFetching: boolean;
      isPending: boolean;
      refetch: () => Promise<unknown>;
    };
    canMutate: (projectId: string | null) => boolean;
    busy: boolean;
    onEdit: (policy: CapturePolicy) => void;
    onToggle: (policy: CapturePolicy) => void;
    onRemove: (policy: CapturePolicy) => void;
    sinkOptionLabel: (id: string) => string;
  } = $props();
</script>

{#if canCreate}<div class="toolbar">
    <p class="section-help">
      Choose which prompts and responses are kept, for which projects, and where
      they go.
    </p>
    <div class="page-actions">
      <button class="button button-primary" type="button" onclick={onCreate}>
        New policy
      </button>
    </div>
  </div>{/if}

<QueryView
  query={list}
  loading="Loading capture policies…"
  updating={list.isFetching}
  errorTitle="Capture policies are unavailable."
  emptyWhen={!list.data?.length}
>
  {#snippet empty()}
    <EmptyState title="No capture policies yet">
      Prompts and responses are not stored unless a policy turns capture on.
    </EmptyState>
  {/snippet}
  <ScrollTable label="Capture policies" busy={list.isFetching}>
    <table class="data-table">
      <thead>
        <tr>
          <th scope="col">Scope</th><th scope="col">Sink</th><th scope="col">
            Ratio
          </th><th scope="col">Includes</th><th scope="col">Redactors</th><th
            scope="col"
          >
            Enabled
          </th><th scope="col">Expires</th><th scope="col">
            <span class="sr-only">Actions</span>
          </th>
        </tr>
      </thead>
      <tbody>
        {#each list.data ?? [] as policy (policy.id)}
          <tr>
            <td>
              {policy.project_id ? 'Project' : 'Installation'}{policy.route_slug
                ? ` · ${policy.route_slug}`
                : ''}
            </td><td>{sinkOptionLabel(policy.sink)}</td><td>
              <span class="mono">{policy.sample_ratio}</span>
            </td><td>{stateTitle(policy.include.join(', '))}</td><td>
              {#if policy.redact.length}
                <ol>
                  {#each policy.redactor_revisions ?? [] as pin (pin.revision_id)}<li>
                      {pin.name} · revision {pin.revision}
                      <span class="mono">{pin.revision_id}</span>
                    </li>{/each}
                </ol>
              {:else}Unredacted{/if}
            </td><td>{policy.enabled ? 'Yes' : 'No'}</td><td>
              {#if policy.expires_at}
                <time datetime={policy.expires_at}>
                  {formatUTCDate(policy.expires_at)}
                </time>
              {:else}Never{/if}
            </td><td>
              {#if canMutate(policy.project_id)}
                <div class="page-actions">
                  <button
                    class="button button-quiet button-sm"
                    type="button"
                    disabled={busy}
                    onclick={() => onEdit(policy)}
                  >
                    Edit
                  </button>
                  <button
                    class="button button-quiet button-sm"
                    type="button"
                    disabled={busy}
                    onclick={() => onToggle(policy)}
                  >
                    {policy.enabled ? 'Disable' : 'Enable'}
                  </button>
                  <button
                    class="button button-quiet button-sm"
                    type="button"
                    disabled={busy}
                    onclick={() => onRemove(policy)}
                  >
                    Delete
                  </button>
                </div>
              {/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</QueryView>

<style>
  ol {
    padding-left: 1.25rem;
    list-style: decimal;
  }
</style>
