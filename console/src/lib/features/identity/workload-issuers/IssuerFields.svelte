<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { SIGNATURE_ALGORITHMS } from '#lib/management/enums.js';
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
    hint="Must exactly match the token’s issuer. This identity cannot be renamed."
  />
  <InputField
    label="JWKS URL"
    type="url"
    bind:value={draft.jwks}
    required
    hint="Fetched through the separate identity egress policy. Redirects and unsafe destinations are refused."
  />
  <CheckField bind:checked={draft.enabled} label="Enabled" />
  <TextareaField
    label="Accepted audiences"
    bind:value={draft.audiences}
    required
    rows={2}
    hint="Enter one exact audience per line."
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
    {#if errors.algorithms}<p class="field-error" id="{id}-algorithms">
        {errors.algorithms}
      </p>{/if}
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
  <FormField label="Claim mappings (JSON)" error={errors.mappings}>
    {#snippet control(attributes)}
      <textarea {...attributes} bind:value={draft.mappings} rows={17} spellcheck="false"></textarea><small>
        Ordered mappings use exact string matches at JSON pointers. Create the project template and route groups first.
        The first matching mapping wins. An optional end_user_claim must contain a bounded machine identifier; the
        gateway retains only its digest.
      </small>
    {/snippet}
  </FormField>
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

  .algorithms .field-error {
    flex-basis: 100%;
  }
</style>
