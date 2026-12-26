<script lang="ts">
  import Advanced from './Advanced.svelte';
  import Button from './Button.svelte';
  import FormField from './FormField.svelte';
  import JsonField from './JsonField.svelte';
  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import { parseJsonObject } from '#lib/editing/json.js';

  type Row = { id: number; key: string; value: string; revealed: boolean };

  let {
    label,
    value = $bindable(''),
    jsonLabel,
    error,
    hint,
    secret = false,
    keyPlaceholder = 'api_key',
    valuePlaceholder = 'Enter value',
    template = '{\n  "api_key": ""\n}',
    full = false,
    disabled = false,
    required = false,
    showJson = true,
    jsonPlaceholder,
    onChange
  }: {
    label: string;
    value?: string;
    jsonLabel?: string;
    error?: string;
    hint?: string;
    secret?: boolean;
    keyPlaceholder?: string;
    valuePlaceholder?: string;
    template?: string;
    full?: boolean;
    disabled?: boolean;
    required?: boolean;
    showJson?: boolean;
    jsonPlaceholder?: string;
    onChange?: (value: string) => void;
  } = $props();

  const uid = $props.id();
  let nextId = 1;
  let rows = $state<Row[]>([]);
  let lastSyncedJson = '';
  let cardEl: HTMLFieldSetElement | undefined;

  const parsedObject = $derived(parseJsonObject(value));
  const hasNonStringValues = $derived(
    parsedObject !== null && Object.values(parsedObject).some((entry) => typeof entry !== 'string')
  );
  const invalidJson = $derived(Boolean(value.trim()) && parsedObject === null);

  function syncRowsFromJson(jsonText: string) {
    const obj = parseJsonObject(jsonText);
    if (!obj) return;
    const stringEntries = Object.entries(obj).filter(
      (entry): entry is [string, string] => typeof entry[1] === 'string'
    );
    const existingByKey = new Map(rows.map((row) => [row.key, row]));
    rows = stringEntries.map(([key, val]) => {
      const prev = existingByKey.get(key);
      return { id: prev?.id ?? nextId++, key, value: val, revealed: prev?.revealed ?? false };
    });
  }

  $effect(() => {
    if (value !== lastSyncedJson) {
      lastSyncedJson = value;
      if (value.trim()) syncRowsFromJson(value);
      else rows = [];
    }
  });

  function writeJson(nextRows: Row[]) {
    const base = parseJsonObject(value) ?? {};
    const preserved: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(base)) {
      if (typeof v !== 'string') preserved[k] = v;
    }
    const merged: Record<string, unknown> = { ...preserved };
    for (const row of nextRows) {
      const k = row.key.trim();
      if (k) merged[k] = row.value;
    }
    const serialized = Object.keys(merged).length > 0 ? JSON.stringify(merged, null, 2) : '';
    lastSyncedJson = serialized;
    value = serialized;
    onChange?.(serialized);
  }

  function addRow() {
    rows = [...rows, { id: nextId++, key: '', value: '', revealed: false }];
  }

  function updateRow(id: number, patch: Partial<Pick<Row, 'key' | 'value' | 'revealed'>>) {
    rows = rows.map((row) => (row.id === id ? { ...row, ...patch } : row));
    if (patch.key !== undefined || patch.value !== undefined) writeJson(rows);
  }

  function removeRow(id: number, origin?: Element | null) {
    const removedIndex = rows.findIndex((row) => row.id === id);
    rows = rows.filter((row) => row.id !== id);
    writeJson(rows);
    void restoreFocusAfterUnmount(
      [
        () => {
          if (invalidJson) return null;
          const nextRow = rows[removedIndex] ?? rows[removedIndex - 1] ?? rows[rows.length - 1];
          if (!nextRow) return null;
          const targetId = `${uid}-key-${nextRow.id}`;
          return (
            cardEl?.ownerDocument.getElementById(targetId) ??
            [...(cardEl?.querySelectorAll<HTMLInputElement>('input') ?? [])].find((input) => input.id === targetId) ??
            null
          );
        },
        () => (invalidJson ? null : cardEl?.querySelector<HTMLButtonElement>('.kv-actions button'))
      ],
      { origin, container: () => cardEl }
    );
  }
