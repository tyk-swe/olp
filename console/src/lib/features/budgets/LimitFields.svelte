<script lang="ts">
  import type { FieldErrors } from '#lib/editing/validation.js';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { costBasisLabels, keyScopedLimitFields, limitFields, type LimitForm, type LimitKey } from './limitForm';
  let {
    form = $bindable(),
    keyScoped = false,
    allowInheritedBasis = false,
    errors = {},
    onchange
  }: {
    form: LimitForm;
    prefix: string;
    keyScoped?: boolean;
    allowInheritedBasis?: boolean;
    errors?: FieldErrors<LimitKey>;
    onchange?: () => void;
  } = $props();
</script>

<div class="limits-grid">
  {#each keyScoped ? keyScopedLimitFields : limitFields as field (field.key)}
    <InputField
      label={field.label}
      type="text"
      inputmode={field.kind === 'numeric' ? 'numeric' : field.kind === 'decimal' ? 'decimal' : undefined}
      placeholder={field.placeholder}
      error={errors[field.key]}
      bind:value={form[field.key]}
      oninput={() => onchange?.()}
      onchange={() => onchange?.()}
    />
  {/each}
  <SelectField
    label="Budget basis"
    placeholder={allowInheritedBasis ? 'Use default' : undefined}
    options={costBasisLabels}
    bind:value={form.cost_basis}
    onchange={() => onchange?.()}
  />
</div>

<style>
  .limits-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: 1rem;
  }
</style>
