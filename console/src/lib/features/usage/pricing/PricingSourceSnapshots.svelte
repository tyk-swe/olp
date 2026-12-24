<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { OPERATION_KINDS } from '#lib/management/enums.js';
  import {
    emptyPricingOverrideRow,
    PRICING_OVERRIDES_TEMPLATE,
    readPricingOverrides,
    serializePricingOverrides,
    type PricingOverrideRow
  } from './pricingOverrides.js';
  import type { PublicationField } from './publicationDraft.js';
  import { catalogProvenanceLabel } from './pricingSourcePresentation.js';
  import type { PricingSourceRefresh, PricingSourceSnapshot } from './pricingSources.js';

  let {
    fetched,
    snapshots,
    canEdit,
    busy,
    publishId,
    publishEffectiveAt = $bindable(),
    publishOverrides = $bindable(),
    errors,
    onStartPublish,
    onSubmitPublish,
    onCancelPublish
  }: {
    fetched: PricingSourceRefresh | undefined;
    snapshots: PricingSourceSnapshot[];
    canEdit: boolean;
    busy: string;
    publishId: string;
    publishEffectiveAt: string;
    publishOverrides: string;
    errors: FieldErrors<PublicationField>;
    onStartPublish: (snapshot: PricingSourceSnapshot) => void;
    onSubmitPublish: (snapshot: PricingSourceSnapshot) => void;
    onCancelPublish: () => void;
  } = $props();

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

  function removeOverride(index: number) {
    if (!overrideRows) return;
    updateOverrides(overrideRows.filter((_, idx) => idx !== index));
  }

  function diffKeys(entries: Record<string, string>[]) {
    return entries.map((entry) => Object.values(entry).join('·')).join(', ');
  }
</script>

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
{#if snapshots.length}
  <div class="snapshot-list">
    {#each snapshots as snapshot (snapshot.id)}
      <div class="snapshot-row">
        <span class="mono">{snapshot.sha256.slice(0, 16)}…</span><small>
          {snapshot.price_count} prices · fetched {formatDate(snapshot.fetched_at)}
        </small>{#if snapshot.catalog}<small>
            {catalogProvenanceLabel(snapshot)}
          </small>{/if}
        {#if canEdit}
          {#if publishId === snapshot.id}
            <fieldset class="publish-form" disabled={busy === snapshot.id}>
              <InputField
                label="Effective at"
                error={errors.effective_at}
                type="datetime-local"
                bind:value={publishEffectiveAt}
              />
              <div class="overrides-section">
                <div class="overrides-header">
                  <strong>Price overrides</strong>
                  {#if !overridesInvalid}
                    <Button small onclick={addOverride}>Add override</Button>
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
                          oninput={(event) => updateOverrideRow(index, { provider_kind: event.currentTarget.value })}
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
                          aria-label={`Remove override ${index + 1}`}
                          onclick={() => removeOverride(index)}
                        >
                          Remove
                        </Button>
                      </div>
                    {/each}
                  </div>
                {:else}
                  <p class="overrides-hint">Optional. Add price overrides or expand Edit as JSON.</p>
                {/if}
                <Advanced label="Edit as JSON" open={Boolean(errors.overrides) || overridesInvalid} defer={false}>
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
                <Button variant="primary" small busy={busy === snapshot.id} onclick={() => onSubmitPublish(snapshot)}>
                  {busy === snapshot.id ? 'Publishing…' : 'Publish'}
                </Button>
                <Button variant="quiet" small disabled={Boolean(busy)} onclick={onCancelPublish}>Cancel</Button>
              </div>
            </fieldset>
          {:else}
            <Button small busy={false} disabled={Boolean(busy)} onclick={() => onStartPublish(snapshot)}>
              Publish…
            </Button>
          {/if}
        {/if}
      </div>
    {/each}
  </div>
{/if}

<style>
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
    gap: 0.75rem;
  }
  .snapshot-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.75rem;
    font-size: var(--text-body-sm);
  }
  .snapshot-row small {
    color: var(--foreground-muted);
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
