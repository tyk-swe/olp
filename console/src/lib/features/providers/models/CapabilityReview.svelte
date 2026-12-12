<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import type { CapabilityDrafts } from './capabilityDrafts.js';
  import { type CapabilityCertification, type CapabilityDeclaration, type ProviderModel } from './models.js';
  import { capabilityLimitReached, MAX_REVIEWED_CAPABILITIES } from '#lib/features/providers/providerReadiness.js';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import CapabilityEvidence from './CapabilityEvidence.svelte';
  import CapabilityRow from './CapabilityRow.svelte';

  let {
    model,
    options,
    optionsPending = false,
    optionsError = false,
    disabled = false,
    drafts,
    providerEtag,
    certification = null,
    onSave
  }: {
    model: ProviderModel;
    options: CapabilityDeclaration[];
    optionsPending?: boolean;
    optionsError?: boolean;
    disabled?: boolean;
    drafts: CapabilityDrafts;
    providerEtag: string;
    certification?: CapabilityCertification | null;
    onSave: (enabled: boolean, capabilities: CapabilityDeclaration[], providerEtag: string) => Promise<boolean>;
  } = $props();

  let localError = $state('');

  function signature(value: ProviderModel, etag: string) {
    return `${etag}:${value.id}:${value.enabled}:${value.capabilities.map((item) => `${item.operation}/${item.surface}/${item.mode}/${item.source}`).join(',')}`;
  }

  const current = $derived(signature(model, providerEtag));
  const review = $derived(
    drafts.get(model.id) ?? {
      enabled: model.enabled,
      capabilities: model.capabilities.map(({ operation, surface, mode }) => ({ operation, surface, mode })),
      providerEtag,
      signature: current
    }
  );
  const { enabled, capabilities } = $derived(review);
  const concurrentNotice = $derived(review.signature === current ? null : 'newer');

  function edit(enabled: boolean, capabilities: CapabilityDeclaration[]) {
    drafts.set(model.id, { ...review, enabled, capabilities });
  }

  const limitReached = $derived(capabilityLimitReached(capabilities.length));
  const failedCertifications = $derived(certification?.results.filter((item) => !item.succeeded) ?? []);

  const unusedOptions = $derived(
    options.filter(
      (option) =>
        !capabilities.some(
          (existing) =>
            existing.operation === option.operation &&
            existing.surface === option.surface &&
            existing.mode === option.mode
        )
    )
  );

  function addCapability() {
    // The server refuses certification above this many reviewed tuples.
    if (limitReached) return;
    const capability = unusedOptions.find((option) => option.operation === 'generation') ?? unusedOptions[0];
    if (!capability) return;
    edit(enabled, [...capabilities, capability]);
    localError = '';
  }

  function update(index: number, field: keyof CapabilityDeclaration, value: string) {
    const updatedCapabilities = capabilities.map((capability, itemIndex) => {
      if (itemIndex !== index) return capability;
      const updated = { ...capability, [field]: value };
      if (field === 'operation') {
        const next = options.find((option) => option.operation === value);
        if (next) {
          updated.surface = next.surface;
          updated.mode = next.mode;
        }
      } else if (field === 'surface') {
        const next = options.find((option) => option.operation === updated.operation && option.surface === value);
        if (next) updated.mode = next.mode;
      }
      return updated;
    });
    edit(enabled, updatedCapabilities);
  }

  function remove(index: number) {
    const remaining = capabilities.filter((_, itemIndex) => itemIndex !== index);
    edit(enabled && remaining.length > 0, remaining);
  }

  async function save() {
    localError = '';
    if (enabled && !capabilities.length) {
      localError = 'Add at least one reviewed capability before enabling this model.';
      return;
    }
    const unique = new Set(capabilities.map((item) => `${item.operation}/${item.surface}/${item.mode}`));
    if (unique.size !== capabilities.length) {
      localError = 'Remove duplicate capability tuples.';
      return;
    }
    const submitted = review;
    if ((await onSave(enabled, capabilities, submitted.providerEtag)) && drafts.get(model.id) === submitted) {
      drafts.delete(model.id);
    }
  }

  function reload() {
    drafts.delete(model.id);
    localError = '';
  }
</script>

<div class="review">
  <div class="review-heading">
    <CheckField checked={enabled} onchange={(event) => edit(event.currentTarget.checked, capabilities)} {disabled}>
      <span class="enable">Eligible for routes</span>
    </CheckField>
    <Button small onclick={addCapability} disabled={disabled || limitReached || !unusedOptions.length}>
      Add capability
    </Button>
  </div>
  {#if limitReached}<p class="note">
      This model carries the maximum of {MAX_REVIEWED_CAPABILITIES} reviewed tuples. Remove one before adding another.
    </p>{/if}
  {#if optionsPending}<Skeleton label="Loading supported capability options…" rows={1} />{:else if optionsError}<Callout
      tone="danger"
    >
      Supported capability options could not be loaded.
    </Callout>{/if}
  {#if capabilities.length === 0}<p class="note">No capabilities reviewed. This model cannot be enabled.</p>{/if}
  <div class="capability-list">
    {#each capabilities as capability, index (index)}
      <CapabilityRow
        {capability}
        position={index + 1}
        {options}
        {disabled}
        onUpdate={(field, value) => update(index, field, value)}
        onRemove={() => remove(index)}
      />
    {/each}
  </div>
  <CapabilityEvidence {model} />
  {#if failedCertifications.length}
    <ul class="certification-results" aria-label="Failed certification tuples">
      {#each failedCertifications as item (`${item.operation}-${item.surface}-${item.mode}`)}<li>
          <code>{item.operation}/{item.surface}/{item.mode}</code>: {item.detail}{#if item.error_code}
            (<code>{item.error_code}</code>){/if}
        </li>{/each}
    </ul>
  {/if}
  {#if localError}<p class="field-error" role="alert">{localError}</p>{/if}
  <ConflictNotice notice={concurrentNotice} onReload={reload} {disabled} />
  <div class="review-footer">
    <span>
      The server owns these options. New tuples are stored as declared, and unchanged tuples keep their certification.
    </span>
    <Button onclick={save} {disabled}>Save capability review</Button>
  </div>
</div>

<style>
  .review {
    display: grid;
    min-width: 28rem;
    gap: 0.75rem;
  }

  .review-heading,
  .review-footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }

  .enable {
    font-weight: 500;
  }

  .note,
  .review-footer {
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }

  .certification-results {
    padding-left: 1.25rem;
    list-style: disc;
    color: var(--danger);
    font-size: var(--text-body-sm);
  }

  .capability-list {
    display: grid;
    gap: 0.5rem;
  }

  @media (max-width: 64rem) {
    .review {
      min-width: 0;
    }
  }

  @media (max-width: 40rem) {
    .review-heading,
    .review-footer {
      display: grid;
      justify-items: start;
    }
  }
</style>
