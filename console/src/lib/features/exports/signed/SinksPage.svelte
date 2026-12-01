<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { formatDate, formatInteger } from '#lib/format.js';
  import SinkEditor from './SinkEditor.svelte';
  import { listSinks, retireSink, type Sink } from './api';
  import { sinkKeys } from './sinkKeys';

  const access = useRole();
  const client = useQueryClient();
  const sinks = createQuery(() => ({
    queryKey: sinkKeys.all,
    queryFn: ({ signal }) => listSinks(signal)
  }));
  const projects = createQuery(projectQueries.memberships);
  let selected = $state('');
  let editorVersion = $state(0);
  let editorOpen = $state(false);
  let editor = $state<ReturnType<typeof SinkEditor>>();
  const current = $derived(
    sinks.data?.find((value) => value.id === selected) ?? null
  );

  function select(id: string) {
    if (!confirmDiscardChanges(editor?.isDirty() ?? false)) return;
    selected = id;
    editorVersion += 1;
    editorOpen = true;
  }
  async function saved(value: Sink) {
    client.setQueryData<Sink[]>(sinkKeys.all, (items = []) =>
      items.some((item) => item.id === value.id)
        ? items.map((item) => (item.id === value.id ? value : item))
        : [...items, value]
    );
    editorOpen = false;
    selected = '';
    notify(`Saved ${value.name}`);
    await refresh();
  }
  async function refresh() {
    await sinks.refetch();
  }
</script>

<PageTitle title="Signed fact exports" />
<div class="toolbar">
  <p class="section-help">
    Sends signed usage and audit records to an HTTPS endpoint so another system
    can verify them.
  </p>
  <div class="page-actions">
    <button
      class="button button-secondary"
      type="button"
      aria-busy={sinks.isFetching}
      disabled={sinks.isFetching}
      onclick={refresh}
    >
      Refresh delivery counts
    </button>
    {#if access.allows('POST /api/v1/sinks')}
      <button
        class="button button-primary"
        type="button"
        onclick={() => select('')}
      >
        New export
      </button>
    {/if}
  </div>
</div>
<QueryView
  query={sinks}
  loading="Loading exports…"
  updating={sinks.isFetching}
  emptyWhen={!sinks.data?.length}
>
  {#snippet empty()}
    <EmptyState title="No signed exports yet">
      Create one to deliver signed records to your own endpoint.
    </EmptyState>
  {/snippet}
  <ScrollTable label="Signed fact exports" busy={sinks.isFetching}>
    <table class="data-table">
      <caption class="sr-only">Signed fact exports and delivery counts</caption>
      <thead>
        <tr>
          <th scope="col">Export</th>
          <th scope="col">State</th>
          <th scope="col" class="num">Delivered</th>
          <th scope="col" class="num">Failed</th>
          <th scope="col" class="num">Expired</th>
          <th scope="col">Last delivery</th>
          <th scope="col">Actions</th>
        </tr>
      </thead>
      <tbody>
        {#each sinks.data ?? [] as value (value.id)}
          <tr>
            <td>
              <strong>{value.name}</strong><br /><code>
                {value.destination}
              </code>
            </td>
            <td>
              {#if value.retired_at}
                <span class="badge">Retired</span>
              {:else if value.enabled}
                <span class="badge success">Enabled</span>
              {:else}
                <span class="badge">Disabled</span>
              {/if}
            </td>
            <td class="num">{formatInteger(value.delivery.delivered)}</td>
            <td class="num">{formatInteger(value.delivery.failed)}</td>
            <td class="num">{formatInteger(value.delivery.expired)}</td>
            <td>
              {value.delivery.last_delivered_at
                ? formatDate(value.delivery.last_delivered_at)
                : 'None'}
            </td>
            <td>
              <div class="page-actions">
                {#if !value.retired_at && access.allows('PUT /api/v1/sinks/{sink_id}')}
                  <button
                    class="button button-secondary button-sm"
                    type="button"
                    onclick={() => select(value.id)}
                  >
                    Edit
                  </button>
                {/if}
                {#if !value.retired_at && access.allows('DELETE /api/v1/sinks/{sink_id}')}
                  <ConfirmAction
                    small
                    danger
                    label="Retire export"
                    description={`Disable ${value.name}, cancel pending deliveries and remove its credential. Delivery history is retained.`}
                    identity={`${value.id}:${value.etag}`}
                    run={(requestId) => retireSink(value, requestId)}
                    done={refresh}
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

{#if editorOpen && (!selected || current) && !current?.retired_at && access.allows(current ? 'PUT /api/v1/sinks/{sink_id}' : 'POST /api/v1/sinks')}
  <Dialog
    title={current ? `Edit ${current.name}` : 'New signed export'}
    placement="side"
    size="wide"
    canClose={() => confirmDiscardChanges(editor?.isDirty() ?? false)}
    onClose={() => {
      editorOpen = false;
      selected = '';
    }}
  >
    {#snippet children(close)}
      {#key `${current?.id ?? 'new'}:${editorVersion}`}
        <SinkEditor
          bind:this={editor}
          {current}
          cancel={close}
          reload={() => {
            editorVersion += 1;
          }}
          projects={projects.data ?? []}
          {saved}
        />
      {/key}
    {/snippet}
  </Dialog>
{/if}
