<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { costBasisLabels, keyScopedLimitFields, limitFields, type LimitForm } from './limitForm';
  let {
    form = $bindable(),
    keyScoped = false,
    allowInheritedBasis = false
  }: { form: LimitForm; prefix: string; keyScoped?: boolean; allowInheritedBasis?: boolean } = $props();
</script>

<div class="limits-grid">
  {#each keyScoped ? keyScopedLimitFields : limitFields as field (field.key)}
    <InputField
      label={field.label}
      type="text"
      inputmode={field.kind === 'numeric' ? 'numeric' : field.kind === 'decimal' ? 'decimal' : undefined}
      placeholder={field.placeholder}
      bind:value={form[field.key]}
    />
  {/each}
  <SelectField
    label="Budget basis"
    placeholder={allowInheritedBasis ? 'Use default' : undefined}
    options={costBasisLabels}
    bind:value={form.cost_basis}
  />
</div>

<style>
  .limits-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: 1rem;
  }
</style>
