<script lang="ts">
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { MAX_ATTRIBUTION_FILTERS, type AttributionMatch, type AttributionRow } from './attributionFilter.js';

  const MATCH_OPTIONS = [
    { value: 'all', label: 'Match all (AND)' },
    { value: 'any', label: 'Match any (OR)' }
  ] as const;

  let {
    rows = $bindable<AttributionRow[]>([]),
    match = $bindable<AttributionMatch>('all'),
    disabled = false,
    namePrefix = 'attribution'
  }: { rows: AttributionRow[]; match: AttributionMatch; disabled?: boolean; namePrefix?: string } = $props();

  let fieldsetEl = $state<HTMLFieldSetElement | null>(null);
  let rowsContainer = $state<HTMLDivElement | null>(null);

  const displayRows = $derived(rows.length > 0 ? rows : [{ key: '', value: '' }]);
  const canAdd = $derived(!disabled && displayRows.length < MAX_ATTRIBUTION_FILTERS);
  const showMatchToggle = $derived(displayRows.length > 1);

  function updateRow(index: number, field: 'key' | 'value', nextValue: string) {
    const next = displayRows.map((row, idx) => (idx === index ? { ...row, [field]: nextValue } : row));
    rows = next;
  }

  function addRow() {
    if (!canAdd) return;
    rows = [...displayRows, { key: '', value: '' }];
  }

  function removeRow(index: number) {
    if (disabled) return;
    const next = displayRows.filter((_, idx) => idx !== index);
    rows = next;
    if (next.length <= 1) {
      match = 'all';
    }
    void focusAfterRemoval({
      index,
      origin: rowsContainer,
      container: fieldsetEl,
      getItems: () => rowsContainer?.querySelectorAll<HTMLElement>('.remove-action button'),
      fallback: () => rowsContainer?.querySelector<HTMLElement>('input')
    });
  }
</script>

<fieldset class="attribution-builder" {disabled} bind:this={fieldsetEl}>
  <legend class="builder-legend">Attribution tags</legend>
  <div class="builder-header">
    {#if showMatchToggle}
      <SegmentedRadioGroup
        label="Tag match"
        name={`${namePrefix}_match`}
        value={match}
        items={MATCH_OPTIONS}
        onChange={(next) => {
          match = next === 'any' ? 'any' : 'all';
        }}
      />
    {/if}
    <Button small variant="secondary" disabled={!canAdd} onclick={addRow}>Add tag</Button>
  </div>

  <div class="tag-rows" bind:this={rowsContainer}>
    {#each displayRows as row, index (index)}
      <div class="tag-row">
        <InputField
          label={index === 0 ? 'Attribution key' : `Attribution key ${index + 1}`}
          name={index === 0 ? 'attribution_key' : `${namePrefix}_key_${index}`}
          placeholder="e.g. team"
          value={row.key}
          oninput={(event) => updateRow(index, 'key', (event.currentTarget as HTMLInputElement).value)}
        />
        <InputField
          label={index === 0 ? 'Attribution value' : `Attribution value ${index + 1}`}
          name={index === 0 ? 'attribution_value' : `${namePrefix}_value_${index}`}
          placeholder="Any value"
          value={row.value}
          oninput={(event) => updateRow(index, 'value', (event.currentTarget as HTMLInputElement).value)}
        />
        {#if displayRows.length > 1 || row.key || row.value}
          <div class="remove-action">
            <Button
              small
              variant="quiet"
              aria-label={`Remove attribution tag ${index + 1}`}
              onclick={() => removeRow(index)}
            >
              Remove
            </Button>
          </div>
        {/if}
      </div>
    {/each}
  </div>
</fieldset>

<style>
  .attribution-builder {
    grid-column: 1 / -1;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    padding: var(--space-tight);
    margin: 0;
    display: flex;
    flex-direction: column;
    gap: var(--space-tight);
    min-width: 0;
  }
  .builder-legend {
    font-size: var(--text-control-sm);
    font-weight: 600;
    padding: 0 0.25rem;
  }
  .builder-header {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    justify-content: space-between;
    gap: var(--space-tight);
  }
  .tag-rows {
    display: flex;
    flex-direction: column;
    gap: var(--space-tight);
  }
  .tag-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto;
    gap: var(--space-tight);
    align-items: end;
  }
  .remove-action {
    display: flex;
    align-items: flex-end;
    padding-bottom: 0.125rem;
  }
</style>
