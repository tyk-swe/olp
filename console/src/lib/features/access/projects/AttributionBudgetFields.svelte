<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import SelectField from '#lib/components/SelectField.svelte';
  import BudgetBehaviorFields from '#lib/features/budgets/BudgetBehaviorFields.svelte';
  import { limitForm, costBasisLabels } from '#lib/features/budgets/limitForm.js';
  import { costFields, rateFields, type BudgetForm } from './attributionBudgetPolicy';
  let { form = $bindable(), disabled = false }: { form: BudgetForm; disabled?: boolean } = $props();
  let fieldsetEl = $state<HTMLFieldSetElement>();

  function removeBudget(id: string, index: number, origin?: Element | null) {
    form = form.filter((item) => item.id !== id);
    void focusAfterRemoval({
      index,
      origin,
      container: () => fieldsetEl,
      getItems: () => fieldsetEl?.querySelectorAll<HTMLButtonElement>('[data-remove-budget]'),
      fallback: '[data-add-budget]'
    });
  }
</script>

<fieldset bind:this={fieldsetEl} {disabled}>
  <legend>Attribution budgets</legend>
  {#each form as row, index (row.id)}
    <div class="budget-pair">
      <InputField label="Attribution label" bind:value={row.label} maxlength={64} />
      <InputField label="Attribution value" bind:value={row.value} />
      {#each rateFields as field (field.key)}
        <InputField
          label={field.label}
          bind:value={row.limits[field.key]}
          inputmode="numeric"
          placeholder="Unlimited"
        />
      {/each}
      {#each costFields as field (field.key)}
        <InputField
          label={field.label}
          bind:value={row.limits[field.key]}
          inputmode="decimal"
          placeholder="Unlimited"
        />
      {/each}
      <InputField
        label="Budget duration"
        bind:value={row.limits.budget_duration}
        placeholder="Lifetime (e.g. 1h, 10d, 30d)"
      />
      <SelectField label="Budget basis" options={costBasisLabels} bind:value={row.limits.cost_basis} />
      <BudgetBehaviorFields bind:form={row.limits} bind:mode={row.limits.enforcement_mode} />
      <Button
        variant="quiet"
        small
        data-remove-budget
        srContext={row.label || `row ${index + 1}`}
        onclick={(event) => removeBudget(row.id, index, event.currentTarget)}
      >
        Remove attribution budget
      </Button>
    </div>
  {/each}
  <Button
    small
    data-add-budget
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
