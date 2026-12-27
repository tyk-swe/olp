<script lang="ts">
  import FormDialog from '#lib/components/FormDialog.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { SECTION_COPY, SECTIONS } from '#lib/copy/glossary.js';
  import { formatDate, formatInteger } from '#lib/format.js';
  import SinkTestAction from '../SinkTestAction.svelte';
  import SinkEditor from './SinkEditor.svelte';
  import { listSinks, retireSink, testSink, type Sink } from './api';
  import type { SinkField } from './sinkDraft';
  import { sinkKeys } from './api';

  const access = useRole();
  const client = useQueryClient();
  const sinks = createQuery(() => ({ queryKey: sinkKeys.all, queryFn: ({ signal }) => listSinks(signal) }));
  const projects = createQuery(projectQueries.memberships);
  const saveAction = useMutation<SinkField>(() => client.invalidateQueries({ queryKey: sinkKeys.all }));
  const saveError = $derived(saveAction.error || Object.values(saveAction.fieldErrors).join(' '));
  let selected = $state('');
  let editorVersion = $state(0);
  let editorOpen = $state(false);
  let editor = $state<ReturnType<typeof SinkEditor>>();
  const current = $derived(sinks.data?.find((value) => value.id === selected) ?? null);

  async function select(id: string) {
    if (editor?.isDirty() && !(await confirmDiscardChanges(true))) return;
    saveAction.reset();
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

<div class="toolbar">
  <div class="page-actions">
    <Button busy={sinks.isFetching} onclick={refresh}>Refresh delivery counts</Button>
    {#if access.allows('POST /api/v1/sinks')}
      <Button variant="primary" disabled={saveAction.busy} busy={false} onclick={() => select('')}>
        {SECTION_COPY.signedUsageRecords.createButton}
      </Button>
    {/if}
  </div>
</div>
{#if saveError && !editorOpen}<Callout tone="danger">{saveError}</Callout>{/if}
{#snippet emptyAction()}
  {#if access.allows('POST /api/v1/sinks')}
    <Button variant="primary" disabled={saveAction.busy} busy={false} onclick={() => select('')}>
      {SECTION_COPY.signedUsageRecords.createButton}
    </Button>
  {/if}
{/snippet}
<QueryTable
  query={sinks}
  rows={sinks.data}
  key={(value) => value.id}
  label={SECTIONS.signedUsageRecords}
  loading={SECTION_COPY.signedUsageRecords.loading}
  caption={SECTION_COPY.signedUsageRecords.caption}
  emptyTitle={SECTION_COPY.signedUsageRecords.emptyTitle}
  emptyText={SECTION_COPY.signedUsageRecords.emptyText}
  {emptyAction}
  columns={[
    'Export',
    'State',
    { label: 'Delivered', num: true },
    { label: 'Failed', num: true },
    { label: 'Expired', num: true },
    'Last delivery',
    'Actions'
  ]}
>
  {#snippet row(value)}
    <td>
      <strong>{value.name}</strong><br /><code>{value.destination}</code>
    </td>
    <td>
      {#if value.retired_at}<StatusBadge label="Retired" />
      {:else if value.enabled}<StatusBadge tone="success" label="Enabled" />
      {:else}<StatusBadge label="Disabled" />{/if}
    </td>
    <td class="num">{formatInteger(value.delivery.delivered)}</td>
    <td class="num">{formatInteger(value.delivery.failed)}</td>
    <td class="num">{formatInteger(value.delivery.expired)}</td>
    <td>{value.delivery.last_delivered_at ? formatDate(value.delivery.last_delivered_at) : 'None'}</td>
    <td>
      <div class="page-actions">
        {#if !value.retired_at && access.allows('POST /api/v1/sinks/{sink_id}/test')}
          <SinkTestAction
            sinkName={value.name}
            disabled={saveAction.busy}
            runTest={(signal) => testSink(value.id, signal)}
          />
        {/if}
        {#if !value.retired_at && access.allows('PUT /api/v1/sinks/{sink_id}')}
          <Button small disabled={saveAction.busy} busy={false} srContext={value.name} onclick={() => select(value.id)}>
            Edit
          </Button>
        {/if}
        {#if !value.retired_at && access.allows('DELETE /api/v1/sinks/{sink_id}')}
          <ConfirmAction
            small
            danger
            disabled={saveAction.busy}
            label="Retire export"
            description={`Disable ${value.name}, cancel pending deliveries and remove its credential. Delivery history is retained.`}
            identity={`${value.id}:${value.etag}`}
            run={(requestId) => retireSink(value, requestId)}
            done={refresh}
          />
        {/if}
      </div>
    </td>
  {/snippet}
</QueryTable>

{#if editorOpen && (!selected || current) && !current?.retired_at && access.allows(current ? 'PUT /api/v1/sinks/{sink_id}' : 'POST /api/v1/sinks')}
  <FormDialog
    title={current ? `Edit ${current.name}` : SECTION_COPY.signedUsageRecords.createDialogTitle}
    placement="side"
    size="wide"
    busy={saveAction.busy}
    dirty={editor?.isDirty() ?? false}
    onClose={() => {
      if (!saveAction.busy) saveAction.reset();
      editorOpen = false;
      selected = '';
    }}
  >
    {#snippet children(close)}
      {#key `${current?.id ?? 'new'}:${editorVersion}`}
        <SinkEditor
          bind:this={editor}
          action={saveAction}
          {current}
          cancel={close}
          reload={() => {
            saveAction.reset();
            editorVersion += 1;
          }}
          projects={projects.data ?? []}
          {saved}
        />
      {/key}
    {/snippet}
  </FormDialog>
{/if}
