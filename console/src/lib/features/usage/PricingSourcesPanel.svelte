<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage, isEtagMismatch } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    createPricingSource,
    getReferenceCatalog,
    listPricingSourceSnapshots,
    listPricingSources,
    publishPricingSnapshot,
    refreshPricingSource,
    updatePricingSource,
    type PricingSource,
    type PricingSourceFormat,
    type PricingSourceRefresh,
    type PricingSourceSnapshot
  } from '#lib/features/usage/pricingSources.js';
  import { pricingKeys } from '#lib/features/usage/pricingKeys.js';
  import { formatDate } from '#lib/format.js';
  import {
    sourceAddress,
    sourceFormatLabel
  } from '#lib/features/usage/pricingSourcePresentation.js';

  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import {
    publicationServerFields,
    validatePublication,
    type PublicationField
  } from './publicationDraft';
  import PricingSourceCreateForm from './PricingSourceCreateForm.svelte';
  import PricingSourceEditForm from './PricingSourceEditForm.svelte';
  import PricingSourceSnapshots from './PricingSourceSnapshots.svelte';

  const create = useMutation();
  const publish = useMutation<PublicationField>();
  const editAction = useAction();
  const toggleAction = useAction();
  const refreshAction = useAction();

  const queryClient = useQueryClient();
  const access = useRole();
  const canEdit = $derived(access.allows('POST /api/v1/pricing/sources'));

  const sources = createQuery(() => ({
    queryKey: pricingKeys.sources(),
    queryFn: ({ signal }) => listPricingSources(signal)
  }));
  const referenceCatalog = createQuery(() => ({
    queryKey: pricingKeys.referenceCatalog(),
    queryFn: ({ signal }) => getReferenceCatalog(signal),
    staleTime: Infinity
  }));

  let createName = $state('');
  let createFormat = $state<PricingSourceFormat>('prices');
  let createUrl = $state('');

  let editId = $state('');
  let editName = $state('');
  let editUrl = $state('');
  let editEnabled = $state(true);
  // A price list needs a URL; a catalog source without one reads the
  // catalog bundled with this release.
  const createReady = $derived(
    Boolean(createName.trim()) &&
      (createFormat === 'catalog' || Boolean(createUrl.trim()))
  );

  let refreshed = $state<Record<string, PricingSourceRefresh>>({});
  let snapshots = $state<Record<string, PricingSourceSnapshot[]>>({});
  let publishId = $state('');
  let publishEffectiveAt = $state('');
  let publishOverrides = $state('');
  let panel = $state<HTMLElement>();

  const busy = $derived(
    editAction.key || toggleAction.key || refreshAction.key || publish.key || ''
  );
  const error = $derived(
    create.error ||
      editAction.error ||
      toggleAction.error ||
      refreshAction.error ||
      publish.error
  );
  function clearErrors() {
    create.dismiss();
    editAction.reset();
    toggleAction.reset();
    refreshAction.reset();
    publish.dismiss();
  }

  function startEdit(source: PricingSource) {
    editId = source.id;
    editName = source.name;
    editUrl = source.url ?? '';
    editEnabled = source.enabled;
    clearErrors();
  }

  async function submitCreate(event: SubmitEvent) {
    event.preventDefault();
    if (!canEdit || create.busy || !createReady) return;
    await create.submit(
      {
        name: createName.trim(),
        format: createFormat,
        url: createUrl.trim() || null
      },
      (input, requestId) => createPricingSource(input, requestId),
      async () => {
        createName = createUrl = '';
        createFormat = 'prices';
        notify('Pricing source created.');
        await queryClient.invalidateQueries(
          { queryKey: pricingKeys.sources() },
          { throwOnError: true }
        );
      },
      {
        failure: (cause, stage) =>
          stage === 'accept'
            ? `Pricing source created, but refreshing failed. ${errorMessage(cause)}`
            : errorMessage(cause, 'The pricing source could not be created.')
      }
    );
  }

  function updateError(cause: unknown): string {
    return isEtagMismatch(cause)
      ? 'This pricing source changed meanwhile. Review it as it is now, then try again.'
      : errorMessage(cause, 'The pricing source could not be updated.');
  }

  async function saveEdit(source: PricingSource) {
    if (
      !canEdit ||
      busy ||
      !editName.trim() ||
      (source.format === 'prices' && !editUrl.trim())
    )
      return;
    await editAction.run(
      () =>
        updatePricingSource(source, {
          name: editName.trim(),
          url: editUrl.trim() || null,
          enabled: editEnabled
        }),
      () => {
        editId = '';
        notify('Pricing source updated.');
      },
      {
        key: source.id,
        failure: (cause) => {
          if (isEtagMismatch(cause)) editId = '';
          return updateError(cause);
        }
      }
    );
    // A conflicted edit must be reopened from the refreshed values.
    await queryClient.invalidateQueries({ queryKey: pricingKeys.sources() });
  }

  async function toggle(source: PricingSource) {
    if (!canEdit || busy) return;
    await toggleAction.run(
      () => updatePricingSource(source, { enabled: !source.enabled }),
      undefined,
      { key: source.id, failure: (cause) => updateError(cause) }
    );
    await queryClient.invalidateQueries({ queryKey: pricingKeys.sources() });
  }

  async function refresh(source: PricingSource) {
    if (!canEdit || busy) return;
    await refreshAction.run(
      () => refreshPricingSource(source),
      async (result) => {
        refreshed = { ...refreshed, [source.id]: result };
        snapshots = {
          ...snapshots,
          [source.id]: await listPricingSourceSnapshots(source)
        };
        const summary = `Snapshot ${result.snapshot.sha256.slice(0, 12)}… fetched: ${result.diff.added_count} added, ${result.diff.changed_count} changed, ${result.diff.removed_count} removed against the latest revision.`;
        notify(
          result.skipped.length
            ? `${summary} ${result.skipped.length} catalog prices name a vendor or operation this release does not know and were skipped.`
            : summary
        );
      },
      {
        key: source.id,
        failure: (cause) =>
          errorMessage(cause, 'The pricing source could not be fetched.')
      }
    );
  }

  function startPublish(snapshot: PricingSourceSnapshot) {
    publishId = snapshot.id;
    publishEffectiveAt = '';
    publishOverrides = '';
    clearErrors();
  }

  async function focusProblem() {
    if (panel) await focusFormError(panel);
  }

  async function submitPublish(snapshot: PricingSourceSnapshot) {
    if (!canEdit || busy) return;
    const checked = validatePublication(publishEffectiveAt, publishOverrides);
    if (!publish.check(checked)) return focusProblem();
    const accepted = await publish.submit(
      { snapshot: { id: snapshot.id }, input: checked.value },
      (submission, requestId) =>
        publishPricingSnapshot(
          submission.snapshot,
          submission.input,
          requestId
        ),
      async (revision) => {
        publishId = '';
        notify(
          `Published pricing revision ${revision.revision} from ${snapshot.sha256.slice(0, 12)}….`
        );
        await queryClient.invalidateQueries(
          { queryKey: pricingKeys.root },
          { throwOnError: true }
        );
      },
      {
        key: snapshot.id,
        serverFields: publicationServerFields,
        failure: (cause, stage) =>
          stage === 'accept'
            ? `Pricing revision published, but refreshing failed. ${errorMessage(cause)}`
            : errorMessage(cause, 'The snapshot could not be published.')
      }
    );
    if (!accepted) await focusProblem();
  }
