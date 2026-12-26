<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import Switch from '#lib/components/Switch.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage, isEtagMismatch } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    createPricingSource,
    getReferenceCatalog,
    listPricingSources,
    publishPricingSnapshot,
    refreshPricingSource,
    updatePricingSource,
    type PricingSource,
    type PricingSourceFormat,
    type PricingSourceRefresh,
    type PricingSourceSnapshotSummary
  } from './pricingSources.js';
  import { listPricing, pricingKeys } from './pricing.js';
  import {
    activeRevisionBanner,
    formatSyncTiming,
    sourceAddress,
    sourceFormatLabel,
    syncScheduleOptions
  } from './pricingSourcePresentation.js';

  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { confirmDiscardChanges, guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { publicationServerFields, validatePublication, type PublicationField } from './publicationDraft.js';
  import PricingSourceCreateForm from './PricingSourceCreateForm.svelte';
  import PricingSourceEditForm from './PricingSourceEditForm.svelte';
  import PricingSourceSnapshots from './PricingSourceSnapshots.svelte';

  const create = useMutation();
  const publish = useMutation<PublicationField>();
  const editAction = useAction();
  const scheduleAction = useAction();
  const toggleAction = useAction();
  const refreshAction = useAction();

  const queryClient = useQueryClient();
  const access = useRole();
  const canEdit = $derived(access.allows('POST /api/v1/pricing/sources'));
  const canViewRevisions = $derived(access.allows('GET /api/v1/pricing/revisions'));

  const sources = createQuery(() => ({
    queryKey: pricingKeys.sources(),
    queryFn: ({ signal }) => listPricingSources(signal)
  }));
  const referenceCatalog = createQuery(() => ({
    queryKey: pricingKeys.referenceCatalog(),
    queryFn: ({ signal }) => getReferenceCatalog(signal),
    staleTime: Infinity
  }));
  const latestRevisions = createQuery(() => ({
    queryKey: pricingKeys.page(undefined),
    enabled: canViewRevisions,
    queryFn: ({ signal }) => listPricing(undefined, signal)
  }));

  const latestRevision = $derived(latestRevisions.data?.items[0]);

  let createOpen = $state(false);
  let createName = $state('');
  let createFormat = $state<PricingSourceFormat>('catalog');
  let createUrl = $state('');

  let editing = $state.raw<PricingSource | null>(null);
  let editName = $state('');
  let editUrl = $state('');
  let editEnabled = $state(true);

  type ScheduleDraft = { etag: string; interval: string; autoPublish: boolean };
  let scheduleDrafts = $state<Record<string, ScheduleDraft>>({});

  function savedSchedule(source: PricingSource): ScheduleDraft {
    return {
      etag: source.etag,
      interval: source.sync_interval_seconds != null ? String(source.sync_interval_seconds) : '',
      autoPublish: Boolean(source.auto_publish)
    };
  }

  function scheduleFor(source: PricingSource): ScheduleDraft {
    const existing = scheduleDrafts[source.id];
    if (existing && existing.etag === source.etag) return existing;
    return savedSchedule(source);
  }

  function isScheduleDirty(source: PricingSource, draft: ScheduleDraft): boolean {
    const saved = savedSchedule(source);
    return draft.interval !== saved.interval || draft.autoPublish !== saved.autoPublish;
  }

  function setScheduleInterval(source: PricingSource, interval: string) {
    const current = scheduleFor(source);
    scheduleDrafts = { ...scheduleDrafts, [source.id]: { ...current, interval } };
  }

  function toggleAutoPublish(source: PricingSource) {
    const current = scheduleFor(source);
    scheduleDrafts = { ...scheduleDrafts, [source.id]: { ...current, autoPublish: !current.autoPublish } };
  }

  function sourceCard(sourceId: string): HTMLElement | null {
    return (
      Array.from(panel?.querySelectorAll<HTMLElement>('.source-row') ?? []).find(
        (el) => el.dataset.sourceId === sourceId
      ) ?? null
    );
  }

  function syncScheduleSelect(sourceId: string): HTMLSelectElement | null {
    const el = document.getElementById(`sync-schedule-${sourceId}`);
    return el instanceof HTMLSelectElement && panel?.contains(el) ? el : null;
  }

  function resetSchedule(source: PricingSource, origin?: Element | null) {
    const next = { ...scheduleDrafts };
    delete next[source.id];
    scheduleDrafts = next;
    void restoreFocusAfterUnmount(() => syncScheduleSelect(source.id), { origin, preventScroll: true });
  }

  // A price list needs a URL; a catalog source without one reads the
  // catalog bundled with this release.
  const createReady = $derived(Boolean(createName.trim()) && (createFormat === 'catalog' || Boolean(createUrl.trim())));

  let refreshed = $state<Record<string, PricingSourceRefresh>>({});
  let expandedSnapshots = $state<Record<string, boolean>>({});
  let publishId = $state('');
  let publishEffectiveAt = $state('');
  let publishOverrides = $state('');
  let panel = $state<HTMLElement>();

  const createDirty = $derived(createName !== '' || createUrl !== '' || createFormat !== 'catalog');
  const editDirty = $derived(
    editing !== null &&
      (editName !== editing.name || editUrl !== (editing.url ?? '') || editEnabled !== editing.enabled)
  );
  const scheduleDirty = $derived(
    (sources.data ?? []).some((source) => {
      const draft = scheduleDrafts[source.id];
      if (!draft || draft.etag !== source.etag) return false;
      const savedInterval = source.sync_interval_seconds != null ? String(source.sync_interval_seconds) : '';
      return draft.interval !== savedInterval || draft.autoPublish !== Boolean(source.auto_publish);
    })
  );
  const publishDirty = $derived(publishId !== '' && (publishEffectiveAt !== '' || publishOverrides !== ''));
  const dirty = $derived(createDirty || editDirty || scheduleDirty || publishDirty);
  guardUnsavedChanges(() => dirty);

  const busy = $derived(
    editAction.key || scheduleAction.key || toggleAction.key || refreshAction.key || publish.key || ''
  );
  const error = $derived(
    (!createOpen ? create.error : '') ||
      editAction.error ||
      scheduleAction.error ||
      toggleAction.error ||
      refreshAction.error ||
      publish.error
  );
  function clearErrors() {
    create.dismiss();
    editAction.reset();
    scheduleAction.reset();
    toggleAction.reset();
    refreshAction.reset();
    publish.dismiss();
  }

  function openCreateDialog() {
    createName = '';
    createUrl = '';
    createFormat = 'catalog';
    create.dismiss();
    createOpen = true;
  }

  function closeCreateDialog() {
    createOpen = false;
    createName = '';
    createUrl = '';
    createFormat = 'catalog';
    create.dismiss();
  }

  function toggleSnapshots(sourceId: string) {
    expandedSnapshots = { ...expandedSnapshots, [sourceId]: !expandedSnapshots[sourceId] };
  }

  async function startEdit(source: PricingSource, origin?: Element | null) {
    if (editing && editing.id !== source.id && !(await confirmDiscardChanges(editDirty))) return;
    editing = source;
    editName = source.name;
    editUrl = source.url ?? '';
    editEnabled = source.enabled;
    clearErrors();
    void restoreFocusAfterUnmount(
      () => sourceCard(source.id)?.querySelector<HTMLInputElement>('input[data-edit-name]'),
      { origin, preventScroll: true }
    );
  }

  function cancelEdit(sourceId: string, origin?: Element | null) {
    editing = null;
    void restoreFocusAfterUnmount(() => sourceCard(sourceId)?.querySelector<HTMLButtonElement>('[data-edit-source]'), {
      origin,
      preventScroll: true
    });
  }

  async function submitCreate(event: SubmitEvent) {
    event.preventDefault();
    if (!canEdit || create.busy || !createReady) return;
    await create.submit(
      { name: createName.trim(), format: createFormat, url: createUrl.trim() || null },
      (input, requestId) => createPricingSource(input, requestId),
      async () => {
        createName = createUrl = '';
        createFormat = 'catalog';
        createOpen = false;
        notify('Pricing source created.');
        await queryClient.invalidateQueries({ queryKey: pricingKeys.sources() }, { throwOnError: true });
      },
      {
        acceptPrefix: 'Pricing source created, but refreshing failed.',
        fallback: 'The pricing source could not be created.'
      }
    );
  }

  function updateError(cause: unknown): string {
    return isEtagMismatch(cause)
      ? 'This pricing source changed meanwhile. Review it as it is now, then try again.'
      : errorMessage(cause, 'The pricing source could not be updated.');
  }

  async function saveEdit() {
    const source = editing;
    if (!source || !canEdit || busy || !editName.trim() || (source.format === 'prices' && !editUrl.trim())) return;
    const origin = sourceCard(source.id);
    let closed = false;
    await editAction.run(
      () => updatePricingSource(source, { name: editName.trim(), url: editUrl.trim() || null, enabled: editEnabled }),
      () => {
        editing = null;
        closed = true;
        notify('Pricing source updated.');
      },
      {
        key: source.id,
        failure: (cause) => {
          if (isEtagMismatch(cause)) {
            editing = null;
            closed = true;
          }
          return updateError(cause);
        }
      }
    );
    if (closed) {
      void restoreFocusAfterUnmount(
        () => sourceCard(source.id)?.querySelector<HTMLButtonElement>('[data-edit-source]'),
        { origin, preventScroll: true }
      );
    }
    // A conflicted edit must be reopened from the refreshed values.
    await queryClient.invalidateQueries({ queryKey: pricingKeys.sources() });
  }

  async function saveSchedule(source: PricingSource, origin?: Element | null) {
    if (!canEdit || busy) return;
    const draft = scheduleFor(source);
    const intervalSeconds = draft.interval === '' ? null : Number(draft.interval);
    let saved = false;
    await scheduleAction.run(
      () => updatePricingSource(source, { sync_interval_seconds: intervalSeconds, auto_publish: draft.autoPublish }),
      () => {
        const next = { ...scheduleDrafts };
        delete next[source.id];
        scheduleDrafts = next;
        saved = true;
        notify('Sync schedule saved.');
      },
      { key: source.id, failure: (cause) => updateError(cause) }
    );
    if (saved) {
      void restoreFocusAfterUnmount(() => syncScheduleSelect(source.id), { origin, preventScroll: true });
    }
    await queryClient.invalidateQueries({ queryKey: pricingKeys.sources() });
  }

  async function toggle(source: PricingSource) {
    if (!canEdit || busy) return;
    await toggleAction.run(() => updatePricingSource(source, { enabled: !source.enabled }), undefined, {
      key: source.id,
      failure: (cause) => updateError(cause)
    });
    await queryClient.invalidateQueries({ queryKey: pricingKeys.sources() });
  }

  async function refresh(source: PricingSource) {
    if (!canEdit || busy) return;
    await refreshAction.run(
      () => refreshPricingSource(source),
      async (result) => {
        refreshed = { ...refreshed, [source.id]: result };
        expandedSnapshots = { ...expandedSnapshots, [source.id]: true };
        const summary = `Snapshot ${result.snapshot.sha256.slice(0, 12)}… fetched: ${result.diff.added_count} added, ${result.diff.changed_count} changed, ${result.diff.removed_count} removed against the latest revision.`;
        notify(
          result.skipped.length
            ? `${summary} ${result.skipped.length} catalog prices name a vendor or operation this release does not know and were skipped.`
            : summary
        );
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: pricingKeys.sourceSnapshots(source.id) }),
          queryClient.invalidateQueries({ queryKey: pricingKeys.sources() })
        ]);
      },
      { key: source.id, failure: (cause) => errorMessage(cause, 'The pricing source could not be fetched.') }
    );
  }

  function startPublish(snapshot: PricingSourceSnapshotSummary) {
    publishId = snapshot.id;
    publishEffectiveAt = '';
    publishOverrides = '';
    clearErrors();
  }

  async function submitPublish(snapshot: PricingSourceSnapshotSummary) {
    if (!canEdit || busy || !panel) return;
    const checked = validatePublication(publishEffectiveAt, publishOverrides, holdsIncompleteDateTime(panel));
    if (!publish.check(checked)) return focusFormError(panel);
    const accepted = await publish.submit(
      { snapshot: { id: snapshot.id }, input: checked.value },
      (submission, requestId) => publishPricingSnapshot(submission.snapshot, submission.input, requestId),
      async (revision) => {
        publishId = '';
        publishEffectiveAt = '';
        publishOverrides = '';
        notify(`Published pricing revision ${revision.revision} from ${snapshot.sha256.slice(0, 12)}….`);
        await queryClient.invalidateQueries({ queryKey: pricingKeys.root }, { throwOnError: true });
      },
      {
        key: snapshot.id,
        serverFields: publicationServerFields,
        acceptPrefix: 'Pricing revision published, but refreshing failed.',
        fallback: 'The snapshot could not be published.'
      }
    );
    if (!accepted) await focusFormError(panel);
  }
