<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { stateTitle } from '#lib/format.js';
  import { FIXED_ROLES } from '#lib/management/enums.js';
  import type { FixedRole } from '#lib/session/authorization.js';
  import { readRoleMappingRows, serializeRoleMappingRows, type RoleMappingRow } from './roleMappings';

  let {
    label,
    value = $bindable('[]'),
    placeholder = 'claim-value',
    claimLabel = 'Claim value',
    disabled = false,
    error,
    defaultRole = 'viewer',
    showJsonEditor = false,
    jsonLabel,
    template,
    onChange
  }: {
    label: string;
    value?: string;
    placeholder?: string;
    claimLabel?: string;
    disabled?: boolean;
    error?: string;
    defaultRole?: FixedRole;
    showJsonEditor?: boolean;
    jsonLabel?: string;
    template?: string;
    onChange?: (value: string) => void;
  } = $props();

  const uid = $props.id();
  const roleOptions = FIXED_ROLES.map((role) => ({ value: role, label: stateTitle(role) }));

  let nextId = 1;
  let rows = $state<RoleMappingRow[]>([]);
  let lastSyncedJson = '';
  let sectionEl = $state<HTMLDivElement>();

  const parsedRows = $derived(readRoleMappingRows(value));
  const invalidJson = $derived(parsedRows === null);

  function syncRowsFromJson(jsonText: string) {
    const parsed = readRoleMappingRows(jsonText);
    if (!parsed) return;
    const existingByClaim = new Map(rows.map((row) => [row.claimValue, row]));
    rows = parsed.map((entry, index) => {
      const prev = existingByClaim.get(entry.claimValue) ?? rows[index];
      return { id: prev?.id ?? nextId++, claimValue: entry.claimValue, role: entry.role, extra: entry.extra };
    });
  }

  $effect(() => {
    if (value !== lastSyncedJson) {
      lastSyncedJson = value;
      syncRowsFromJson(value);
    }
  });

  function commitRows(nextRows: RoleMappingRow[]) {
    rows = nextRows;
    const serialized = serializeRoleMappingRows(nextRows);
    lastSyncedJson = serialized;
    value = serialized;
    onChange?.(serialized);
  }

  function addMapping() {
    rows = [...rows, { id: nextId++, claimValue: '', role: defaultRole, extra: {} }];
  }

  function updateRow(id: number, patch: Partial<Pick<RoleMappingRow, 'claimValue' | 'role'>>) {
    commitRows(rows.map((row) => (row.id === id ? { ...row, ...patch } : row)));
  }

  function removeRow(id: number, index: number, origin?: Element | null) {
    commitRows(rows.filter((row) => row.id !== id));
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => sectionEl?.querySelectorAll<HTMLButtonElement>('[data-remove-mapping]'),
      fallback: () => sectionEl?.querySelector<HTMLButtonElement>('[data-add-mapping]')
    });
  }
</script>

<div class="role-mapping-section" role="group" aria-labelledby="{uid}-heading" bind:this={sectionEl}>
  <h3 class="section-heading" id="{uid}-heading">{label}</h3>

  {#if invalidJson}
    <p class="section-hint">Fix the JSON in Edit as JSON to resume editing fields here.</p>
  {:else}
    {#if rows.length > 0}
      <div class="mapping-rows">
        {#each rows as row, index (row.id)}
          <div class="mapping-row">
            <div class="claim-input">
              <label class="sr-only" for="{uid}-claim-{row.id}">{claimLabel} {index + 1}</label>
              <input
                id="{uid}-claim-{row.id}"
                type="text"
                {placeholder}
                {disabled}
                value={row.claimValue}
                oninput={(event) => updateRow(row.id, { claimValue: event.currentTarget.value })}
              />
            </div>
            <div class="role-select">
              <SelectField
                inline
                label="Role for {row.claimValue || `${label.toLowerCase()} ${index + 1}`}"
                {disabled}
                options={roleOptions}
                value={row.role}
                onchange={(event) => updateRow(row.id, { role: event.currentTarget.value as FixedRole })}
              />
            </div>
            <div class="row-remove">
              <Button
                small
                variant="quiet"
                data-remove-mapping
                {disabled}
                aria-label="Remove {row.claimValue || `${label.toLowerCase()} ${index + 1}`}"
                onclick={(event) => removeRow(row.id, index, event.currentTarget)}
              >
                Remove
              </Button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
    <div class="mapping-actions">
      <Button small data-add-mapping {disabled} onclick={addMapping}>+ Add mapping</Button>
    </div>
  {/if}

  {#if showJsonEditor}
    <Advanced label="Edit as JSON" open={invalidJson || Boolean(error)}>
      <JsonField
        label={jsonLabel ?? `${label} (JSON)`}
        rootType="array"
        {error}
        {template}
        {disabled}
        rows={4}
        bind:value
        onValueChange={(next) => {
          onChange?.(next);
        }}
      />
    </Advanced>
  {/if}
</div>

<style>
  .role-mapping-section {
    container-type: inline-size;
    display: grid;
    gap: 0.75rem;
  }

  .section-heading {
    margin: 0;
    font-size: var(--text-body-sm);
    font-weight: 600;
  }

  .section-hint {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .mapping-rows {
    display: grid;
    gap: 0.625rem;
  }

  .mapping-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(7.25rem, auto) auto;
    align-items: center;
    gap: 0.5rem;
  }

  .claim-input input,
  .role-select :global(select) {
    width: 100%;
    min-width: 0;
  }

  .row-remove {
    display: flex;
    justify-content: flex-end;
  }

  .mapping-actions {
    display: flex;
    justify-content: flex-start;
  }

  @container (max-width: 30rem) {
    .mapping-rows {
      gap: 0.875rem;
    }

    .mapping-row {
      grid-template-columns: minmax(7.25rem, auto) minmax(0, 1fr);
    }

    .claim-input {
      grid-column: 1 / -1;
    }
  }
</style>