</script>

<section aria-labelledby="pricing-sources-title" bind:this={panel}>
  <h2 class="sr-only" id="pricing-sources-title">Pricing sources</h2>
  <p class="section-help">
    Refreshing a source never publishes on its own, and its prices are advisory,
    so add overrides for negotiated rates when you publish an immutable
    revision. A signed reference catalog is verified against the keys this
    release trusts before any price is read.
  </p>

  {#if !canEdit}<ReadOnlyNote>
      Your role can view pricing sources but not change them.
    </ReadOnlyNote>{/if}
  {#if error}<Callout tone="danger">{error}</Callout>{/if}

  {#if canEdit}
    <PricingSourceCreateForm
      bind:name={createName}
      bind:format={createFormat}
      bind:url={createUrl}
      ready={createReady}
      busy={create.busy}
      catalog={referenceCatalog.data}
      onSubmit={submitCreate}
    />
  {/if}

  <QueryView
    query={sources}
    loading="Loading pricing sources…"
    failure={errorMessage(sources.error)}
    retryLabel="Try again"
    emptyWhen={!(sources.data ?? []).length}
  >
    {#snippet empty()}
      <EmptyState title="No pricing sources">
        You can still add prices by hand under Price changes.
      </EmptyState>
    {/snippet}
    <div class="source-list">
      {#each sources.data ?? [] as source (source.id)}
        {@const fetched = refreshed[source.id]}
        <article class="card source-row">
          {#if editId === source.id}
            <PricingSourceEditForm
              {source}
              bind:name={editName}
              bind:url={editUrl}
              bind:enabled={editEnabled}
              {busy}
              onSave={() => saveEdit(source)}
              onCancel={() => (editId = '')}
            />
          {:else}
            <div class="source-head">
              <div>
                <strong>{source.name}</strong>
                <small>{sourceFormatLabel(source)}</small>
                <small class="mono">{sourceAddress(source)}</small>
                <small>
                  {source.enabled ? 'Enabled' : 'Disabled'} · updated {formatDate(
                    source.updated_at
                  )}
                </small>
              </div>
              {#if canEdit}
                <div class="row-actions">
                  <button
                    class="button button-secondary button-sm"
                    type="button"
                    disabled={Boolean(busy)}
                    onclick={() => refresh(source)}
                  >
                    {busy === source.id ? 'Fetching…' : 'Refresh'}
                  </button><button
                    class="button button-quiet button-sm"
                    type="button"
                    disabled={Boolean(busy)}
                    onclick={() => startEdit(source)}
                  >
                    Edit
                  </button><button
                    class="button button-quiet button-sm"
                    type="button"
                    disabled={Boolean(busy)}
                    onclick={() => toggle(source)}
                  >
                    {source.enabled ? 'Disable' : 'Enable'}
                  </button>
                </div>
              {/if}
            </div>
            <PricingSourceSnapshots
              {fetched}
              snapshots={snapshots[source.id] ?? []}
              {canEdit}
              {busy}
              {publishId}
              bind:publishEffectiveAt
              bind:publishOverrides
              errors={publish.fieldErrors}
              onStartPublish={startPublish}
              onSubmitPublish={submitPublish}
              onCancelPublish={() => (publishId = '')}
            />
          {/if}
        </article>
      {/each}
    </div>
  </QueryView>
</section>

<style>
  .source-list {
    display: grid;
    gap: 0.75rem;
    margin-top: 1.5rem;
  }
  .source-row {
    display: grid;
    gap: 0.75rem;
    padding: var(--pad-card);
  }
  .source-head {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    justify-content: space-between;
    gap: 1rem;
  }
  .source-head > div:first-child {
    display: grid;
    min-width: 0;
    gap: 0.2rem;
    overflow-wrap: anywhere;
  }
  .source-head small {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .row-actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-tight);
  }
</style>
