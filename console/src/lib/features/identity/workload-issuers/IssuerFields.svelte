<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { SIGNATURE_ALGORITHMS } from '#lib/management/enums.js';
  import type { IssuerDraft, IssuerField } from './issuerDraft';

  let {
    draft = $bindable(),
    existing,
    disabled,
    errors
  }: {
    draft: IssuerDraft;
    existing: boolean;
    disabled: boolean;
    errors: FieldErrors<IssuerField>;
  } = $props();

  const id = $props.id();
</script>

<fieldset {disabled}>
  <div class="form-field">
    <label for="issuer-name">Name</label><input
      id="issuer-name"
      bind:value={draft.name}
      required
      maxlength="100"
    />
  </div>
  <div class="form-field">
    <label for="issuer-url">Issuer URL</label><input
      id="issuer-url"
      type="url"
      bind:value={draft.issuer}
      required
      readonly={existing}
    /><small>
      Must exactly match the token’s issuer. This identity cannot be renamed.
    </small>
  </div>
  <div class="form-field">
    <label for="issuer-jwks">JWKS URL</label><input
      id="issuer-jwks"
      type="url"
      bind:value={draft.jwks}
      required
    /><small>
      Fetched through the separate identity egress policy. Redirects and unsafe
      destinations are refused.
    </small>
  </div>
  <label class="check-field">
    <input type="checkbox" bind:checked={draft.enabled} /> Enabled
  </label>
  <div class="form-field">
    <label for="issuer-audiences">Accepted audiences</label><textarea
      id="issuer-audiences"
      bind:value={draft.audiences}
      required
      rows="2"></textarea><small>
      Separate exact audience values with commas or newlines.
    </small>
  </div>
  <fieldset class="algorithms">
    <legend>
      Signature algorithms
    </legend>{#each SIGNATURE_ALGORITHMS as alg (alg)}<label
        class="check-field"
      >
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
  <FormField label="Maximum token lifetime (seconds)" error={errors.lifetime}>
    {#snippet control(attributes)}
      <input
        {...attributes}
        type="text"
        inputmode="numeric"
        bind:value={draft.lifetime}
        required
      />
    {/snippet}
  </FormField>
  <div class="form-field">
    <label for="issuer-disabled-keys">
      Disabled signing key IDs
    </label><textarea
      id="issuer-disabled-keys"
      bind:value={draft.disabledKeys}
      rows="2"></textarea>
  </div>
  <FormField label="Claim mappings (JSON)" error={errors.mappings}>
    {#snippet control(attributes)}
      <textarea
        {...attributes}
        bind:value={draft.mappings}
        rows="17"
        spellcheck="false"></textarea><small>
        Ordered mappings use exact string matches at JSON pointers. Create the
        project template and route groups first. The first matching mapping
        wins. An optional end_user_claim must contain a bounded machine
        identifier; the gateway retains only its digest.
      </small>
    {/snippet}
  </FormField>
</fieldset>

<style>
  fieldset {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space);
    margin: 0;
    padding: 0;
    border: 0;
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
