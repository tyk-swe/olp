<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusAfterRemoval, restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { OPERATION_KINDS } from '#lib/management/enums.js';
  import { pricingKeys, type PricingRevisionSummary } from './pricing.js';
  import {
    emptyPricingOverrideRow,
    PRICING_OVERRIDES_TEMPLATE,
    readPricingOverrides,
    serializePricingOverrides,
    type PricingOverrideRow
  } from './pricingOverrides.js';
  import type { PublicationField } from './publicationDraft.js';
  import { catalogProvenanceLabel } from './pricingSourcePresentation.js';
  import {
    listPricingSourceSnapshots,
    type PricingSource,
    type PricingSourceRefresh,
    type PricingSourceSnapshotSummary
  } from './pricingSources.js';

  let {
    source,
    open,
    fetched,
    latestRevision,
    canEdit,
    busy,
    publishId,
    publishEffectiveAt = $bindable(),
    publishOverrides = $bindable(),
    errors,
    onToggle,
    onStartPublish,
    onSubmitPublish,
    onCancelPublish
  }: {
    source: PricingSource;
    open: boolean;
    fetched: PricingSourceRefresh | undefined;
    latestRevision?: PricingRevisionSummary;
    canEdit: boolean;
    busy: string;
    publishId: string;
    publishEffectiveAt: string;
    publishOverrides: string;
    errors: FieldErrors<PublicationField>;
    onToggle: () => void;
    onStartPublish: (snapshot: PricingSourceSnapshotSummary) => void;
    onSubmitPublish: (snapshot: PricingSourceSnapshotSummary) => void | Promise<void>;
    onCancelPublish: () => void;
  } = $props();

  const panelId = $props.id();
  let sectionEl = $state<HTMLDivElement>();
  const snapshotsQuery = createQuery(() => ({
    queryKey: pricingKeys.sourceSnapshots(source.id),
    enabled: open,
    queryFn: ({ signal }) => listPricingSourceSnapshots(source, signal)
  }));

  const snapshots = $derived(snapshotsQuery.data ?? []);
  const disclosureLabel = $derived(
    snapshotsQuery.data !== undefined ? `Snapshots (${snapshotsQuery.data.length})` : 'Snapshots'
  );

  const operationOptions = OPERATION_KINDS.map((value) => ({ value, label: stateTitle(value) }));
  const overrideRows = $derived(readPricingOverrides(publishOverrides));
  const overridesInvalid = $derived(Boolean(publishOverrides.trim()) && overrideRows === null);

  function updateOverrides(next: PricingOverrideRow[]) {
    publishOverrides = serializePricingOverrides(next);
  }

  function addOverride() {
    const current = overrideRows ?? [];
    updateOverrides([...current, emptyPricingOverrideRow()]);
  }

  function updateOverrideRow(index: number, patch: Partial<PricingOverrideRow>) {
    if (!overrideRows) return;
    updateOverrides(overrideRows.map((row, idx) => (idx === index ? { ...row, ...patch } : row)));
  }

  function snapshotRow(snapshotId: string): HTMLElement | null {
    return (
      Array.from(sectionEl?.querySelectorAll<HTMLElement>('.snapshot-row') ?? []).find(
        (el) => el.dataset.snapshotId === snapshotId
      ) ?? null
    );
  }

  function removeOverride(index: number, origin?: Element | null) {
    if (!overrideRows) return;
    updateOverrides(overrideRows.filter((_, idx) => idx !== index));
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => sectionEl?.querySelectorAll<HTMLButtonElement>('[data-remove-override]'),
      fallback: () => sectionEl?.querySelector<HTMLButtonElement>('[data-add-override]')
    });
  }

  function handleStartPublish(snapshot: PricingSourceSnapshotSummary, origin?: Element | null) {
    onStartPublish(snapshot);
    void restoreFocusAfterUnmount(
      () => snapshotRow(snapshot.id)?.querySelector<HTMLInputElement>('input[data-effective-at]'),
      { origin, preventScroll: true }
    );
  }

  function handleCancelPublish(snapshotId: string, origin?: Element | null) {
    onCancelPublish();
    void restoreFocusAfterUnmount(
      () => snapshotRow(snapshotId)?.querySelector<HTMLButtonElement>('[data-publish-trigger]'),
      { origin, preventScroll: true }
    );
  }

  async function handleSubmitPublish(snapshot: PricingSourceSnapshotSummary, origin?: Element | null) {
    await onSubmitPublish(snapshot);
    if (publishId !== snapshot.id) {
      void restoreFocusAfterUnmount(
        () => snapshotRow(snapshot.id)?.querySelector<HTMLButtonElement>('[data-publish-trigger]'),
        { origin, preventScroll: true }
      );
    }
  }

  function diffKeys(entries: Record<string, string>[]) {
    return entries.map((entry) => Object.values(entry).join('·')).join(', ');
  }
