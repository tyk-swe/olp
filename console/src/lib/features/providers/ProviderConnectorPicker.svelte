<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import {
    emptyProviderOptions,
    selectProviderPreset,
    setProviderDraftKind,
    type ProviderDraft
  } from './providerEditor.js';
  import type { ProviderKindCapability } from '#lib/domain/providers/api.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';

  let {
    draft,
    providerKinds,
    lockKind
  }: {
    draft: ProviderDraft;
    providerKinds: ProviderKindCapability[];
    lockKind: boolean;
  } = $props();

  const vendors = createQuery(providerQueries.vendors);
  // The last name this form suggested. A name the operator typed is never
  // replaced; only an untouched suggestion follows a later vendor choice.
  let suggestedName = $state('');

  function chooseVendor(event: Event) {
    const id = (event.currentTarget as HTMLSelectElement).value;
    const vendor = vendors.data?.find((vendor) => vendor.id === id);
    const kind = vendor?.connector ?? 'openai_compatible';
    const spec = providerKinds.find((spec) => spec.kind === kind);
    if (!spec) return;
    setProviderDraftKind(draft, kind);
    draft.authMode = spec.default_auth_mode;
    // The generic OpenAI-compatible vendor is a catalogue entry, not a preset;
    // it clears any previous preset's endpoint and keeps its vendor id.
    const preset = spec.presets.some((preset) => preset.id === id);
    if (kind === 'openai_compatible')
      selectProviderPreset(draft, spec, preset ? id : '');
    if (!preset) {
      draft.presetId = '';
      draft.options = { ...emptyProviderOptions(), vendor_id: id || null };
    }
    if (vendor && (!draft.name.trim() || draft.name === suggestedName)) {
      draft.name = vendor.name;
      suggestedName = vendor.name;
    }
  }

  function chooseProviderKind(event: Event) {
    const kind = (event.currentTarget as HTMLInputElement)
      .value as ProviderDraft['kind'];
    setProviderDraftKind(draft, kind);
    const spec = providerKinds.find((candidate) => candidate.kind === kind);
    if (spec) draft.authMode = spec.default_auth_mode;
  }
</script>

<fieldset disabled={lockKind}>
  <legend>Choose a vendor</legend>
  <div class="form-field">
    <label for="provider-vendor">Vendor</label><select
      id="provider-vendor"
      value={draft.presetId || draft.options?.vendor_id || ''}
      onchange={chooseVendor}
    >
      <option value="">
        Custom connection
      </option>{#each vendors.data ?? [] as vendor (vendor.id)}<option
          value={vendor.id}
        >
          {vendor.name}
        </option>{/each}
    </select><small>
      Each connection can have its own account, endpoint, region, and credential
      pool.
    </small>
  </div>
  {#if vendors.isError}<Callout tone="danger">
      Vendor catalog unavailable.
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => vendors.refetch()}
        >
          Retry
        </button>{/snippet}
    </Callout>{/if}
  <fieldset class="connectors">
    <legend>Connector protocol</legend>
    <div class="connector-grid">
      {#each providerKinds as option (option.kind)}
        <label class:selected={draft.kind === option.kind}>
          <input
            type="radio"
            name="kind"
            value={option.kind}
            checked={draft.kind === option.kind}
            onchange={chooseProviderKind}
          />
          <strong>{option.label}</strong><small>{option.description}</small>
        </label>
      {/each}
    </div>
  </fieldset>
  {#if lockKind}
    <p class="connector-locked">
      The connector kind is fixed once the provider draft exists. Delete this
      draft and start again to use a different connector.
    </p>
  {/if}
</fieldset>

<style>
  fieldset {
    display: grid;
    min-width: 0;
    gap: 0.75rem;
    margin: 0;
    padding: 0;
    border: 0;
  }

  legend {
    margin-bottom: 0.75rem;
    padding: 0;
    font-weight: 600;
  }

  .connectors {
    display: block;
  }

  .connectors legend {
    margin-bottom: 0.5rem;
    font-size: var(--text-body-sm);
    font-weight: 500;
  }

  .connector-locked {
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .connector-grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 0.5rem;
  }

  .connector-grid label {
    position: relative;
    display: grid;
    align-content: start;
    gap: 0.25rem;
    padding: 0.75rem 0.875rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
  }

  @media (hover: hover) {
    .connector-grid label:has(input:enabled):hover {
      background: var(--surface-hover);
    }
  }

  .connector-grid label:has(input:focus-visible) {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
  }

  .connector-grid label.selected {
    border-color: var(--foreground);
    background: var(--surface-selected);
    box-shadow: inset 0 0 0 1px var(--foreground);
  }

  .connector-grid label:has(input:disabled):not(.selected) {
    opacity: 0.55;
  }

  .connector-grid input {
    position: absolute;
    opacity: 0;
  }

  .connector-grid strong {
    font-weight: 500;
  }

  .connector-grid small {
    color: var(--foreground-muted);
  }

  @media (max-width: 64rem) {
    .connector-grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }

  @media (max-width: 40rem) {
    .connector-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
