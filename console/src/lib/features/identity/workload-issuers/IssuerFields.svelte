<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { FIELDS } from '#lib/copy/glossary.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { SIGNATURE_ALGORITHMS } from '#lib/management/enums.js';
  import { defaultIssuerMappings } from './api';
  import type { IssuerDraft, IssuerField } from './issuerDraft';

  let {
    draft = $bindable(),
    existing,
    disabled,
    errors
  }: { draft: IssuerDraft; existing: boolean; disabled: boolean; errors: FieldErrors<IssuerField> } = $props();

  const id = $props.id();
</script>

<fieldset {disabled}>
  <InputField label="Name" bind:value={draft.name} required maxlength={100} />
  <InputField
    label="Issuer URL"
    type="url"
    bind:value={draft.issuer}
    required
    readonly={existing}
    hint="Must match token issuer. Cannot be renamed."
  />
  <InputField label={FIELDS.jwksUrl.label} type="url" bind:value={draft.jwks} required hint={FIELDS.jwksUrl.hint} />
  <CheckField bind:checked={draft.enabled} label="Enabled" />
  <TextareaField
    label="Accepted audiences"
    bind:value={draft.audiences}
    required
    rows={2}
    hint="One exact audience per line."
  />
  <fieldset class="algorithms">
    <legend> Signature algorithms </legend>{#each SIGNATURE_ALGORITHMS as alg (alg)}<label class="check-field">
        <input
          type="checkbox"
          bind:group={draft.algorithms}
          value={alg}
          aria-invalid={errors.algorithms ? 'true' : undefined}
          aria-describedby={errors.algorithms ? `${id}-algorithms` : undefined}
        />
        {alg}
      </label>{/each}
    <FieldError id={`${id}-algorithms`} message={errors.algorithms} />
  </fieldset>
  <InputField
    label="Maximum token lifetime (seconds)"
    error={errors.lifetime}
    type="text"
    inputmode="numeric"
    bind:value={draft.lifetime}
    required
  />
  <TextareaField label="Disabled signing key IDs (one per line)" bind:value={draft.disabledKeys} rows={2} />
  <JsonField
    label={FIELDS.claimMappings.label}
    rootType="array"
    required
    rows={17}
    hint={FIELDS.claimMappings.hint}
    template={() => JSON.stringify(defaultIssuerMappings, null, 2)}
    error={errors.mappings}
    bind:value={draft.mappings}
  />
</fieldset>

<style>
  fieldset {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space);
  }

  .algorithms {
    display: flex;
    flex-wrap: wrap;
  }

  .algorithms legend {
    margin-bottom: var(--space-tight);
    font-weight: 500;
  }

  .algorithms :global(.field-error) {
    flex-basis: 100%;
  }
</style>