</script>

<div class="snapshots-section" bind:this={sectionEl}>
  <button
    type="button"
    class="snapshots-toggle"
    class:open
    aria-expanded={open}
    aria-controls={open ? panelId : undefined}
    onclick={onToggle}
  >
    <span>{disclosureLabel}</span>
    <span class="chevron" aria-hidden="true">
      <NavIcon name="chevron" size={14} />
    </span>
  </button>

  {#if open}
    <div id={panelId} class="snapshots-body">
      {#if fetched}
        <div class="diff" aria-live="polite">
          <p>
            Snapshot <span class="mono">{fetched.snapshot.sha256.slice(0, 16)}…</span>
            · {fetched.snapshot.price_count} prices ·
            {fetched.snapshot.currency}
          </p>
          {#if fetched.snapshot.catalog}<p>
              {catalogProvenanceLabel(fetched.snapshot)}
            </p>{/if}
          <p>
            Diff vs latest revision: {fetched.diff.added_count} added,
            {fetched.diff.changed_count} changed, {fetched.diff.removed_count} removed
          </p>
          {#if fetched.diff.added_count > 0}<p>
              Added: {diffKeys(fetched.diff.added)}
            </p>{/if}
          {#if fetched.diff.changed_count > 0}<p>
              Changed: {diffKeys(fetched.diff.changed)}
            </p>{/if}
          {#if fetched.diff.removed_count > 0}<p>
              Removed: {diffKeys(fetched.diff.removed)}
            </p>{/if}
          {#if fetched.snapshot.document.unrepresentable?.length}<details>
              <summary>
                {fetched.snapshot.document.unrepresentable.length} price components no revision can hold
              </summary>
              <ul>
                {#each fetched.snapshot.document.unrepresentable as entry (`${entry.vendor_id}/${entry.model}/${entry.operation}/${entry.component}`)}<li>
                    <span class="mono">{entry.vendor_id}/{entry.model}</span>
                    · {entry.operation} · {entry.component}: {entry.detail}
                  </li>{/each}
              </ul>
            </details>{/if}
          {#if fetched.skipped.length}<details>
              <summary>{fetched.skipped.length} catalog prices skipped</summary>
              <ul>
                {#each fetched.skipped as entry (`${entry.vendor_id}/${entry.model}/${entry.operation}`)}<li>
                    <span class="mono">{entry.vendor_id}/{entry.model}</span>
                    · {entry.operation}: {entry.reason}
                  </li>{/each}
              </ul>
            </details>{/if}
        </div>
      {/if}

      <QueryView
        query={snapshotsQuery}
        loading="Loading snapshots…"
        failure="Could not load snapshots."
        retryLabel="Try again"
        compact
        emptyWhen={!snapshots.length}
      >
        {#snippet empty()}
          <p class="snapshots-empty">No snapshots fetched yet. Use Refresh or wait for the next scheduled sync.</p>
        {/snippet}
        <div class="snapshot-list">
          {#each snapshots as snapshot (snapshot.id)}
            <div class="snapshot-row" data-snapshot-id={snapshot.id}>
              <div class="snapshot-meta">
                <span class="mono">{snapshot.sha256.slice(0, 16)}…</span>
                <small>
                  {snapshot.price_count} prices · fetched {formatDate(snapshot.fetched_at)}
                </small>
                {#if snapshot.catalog}
                  <small>{catalogProvenanceLabel(snapshot)}</small>
                {/if}
                {#if latestRevision?.source_snapshot_id === snapshot.id}
                  <span class="snapshot-pill">Active in Revision {latestRevision.revision}</span>
                {/if}
              </div>
              {#if canEdit}
                {#if publishId === snapshot.id}
                  <fieldset class="publish-form" disabled={busy === snapshot.id}>
                    <DateTimeField
                      label="Effective at"
                      data-effective-at
                      error={errors.effective_at}
                      bind:value={publishEffectiveAt}
                    />
                    <div class="overrides-section">
                      <div class="overrides-header">
                        <strong>Price overrides</strong>
                        {#if !overridesInvalid}
                          <Button
                            small
                            data-add-override
                            srContext={`for snapshot ${snapshot.id}`}
                            onclick={addOverride}
                          >
                            Add override
                          </Button>
                        {/if}
                      </div>
                      {#if overridesInvalid}
                        <p class="overrides-hint">Fix the JSON in Edit as JSON to resume editing overrides here.</p>
                      {:else if overrideRows && overrideRows.length > 0}
                        <div class="override-list">
                          {#each overrideRows as row, index (index)}
                            <div class="override-row">
                              <InputField
                                label="Provider kind"
                                placeholder="openai"
                                value={row.provider_kind}
                                oninput={(event) =>
                                  updateOverrideRow(index, { provider_kind: event.currentTarget.value })}
                              />
                              <InputField
                                label="Model"
                                placeholder="gpt-4o"
                                value={row.model}
                                oninput={(event) => updateOverrideRow(index, { model: event.currentTarget.value })}
                              />
                              <SelectField
                                label="Operation"
                                options={operationOptions}
                                value={row.operation}
                                onchange={(event) => updateOverrideRow(index, { operation: event.currentTarget.value })}
                              />
                              <InputField
                                label="Currency"
                                placeholder="USD"
                                value={row.currency}
                                oninput={(event) => updateOverrideRow(index, { currency: event.currentTarget.value })}
                              />
                              <InputField
                                label="Input / 1M"
                                inputmode="decimal"
                                placeholder="2.50"
                                value={row.input_per_million}
                                oninput={(event) =>
                                  updateOverrideRow(index, { input_per_million: event.currentTarget.value })}
                              />
                              <InputField
                                label="Output / 1M"
                                inputmode="decimal"
                                placeholder="10.00"
                                value={row.output_per_million}
                                oninput={(event) =>
                                  updateOverrideRow(index, { output_per_million: event.currentTarget.value })}
                              />
                              <InputField
                                label="Unit price"
                                inputmode="decimal"
                                placeholder="0.04"
                                value={row.unit_price}
                                oninput={(event) => updateOverrideRow(index, { unit_price: event.currentTarget.value })}
                              />
                              <Button
                                small
                                variant="quiet"
                                data-remove-override
                                aria-label={`Remove override ${index + 1}`}
                                onclick={(event) => removeOverride(index, event.currentTarget)}
                              >
                                Remove
                              </Button>
                            </div>
                          {/each}
                        </div>
                      {:else}
                        <p class="overrides-hint">Optional. Add price overrides or expand Edit as JSON.</p>
                      {/if}
                      <Advanced defer={false} label="Edit as JSON" open={Boolean(errors.overrides) || overridesInvalid}>
                        <JsonField
                          label="Overrides JSON"
                          rootType="array"
                          error={errors.overrides}
                          template={PRICING_OVERRIDES_TEMPLATE}
                          rows={5}
                          placeholder="Optional overrides JSON array"
                          bind:value={publishOverrides}
                        />
                      </Advanced>
                    </div>
                    <div class="form-actions">
                      <Button
                        variant="primary"
                        small
                        busy={busy === snapshot.id}
                        srContext={`snapshot ${snapshot.id}`}
                        onclick={(event) => handleSubmitPublish(snapshot, event.currentTarget)}
                      >
                        {busy === snapshot.id ? 'Publishing…' : 'Publish'}
                      </Button>
                      <Button
                        variant="quiet"
                        small
                        disabled={Boolean(busy)}
                        srContext={`publishing snapshot ${snapshot.id}`}
                        onclick={(event) => handleCancelPublish(snapshot.id, event.currentTarget)}
                      >
                        Cancel
                      </Button>
                    </div>
                  </fieldset>
                {:else}
                  <Button
                    small
                    busy={false}
                    data-publish-trigger
                    disabled={Boolean(busy)}
                    srContext={`snapshot ${snapshot.id}`}
                    onclick={(event) => handleStartPublish(snapshot, event.currentTarget)}
                  >
                    Publish…
                  </Button>
                {/if}
              {/if}
            </div>
          {/each}
        </div>
      </QueryView>
    </div>
  {/if}
</div>

<style>
  .snapshots-section {
    display: grid;
    gap: 0.75rem;
    padding-top: 0.875rem;
    border-top: 1px solid var(--border-hairline);
  }
  .snapshots-toggle {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    justify-self: start;
    padding: 0.125rem 0;
    border: 0;
    background: transparent;
    color: var(--foreground);
    font-size: var(--text-body-sm);
    font-weight: 500;
    cursor: pointer;
  }
  .snapshots-toggle:hover {
    color: var(--foreground);
    opacity: 0.85;
  }
  .chevron {
    display: inline-flex;
    color: var(--foreground-muted);
    transform: rotate(-90deg);
    transition: transform 150ms ease;
  }
  .snapshots-toggle.open .chevron {
    transform: rotate(0deg);
  }
  .snapshots-body {
    display: grid;
    gap: 0.75rem;
  }
  .snapshots-empty {
    margin: 0;
    padding: 0.75rem 0.875rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
  .diff {
    display: grid;
    gap: 0.25rem;
    padding: 0.75rem;
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
    font-size: var(--text-body-sm);
    overflow-wrap: anywhere;
  }
  .diff ul {
    margin-top: 0.4rem;
    padding-left: 1.1rem;
    list-style: disc;
  }
  .snapshot-list {
    display: grid;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
    overflow: hidden;
  }
  .snapshot-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    padding: 0.625rem 0.875rem;
    font-size: var(--text-body-sm);
  }
  .snapshot-row + .snapshot-row {
    border-top: 1px solid var(--border-hairline);
  }
  .snapshot-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.625rem;
    min-width: 0;
  }
  .snapshot-row small {
    color: var(--foreground-muted);
  }
  .snapshot-pill {
    display: inline-flex;
    align-items: center;
    padding: 0.125rem 0.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    background: var(--surface);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
    line-height: 1.4;
  }
  .publish-form {
    display: grid;
    width: 100%;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 14rem), 1fr));
    align-items: start;
    gap: 0.75rem;
  }
  .publish-form .form-actions {
    grid-column: 1 / -1;
  }
  .overrides-section {
    grid-column: 1 / -1;
    display: grid;
    gap: 0.625rem;
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
  }
  .overrides-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .overrides-hint {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .override-list {
    display: grid;
    gap: 0.625rem;
  }
  .override-row {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 9rem), 1fr));
    align-items: end;
    gap: 0.5rem;
    padding: 0.625rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
  }
</style>