</script>

<section class="sources-panel" aria-labelledby="pricing-sources-title" bind:this={panel}>
  <div class="toolbar sources-toolbar">
    <h2 class="sr-only" id="pricing-sources-title">Pricing sources</h2>
    {#if canEdit}
      <div class="page-actions">
        <Button variant="primary" onclick={openCreateDialog}>Add pricing source</Button>
      </div>
    {/if}
  </div>
  <FormErrorSummary message={error} />

  <QueryView
    query={sources}
    loading="Loading pricing sources…"
    retryLabel="Try again"
    emptyWhen={!(sources.data ?? []).length}
  >
    {#snippet empty()}
      <EmptyState title="No pricing sources">
        Add a pricing source above to fetch and publish provider rate snapshots.
      </EmptyState>
    {/snippet}
    <div class="source-list">
      {#each sources.data ?? [] as source (source.id)}
        {@const fetched = refreshed[source.id]}
        {@const draft = scheduleFor(source)}
        {@const scheduleDirty = isScheduleDirty(source, draft)}
        {@const activeBanner = activeRevisionBanner(source, latestRevision, referenceCatalog.data)}
        {@const scheduleChoices = syncScheduleOptions(source.sync_interval_seconds)}
        <article class="card source-row" data-source-id={source.id}>
          {#if editing?.id === source.id}
            <PricingSourceEditForm
              {source}
              bind:name={editName}
              bind:url={editUrl}
              bind:enabled={editEnabled}
              {busy}
              onSave={saveEdit}
              onCancel={() => cancelEdit(source.id, sourceCard(source.id))}
            />
          {:else}
            <div class="source-head">
              <div>
                <div class="source-title-row">
                  <strong>{source.name}</strong>
                  <StatusBadge label={sourceFormatLabel(source)} />
                  {#if !source.enabled}
                    <StatusBadge label="Disabled" />
                  {/if}
                </div>
                <small class="mono">{sourceAddress(source)}</small>
              </div>
              {#if canEdit}
                <div class="row-actions">
                  <Button
                    small
                    busy={refreshAction.key === source.id}
                    disabled={Boolean(busy) && refreshAction.key !== source.id}
                    srContext={source.name}
                    onclick={() => refresh(source)}
                  >
                    {refreshAction.key === source.id ? 'Fetching…' : 'Refresh'}
                  </Button>
                  <Button
                    variant="quiet"
                    small
                    busy={false}
                    data-edit-source
                    disabled={Boolean(busy)}
                    srContext={source.name}
                    onclick={(event) => startEdit(source, event.currentTarget)}
                  >
                    Edit
                  </Button>
                  <Button
                    variant="quiet"
                    small
                    busy={toggleAction.key === source.id}
                    disabled={Boolean(busy)}
                    srContext={source.name}
                    onclick={() => toggle(source)}
                  >
                    {source.enabled ? 'Disable' : 'Enable'}
                  </Button>
                </div>
              {/if}
            </div>

            {#if activeBanner}
              <Callout tone="success">
                {activeBanner}
              </Callout>
            {/if}

            {#if source.last_sync_status === 'error' && source.last_sync_error}
              <Callout tone="danger" title="Last sync failed">
                {source.last_sync_error}
              </Callout>
            {/if}

            <div class="sync-bar">
              <div class="sync-controls">
                <div class="sync-field">
                  <label class="sync-label" for={`sync-schedule-${source.id}`}>Sync schedule</label>
                  <SelectField
                    inline
                    label="Sync schedule"
                    options={scheduleChoices}
                    id={`sync-schedule-${source.id}`}
                    class="sync-select"
                    value={draft.interval}
                    disabled={!canEdit || scheduleAction.key === source.id}
                    onchange={(e) => setScheduleInterval(source, (e.currentTarget as HTMLSelectElement).value)}
                  />
                </div>

                <div class="auto-publish-control">
                  <Switch
                    class="auto-publish-switch"
                    checked={draft.autoPublish}
                    aria-label={source.format === 'catalog'
                      ? `Auto-publish verified updates for ${source.name}`
                      : `Auto-publish updates for ${source.name}`}
                    aria-describedby={`auto-publish-note-${source.id}`}
                    disabled={!canEdit || scheduleAction.key === source.id}
                    onChange={() => toggleAutoPublish(source)}
                  />
                  <div class="auto-publish-copy">
                    <span class="sync-label">
                      {source.format === 'catalog' ? 'Auto-publish verified updates' : 'Auto-publish updates'}
                    </span>
                    <small id={`auto-publish-note-${source.id}`}>
                      {source.format === 'catalog'
                        ? 'Publishes automatically when signature and publish date advance'
                        : 'Unsigned external price list — enable only if you trust this URL'}
                    </small>
                  </div>
                </div>
              </div>

              <div class="sync-meta-actions">
                <span class="mono sync-timing">{formatSyncTiming(source)}</span>
                {#if canEdit && scheduleDirty}
                  <div class="sync-dirty-actions">
                    <span class="sync-dirty" role="status">Unsaved changes</span>
                    <Button
                      variant="quiet"
                      small
                      busy={false}
                      disabled={Boolean(busy)}
                      srContext={`schedule for ${source.name}`}
                      onclick={(event) => resetSchedule(source, event.currentTarget)}
                    >
                      Reset
                    </Button>
                    <Button
                      variant="primary"
                      small
                      busy={scheduleAction.key === source.id}
                      disabled={Boolean(busy) && scheduleAction.key !== source.id}
                      srContext={`for ${source.name}`}
                      onclick={(event) => saveSchedule(source, event.currentTarget)}
                    >
                      {scheduleAction.key === source.id ? 'Saving…' : 'Save schedule'}
                    </Button>
                  </div>
                {:else}
                  <span class="sync-status">Up to date</span>
                {/if}
              </div>
            </div>

            <PricingSourceSnapshots
              {source}
              open={Boolean(expandedSnapshots[source.id])}
              {fetched}
              {latestRevision}
              {canEdit}
              {busy}
              {publishId}
              bind:publishEffectiveAt
              bind:publishOverrides
              errors={publish.fieldErrors}
              onToggle={() => toggleSnapshots(source.id)}
              onStartPublish={startPublish}
              onSubmitPublish={submitPublish}
              onCancelPublish={() => {
                publishId = '';
                publishEffectiveAt = '';
                publishOverrides = '';
              }}
            />
          {/if}
        </article>
      {/each}
    </div>
  </QueryView>

  {#if canEdit && createOpen}
    <FormDialog
      title="Add pricing source"
      placement="center"
      dirty={createDirty}
      busy={create.busy}
      onClose={closeCreateDialog}
    >
      {#snippet children(close)}
        <FormErrorSummary message={create.error} />
        <PricingSourceCreateForm
          bind:name={createName}
          bind:format={createFormat}
          bind:url={createUrl}
          ready={createReady}
          busy={create.busy}
          catalog={referenceCatalog.data}
          onSubmit={submitCreate}
          onCancel={close}
        />
      {/snippet}
    </FormDialog>
  {/if}
</section>

<style>
  .sources-panel {
    display: grid;
    gap: 1.25rem;
  }
  .sources-toolbar {
    justify-content: flex-end;
    margin: 0;
  }
  .source-list {
    display: grid;
    gap: 1rem;
  }
  .source-row {
    display: grid;
    gap: 1rem;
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
    gap: 0.35rem;
    overflow-wrap: anywhere;
  }
  .source-title-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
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
  .sync-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 1rem;
    padding-top: 1rem;
    border-top: 1px solid var(--border-hairline);
  }
  .sync-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    gap: 1.25rem;
  }
  .sync-field {
    display: grid;
    gap: 0.25rem;
  }
  .sync-label {
    display: block;
    color: var(--foreground);
    font-size: var(--text-caption);
    font-weight: 500;
  }
  .sync-field :global(.sync-select) {
    min-width: 10.5rem;
    border: 1px solid var(--border-field);
    font-size: var(--text-body-sm);
  }
  .auto-publish-control {
    display: flex;
    align-items: flex-start;
    gap: 0.625rem;
    max-width: 22rem;
    padding-top: 0.125rem;
  }
  .auto-publish-control :global(.auto-publish-switch) {
    margin-top: 0.125rem;
  }
  .auto-publish-copy {
    display: grid;
    gap: 0.125rem;
  }
  .auto-publish-copy small {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    line-height: 1.35;
  }
  .sync-meta-actions {
    display: grid;
    justify-items: end;
    gap: 0.375rem;
    margin-left: auto;
    text-align: right;
  }
  .sync-timing {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .sync-status {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .sync-dirty-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: flex-end;
    gap: 0.5rem;
  }
  .sync-dirty {
    color: var(--warning, var(--foreground));
    font-size: var(--text-caption);
    font-weight: 500;
  }
</style>
