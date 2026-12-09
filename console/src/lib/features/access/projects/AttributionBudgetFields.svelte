<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import { limitForm } from '#lib/features/budgets/limitForm.js';
  import { costFields, type BudgetForm } from './attributionBudgetPolicy';
  let { form = $bindable(), disabled = false }: { form: BudgetForm; disabled?: boolean } = $props();
</script>

<fieldset {disabled}>
  <legend>Attribution budgets</legend>
  <p class="section-help">
    Cap project spend by label and value across keys. Caller-selected labels are allocation controls. Require or pin
    labels in attribution policy to prevent callers from omitting or changing them.
  </p>
  {#each form as row (row.id)}
    <div class="budget-pair">
      <InputField label="Attribution label" bind:value={row.label} maxlength={32} />
      <InputField label="Attribution value" bind:value={row.value} maxlength={64} />
      {#each costFields as field (field.key)}
        <InputField
          label={field.label}
          bind:value={row.limits[field.key]}
          inputmode="decimal"
          placeholder="Unlimited"
        />
      {/each}
      <Button
        variant="quiet"
        small
        onclick={() => {
          form = form.filter((item) => item.id !== row.id);
        }}
      >
        Remove attribution budget
      </Button>
    </div>
  {/each}
  <Button
    small
    disabled={disabled || form.length >= 64}
    onclick={() => {
      form = [...form, { id: crypto.randomUUID(), label: '', value: '', limits: limitForm() }];
    }}
  >
    Add attribution budget
  </Button>
</fieldset>

<style>
  fieldset {
    margin: 1rem 0;
  }

  legend {
    font-weight: 600;
  }

  .budget-pair {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(12rem, 100%), 1fr));
    gap: var(--space);
    margin: var(--space) 0;
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }

  .budget-pair :global(button) {
    grid-column: 1 / -1;
    justify-self: start;
  }
</style>