</script>

<div class="kv-field" class:full>
  <fieldset class="kv-card" {disabled} bind:this={cardEl}>
    <legend class="kv-heading">
      {label}{#if required}<span class="required-marker" aria-hidden="true">*</span>{/if}
    </legend>
    {#if hint}<p class="kv-hint">{hint}</p>{/if}
    {#if invalidJson}
      <p class="kv-notice">Fix the JSON in Edit as JSON to resume editing fields here.</p>
    {:else}
      {#if rows.length > 0}
        <div class="kv-rows">
          {#each rows as row, index (row.id)}
            <div class="kv-row">
              <FormField compact id={`${uid}-key-${row.id}`} label={`Field ${index + 1} key`}>
                {#snippet control(attributes)}
                  <input
                    {...attributes}
                    class="mono"
                    type="text"
                    placeholder={keyPlaceholder}
                    autocomplete="off"
                    spellcheck="false"
                    value={row.key}
                    oninput={(event) => updateRow(row.id, { key: event.currentTarget.value })}
                  />
                {/snippet}
              </FormField>
              <FormField compact id={`${uid}-val-${row.id}`} label={`Field ${index + 1} value`}>
                {#snippet control(attributes)}
                  <div class="kv-value">
                    <input
                      {...attributes}
                      class="mono"
                      type={secret && !row.revealed ? 'password' : 'text'}
                      placeholder={valuePlaceholder}
                      autocomplete="off"
                      spellcheck="false"
                      value={row.value}
                      oninput={(event) => updateRow(row.id, { value: event.currentTarget.value })}
                    />
                    {#if secret}
                      <Button
                        small
                        variant="quiet"
                        aria-label={row.revealed
                          ? `Hide value for ${row.key || `field ${index + 1}`}`
                          : `Show value for ${row.key || `field ${index + 1}`}`}
                        onclick={() => updateRow(row.id, { revealed: !row.revealed })}
                      >
                        {row.revealed ? 'Hide' : 'Show'}
                      </Button>
                    {/if}
                  </div>
                {/snippet}
              </FormField>
              <Button
                small
                variant="quiet"
                aria-label={`Remove ${row.key || `field ${index + 1}`}`}
                onclick={(event) => removeRow(row.id, event.currentTarget.closest('.kv-row') ?? event.currentTarget)}
              >
                Remove
              </Button>
            </div>
          {/each}
        </div>
      {/if}
      <div class="kv-actions">
        <Button small onclick={addRow}>Add field</Button>
      </div>
      {#if hasNonStringValues}
        <p class="kv-hint">Additional non-string JSON properties are preserved in Edit as JSON.</p>
      {/if}
    {/if}
  </fieldset>

  {#if showJson}
    <Advanced label="Edit as JSON" open={Boolean(error)} defer={false}>
      <JsonField
        label={jsonLabel ?? `${label} (JSON)`}
        rootType="object"
        {error}
        {template}
        {disabled}
        {required}
        rows={4}
        placeholder={jsonPlaceholder}
        autocomplete={secret ? 'off' : undefined}
        bind:value
        onValueChange={(next) => {
          onChange?.(next);
        }}
      />
    </Advanced>
  {/if}
</div>

<style>
  .kv-field {
    display: grid;
    gap: 0.75rem;
  }

  .kv-field.full {
    grid-column: 1 / -1;
  }

  .kv-card {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 0.75rem;
    padding: 0.875rem 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
  }

  .kv-heading {
    padding: 0 0.25rem;
    font-size: var(--text-body-sm);
    font-weight: 600;
  }

  .kv-hint,
  .kv-notice {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .kv-rows {
    display: grid;
    gap: 0.5rem;
  }

  .kv-row {
    display: grid;
    grid-template-columns: minmax(8rem, 1fr) minmax(10rem, 1.4fr) auto;
    align-items: end;
    gap: 0.5rem;
  }

  .kv-value {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    min-width: 0;
  }

  .kv-value input {
    flex: 1 1 auto;
    min-width: 0;
  }

  .kv-actions {
    display: flex;
    justify-content: flex-start;
  }

  @media (max-width: 42rem) {
    .kv-row {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
